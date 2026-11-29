// Package server exposes the archive through a local, read-only HTTP application
// and an MCP stdio transport. Both use the same backend as the command line.
package server

import (
	"bytes"
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/SimonWaldherr/chatgpt-archive-viewer/internal/archive"
	"github.com/SimonWaldherr/chatgpt-archive-viewer/internal/model"
)

// Backend is deliberately transport independent. Implementations must not
// mutate the archive when satisfying these methods.
type Backend interface {
	Search(context.Context, model.SearchOptions) (model.SearchResponse, error)
	Show(context.Context, string) (any, error)
	Stats(context.Context) (model.Stats, error)
	Context(context.Context, model.ContextOptions) (model.ContextPack, error)
}

//go:embed web/*
var assets embed.FS

var validID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,200}$`)

type apiError struct {
	SchemaVersion string `json:"schema_version"`
	Error         struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	result := apiError{SchemaVersion: model.SchemaVersion}
	result.Error.Code = code
	result.Error.Message = message
	writeJSON(w, status, result)
}

// localAuthority accepts only explicit loopback hostnames/addresses. It does
// not perform DNS lookups, so a rebinding domain can never become trusted.
func localAuthority(authority string) bool {
	if authority == "" || strings.ContainsAny(authority, "/\\@\r\n\t ") {
		return false
	}
	host := authority
	if strings.Contains(authority, ":") {
		var port string
		var err error
		host, port, err = net.SplitHostPort(authority)
		if err != nil {
			if authority == "[::1]" {
				return true
			}
			return false
		}
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 {
			return false
		}
	}
	return strings.EqualFold(host, "localhost") || host == "127.0.0.1" || host == "::1"
}

func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return parsed.Scheme == scheme && strings.EqualFold(parsed.Host, r.Host)
}

// NewHandler returns the embedded web app and the versioned read-only API.
// The caller must additionally bind its listener to loopback (never 0.0.0.0).
func NewHandler(backend Backend) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ready", "version": model.Version})
	})
	mux.HandleFunc("GET /api/stats", func(w http.ResponseWriter, r *http.Request) {
		result, err := backend.Stats(r.Context())
		if err != nil {
			backendError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	})
	mux.HandleFunc("GET /api/search", func(w http.ResponseWriter, r *http.Request) {
		opts, err := searchParams(r.URL.Query())
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_argument", err.Error())
			return
		}
		result, err := backend.Search(r.Context(), opts)
		if err != nil {
			backendError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	})
	mux.HandleFunc("GET /api/item/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !validID.MatchString(id) {
			writeError(w, http.StatusBadRequest, "invalid_argument", "Invalid item identifier.")
			return
		}
		result, err := backend.Show(r.Context(), id)
		if err != nil {
			backendError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	})
	mux.HandleFunc("POST /api/context", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
			writeError(w, http.StatusUnsupportedMediaType, "invalid_content_type", "Use application/json.")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		var opts model.ContextOptions
		if err := decodeOne(r.Body, &opts); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_argument", err.Error())
			return
		}
		if err := validateContext(&opts); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_argument", err.Error())
			return
		}
		result, err := backend.Context(r.Context(), opts)
		if err != nil {
			backendError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	})
	for _, name := range []string{"index.html", "app.css", "app.js"} {
		name := name
		path := "/" + name
		if name == "index.html" {
			path = "/{$}"
		}
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			contents, err := assets.ReadFile("web/" + name)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "internal_error", "The web assets are unavailable.")
				return
			}
			types := map[string]string{"index.html": "text/html; charset=utf-8", "app.css": "text/css; charset=utf-8", "app.js": "text/javascript; charset=utf-8"}
			w.Header().Set("Content-Type", types[name])
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(contents)
		})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		if !localAuthority(r.Host) || !sameOrigin(r) || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			writeError(w, http.StatusForbidden, "origin_forbidden", "Only same-origin requests to this local archive are allowed.")
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") && r.Method == http.MethodOptions {
			writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Cross-origin API access is not enabled.")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func backendError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows), errors.Is(err, fs.ErrNotExist), errors.Is(err, archive.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "The requested archive item was not found.")
	case errors.Is(err, context.DeadlineExceeded):
		writeError(w, http.StatusGatewayTimeout, "timeout", "The operation timed out.")
	case errors.Is(err, context.Canceled):
		writeError(w, http.StatusRequestTimeout, "cancelled", "The operation was cancelled.")
	default:
		// The API is local-only; preserve actionable model/index/query errors.
		writeError(w, http.StatusBadRequest, "operation_failed", err.Error())
	}
}

func decodeOne(reader io.Reader, target any) error {
	data, err := io.ReadAll(reader)
	if err != nil {
		return fmt.Errorf("read JSON: %w", err)
	}
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' {
		return errors.New("expected a JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return errors.New("expected exactly one JSON object")
	}
	return nil
}

func searchParams(values url.Values) (model.SearchOptions, error) {
	allowed := map[string]bool{"q": true, "mode": true, "limit": true, "offset": true, "branch": true, "project": true, "role": true, "source": true}
	for key, entries := range values {
		if !allowed[key] {
			return model.SearchOptions{}, fmt.Errorf("unknown search parameter %q", key)
		}
		if len(entries) != 1 {
			return model.SearchOptions{}, fmt.Errorf("parameter %q may only be supplied once", key)
		}
	}
	opts := model.SearchOptions{Query: values.Get("q"), Mode: values.Get("mode"), Branch: values.Get("branch"), Project: values.Get("project"), Role: values.Get("role"), Source: values.Get("source")}
	for _, part := range []struct {
		name  string
		value *int
	}{{"limit", &opts.Limit}, {"offset", &opts.Offset}} {
		if raw, exists := values[part.name]; exists {
			value, err := strconv.Atoi(raw[0])
			if err != nil {
				return opts, fmt.Errorf("%s must be an integer", part.name)
			}
			*part.value = value
			if part.name == "limit" && value < 1 {
				return opts, errors.New("limit must be between 1 and 1000")
			}
		}
	}
	return opts, validateSearch(&opts)
}

func validateSearch(opts *model.SearchOptions) error {
	if len(opts.Query) > 16384 {
		return errors.New("query is too long (maximum 16384 bytes)")
	}
	if opts.Mode == "" {
		opts.Mode = "lexical"
	}
	switch opts.Mode {
	case "lexical", "semantic", "hybrid":
	default:
		return errors.New("mode must be lexical, semantic, or hybrid")
	}
	if opts.Limit == 0 {
		opts.Limit = 20
	}
	if opts.Limit < 1 || opts.Limit > 1000 {
		return errors.New("limit must be between 1 and 1000")
	}
	if opts.Offset < 0 || opts.Offset > 1000000 {
		return errors.New("offset must be between 0 and 1000000")
	}
	if opts.Branch == "" {
		opts.Branch = "active"
	}
	if opts.Branch != "active" && opts.Branch != "all" {
		return errors.New("branch must be active or all")
	}
	if len(opts.Project) > 512 || len(opts.Source) > 128 {
		return errors.New("filter is too long")
	}
	switch opts.Role {
	case "", "user", "assistant", "system", "tool":
	default:
		return errors.New("role must be user, assistant, system, or tool")
	}
	return nil
}

func validateContext(opts *model.ContextOptions) error {
	if err := validateSearch(&opts.Search); err != nil {
		return err
	}
	if opts.MaxTokens == 0 {
		opts.MaxTokens = 4000
	}
	if opts.MaxTokens < 256 || opts.MaxTokens > 1000000 {
		return errors.New("max_tokens must be between 256 and 1000000")
	}
	if opts.Neighbors < 0 || opts.Neighbors > 10 {
		return errors.New("neighbors must be between 0 and 10")
	}
	return nil
}
