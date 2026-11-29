// Package ai provides optional Ollama inference. Basic archive operations never
// require a model or network connection.
package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Config controls every outgoing inference request. Offline prohibits even
// loopback HTTP. Remote endpoints require an explicit AllowRemote opt-in.
type Config struct {
	BaseURL        string        `json:"base_url"`
	EmbeddingModel string        `json:"embedding_model"`
	ChatModel      string        `json:"chat_model"`
	AllowRemote    bool          `json:"allow_remote"`
	Offline        bool          `json:"offline"`
	Timeout        time.Duration `json:"-"`
}

func (c Config) baseURL() (*url.URL, error) {
	base := c.BaseURL
	if base == "" {
		base = "http://127.0.0.1:11434"
	}
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("Ollama base URL must be an absolute http:// or https:// URL")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("Ollama base URL must not contain credentials, a query, or a fragment")
	}
	u.Host = strings.ToLower(u.Host)
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return u, nil
}

// ModelKey is the persisted embedding namespace. Two different endpoints using
// the same model name cannot accidentally share an embedding index.
func (c Config) ModelKey() (string, error) {
	u, err := c.baseURL()
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(c.EmbeddingModel) == "" {
		return "", errors.New("configure an embedding model with --embedding-model before building or searching a vector index")
	}
	return "ollama:" + u.String() + "#" + c.EmbeddingModel, nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (c Config) httpClient() (*http.Client, *url.URL, error) {
	if c.Offline {
		return nil, nil, errors.New("offline mode prohibits inference requests, including localhost; use lexical search or disable --offline explicitly")
	}
	u, err := c.baseURL()
	if err != nil {
		return nil, nil, err
	}
	if !c.AllowRemote && !isLoopbackHost(u.Hostname()) {
		return nil, nil, errors.New("remote inference is disabled; --allow-remote explicitly permits sending retrieved archive text to this endpoint")
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	dialer := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy:                 nil, // Never send private archive data through environment proxies.
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: timeout,
		DisableKeepAlives:     true,
	}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if c.AllowRemote {
			return dialer.DialContext(ctx, network, address)
		}
		host, port, err := net.SplitHostPort(address)
		if err != nil || !isLoopbackHost(host) {
			return nil, errors.New("refusing a non-loopback inference connection")
		}
		// Resolve and pin the checked address, so localhost cannot be rebound
		// between validation and connection establishment.
		addresses, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		var lastErr error
		for _, address := range addresses {
			if !address.IP.IsLoopback() {
				return nil, errors.New("localhost resolved to a non-loopback address")
			}
		}
		for _, address := range addresses {
			conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(address.IP.String(), port))
			if err == nil {
				return conn, nil
			}
			lastErr = err
		}
		if lastErr == nil {
			lastErr = errors.New("no loopback inference addresses resolved")
		}
		return nil, lastErr
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("inference redirects are not allowed")
		},
	}, u, nil
}

func (c Config) post(ctx context.Context, path string, request, response any) error {
	client, base, err := c.httpClient()
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	data, err := json.Marshal(request)
	if err != nil {
		return err
	}
	base.Path += path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base.String(), bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("Ollama request: %w", err)
	}
	defer res.Body.Close()
	const maximumResponse = 16 << 20
	body, err := io.ReadAll(io.LimitReader(res.Body, maximumResponse+1))
	if err != nil {
		return fmt.Errorf("Ollama response: %w", err)
	}
	if len(body) > maximumResponse {
		return errors.New("Ollama response exceeds the 16 MiB response limit")
	}
	if res.StatusCode != http.StatusOK {
		var problem struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &problem)
		message := problem.Error
		if message == "" {
			message = http.StatusText(res.StatusCode)
		}
		if len(message) > 500 {
			message = message[:500]
		}
		return fmt.Errorf("Ollama HTTP %d: %s", res.StatusCode, message)
	}
	if err := json.Unmarshal(body, response); err != nil {
		return fmt.Errorf("invalid Ollama JSON response: %w", err)
	}
	return nil
}

func validateVector(vector []float32) error {
	if len(vector) == 0 || len(vector) > 65536 {
		return errors.New("embedding dimension must be between 1 and 65536")
	}
	var norm float64
	for _, value := range vector {
		if math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) {
			return errors.New("embedding contains a non-finite value")
		}
		norm += float64(value) * float64(value)
	}
	if norm == 0 {
		return errors.New("embedding is a zero vector")
	}
	return nil
}

func (c Config) embed(ctx context.Context, texts []string) ([][]float32, error) {
	if _, err := c.ModelKey(); err != nil {
		return nil, err
	}
	var response struct {
		Embeddings [][]float32 `json:"embeddings"`
		Error      string      `json:"error"`
	}
	err := c.post(ctx, "/api/embed", map[string]any{
		"model": c.EmbeddingModel, "input": texts, "truncate": false,
	}, &response)
	if err != nil {
		return nil, err
	}
	if response.Error != "" {
		return nil, fmt.Errorf("Ollama embedding error: %.500s", response.Error)
	}
	if len(response.Embeddings) != len(texts) {
		return nil, fmt.Errorf("Ollama returned %d embeddings for %d texts", len(response.Embeddings), len(texts))
	}
	dimension := 0
	for _, vector := range response.Embeddings {
		if err := validateVector(vector); err != nil {
			return nil, err
		}
		if dimension != 0 && dimension != len(vector) {
			return nil, errors.New("Ollama returned inconsistent embedding dimensions")
		}
		dimension = len(vector)
	}
	return response.Embeddings, nil
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func (c Config) chat(ctx context.Context, messages []chatMessage) (string, error) {
	if strings.TrimSpace(c.ChatModel) == "" {
		return "", errors.New("configure a chat model with --chat-model before asking the archive")
	}
	var response struct {
		Message chatMessage `json:"message"`
		Error   string      `json:"error"`
		Done    bool        `json:"done"`
	}
	if err := c.post(ctx, "/api/chat", map[string]any{
		"model": c.ChatModel, "messages": messages, "stream": false,
		"options": map[string]any{"temperature": 0},
	}, &response); err != nil {
		return "", err
	}
	if response.Error != "" {
		return "", fmt.Errorf("Ollama chat error: %.500s", response.Error)
	}
	if !response.Done || strings.TrimSpace(response.Message.Content) == "" {
		return "", errors.New("Ollama returned an incomplete or empty answer")
	}
	return response.Message.Content, nil
}
