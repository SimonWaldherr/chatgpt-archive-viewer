package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SimonWaldherr/chatgpt-archive-viewer/internal/model"
)

type fakeBackend struct {
	searches []model.SearchOptions
	contexts []model.ContextOptions
	shown    []string
}

func (b *fakeBackend) Search(ctx context.Context, opts model.SearchOptions) (model.SearchResponse, error) {
	b.searches = append(b.searches, opts)
	return model.SearchResponse{SchemaVersion: model.SchemaVersion, Query: opts.Query, Mode: opts.Mode, Total: 1, Results: []model.SearchResult{{ID: "chunk_1", MessageID: "msg_1", ConversationID: "conv_1", Text: "<script>alert('archive')</script>", Snippet: "An original passage", Title: "Example", Role: "user", Source: model.SourceReference{URI: "cav://messages/msg_1"}}}, Warnings: []string{}}, nil
}
func (b *fakeBackend) Show(ctx context.Context, id string) (any, error) {
	b.shown = append(b.shown, id)
	if id == "missing" {
		return nil, sql.ErrNoRows
	}
	return model.Message{ID: id, Text: "Original text", Role: "user"}, nil
}
func (b *fakeBackend) Stats(ctx context.Context) (model.Stats, error) {
	return model.Stats{SchemaVersion: model.SchemaVersion, Conversations: 2, Messages: 4}, nil
}
func (b *fakeBackend) Context(ctx context.Context, opts model.ContextOptions) (model.ContextPack, error) {
	b.contexts = append(b.contexts, opts)
	return model.ContextPack{SchemaVersion: model.SchemaVersion, Markdown: "# Context"}, nil
}

func httpRequest(handler http.Handler, method, path, host, origin, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://localhost:7080"+path, strings.NewReader(body))
	req.Host = host
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestOriginIsolation(t *testing.T) {
	b := &fakeBackend{}
	handler := NewHandler(b)
	for _, test := range []struct {
		host, origin string
		status       int
	}{
		{"localhost:7080", "", 200}, {"127.0.0.1:7080", "http://127.0.0.1:7080", 200}, {"[::1]:7080", "http://[::1]:7080", 200}, {"localhost", "", 200},
		{"localhost.evil.example:7080", "", 403}, {"evil.example:7080", "", 403}, {"0.0.0.0:7080", "", 403}, {"127.0.0.2:7080", "", 403},
		{"localhost:7080", "https://evil.example", 403}, {"localhost:7080", "null", 403}, {"localhost:7080", "http://localhost:8000", 403},
		{"localhost:7080", "http://attacker@localhost:7080", 403}, {"localhost:7080", "http://localhost:7080/path", 403}, {"localhost:99999", "", 403},
	} {
		t.Run(test.host+test.origin, func(t *testing.T) {
			rec := httpRequest(handler, "GET", "/api/stats", test.host, test.origin, "")
			if rec.Code != test.status {
				t.Fatalf("status=%d want %d: %s", rec.Code, test.status, rec.Body.String())
			}
			if rec.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Fatal("must not allow CORS")
			}
		})
	}
	req := httptest.NewRequest("GET", "http://localhost:7080/api/stats", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatal("cross-site fetch allowed")
	}
}

func TestSearchAPIValidation(t *testing.T) {
	b := &fakeBackend{}
	h := NewHandler(b)
	rec := httpRequest(h, "GET", "/api/search?q=FWQ&role=user&branch=all&limit=5&offset=2", "localhost:7080", "", "")
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if len(b.searches) != 1 || b.searches[0].Query != "FWQ" || b.searches[0].Role != "user" || b.searches[0].Branch != "all" || b.searches[0].Offset != 2 {
		t.Fatalf("wrong options: %+v", b.searches)
	}
	var response model.SearchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Results) != 1 || response.Results[0].Text != "<script>alert('archive')</script>" {
		t.Fatal("source text changed")
	}
	if strings.Contains(rec.Body.String(), "<script>") {
		t.Fatal("JSON must HTML-escape source text")
	}
	for _, query := range []string{"limit=-1", "limit=0", "limit=1001", "limit=no", "offset=-2", "offset=1000001", "mode=guess", "branch=hidden", "role=admin", "unknown=true", "q=a&q=b"} {
		rec := httpRequest(h, "GET", "/api/search?"+query, "localhost:7080", "", "")
		if rec.Code != 400 {
			t.Errorf("%s: status %d", query, rec.Code)
		}
	}
	if len(b.searches) != 1 {
		t.Fatal("invalid input reached backend")
	}
}

func TestContextAPI(t *testing.T) {
	b := &fakeBackend{}
	h := NewHandler(b)
	rec := httpRequest(h, "POST", "/api/context", "localhost:7080", "http://localhost:7080", `{"search":{"query":"FWQ","mode":"lexical"},"max_tokens":1000,"neighbors":1}`)
	if rec.Code != 200 || len(b.contexts) != 1 {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if b.contexts[0].MaxTokens != 1000 || b.contexts[0].Search.Limit != 20 {
		t.Fatalf("wrong options %+v", b.contexts[0])
	}
	for _, body := range []string{`{"max_tokens":-1}`, `{"neighbors":20}`, `{"unknown":true}`, `{} {}`, `null`, `[{}]`} {
		rec := httpRequest(h, "POST", "/api/context", "localhost:7080", "", body)
		if rec.Code != 400 {
			t.Errorf("%s: got %d", body, rec.Code)
		}
	}
	req := httptest.NewRequest("POST", "http://localhost:7080/api/context", strings.NewReader(`{}`))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 415 {
		t.Fatal("wrong content type allowed")
	}
}

func TestHTTPAssetsAndMethods(t *testing.T) {
	h := NewHandler(&fakeBackend{})
	for _, path := range []string{"/", "/app.js", "/app.css", "/health"} {
		rec := httpRequest(h, "GET", path, "localhost:7080", "", "")
		if rec.Code != 200 || rec.Body.Len() == 0 {
			t.Fatalf("%s: %d", path, rec.Code)
		}
		if rec.Header().Get("Cache-Control") != "no-store" || !strings.Contains(rec.Header().Get("Content-Security-Policy"), "script-src 'self'") {
			t.Fatal("privacy headers missing")
		}
	}
	for _, method := range []string{"POST", "DELETE", "PUT", "OPTIONS"} {
		rec := httpRequest(h, method, "/api/search", "localhost:7080", "", "")
		if rec.Code != 405 {
			t.Errorf("%s: got %d", method, rec.Code)
		}
	}
	rec := httpRequest(h, "GET", "/api/item/missing", "localhost:7080", "", "")
	if rec.Code != 404 {
		t.Errorf("missing item status %d", rec.Code)
	}
	rec = httpRequest(h, "GET", "/archive.sqlite", "localhost:7080", "", "")
	if rec.Code != 404 {
		t.Fatal("arbitrary filesystem path exposed")
	}
}

func runMCP(t *testing.T, b Backend, lines ...string) []rpcResponse {
	t.Helper()
	var output bytes.Buffer
	if err := ServeMCP(context.Background(), strings.NewReader(strings.Join(lines, "\n")+"\n"), &output, b); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(&output)
	var result []rpcResponse
	for {
		var response rpcResponse
		err := decoder.Decode(&response)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		result = append(result, response)
	}
	return result
}

const initialization = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`

func TestMCPRoundtrip(t *testing.T) {
	b := &fakeBackend{}
	responses := runMCP(t, b, initialization,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":"tools","method":"tools/list","params":{}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"archive_search","arguments":{"query":"FWQ","role":"user"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"archive_context","arguments":{"search":{"query":"FWQ"},"max_tokens":1000}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"resources/read","params":{"uri":"cav://messages/msg_1"}}`,
		`{"jsonrpc":"2.0","id":6,"method":"ping"}`)
	if len(responses) != 6 {
		t.Fatalf("wanted 6 responses, got %d", len(responses))
	}
	for _, response := range responses {
		if response.Error != nil {
			t.Fatalf("MCP error %+v", response.Error)
		}
	}
	init := responses[0].Result.(map[string]any)
	if init["protocolVersion"] != "2025-11-25" {
		t.Fatal("version negotiation failed")
	}
	toolList := responses[1].Result.(map[string]any)["tools"].([]any)
	if len(toolList) != 4 {
		t.Fatal("tool catalog incomplete")
	}
	for _, entry := range toolList {
		if entry.(map[string]any)["annotations"].(map[string]any)["readOnlyHint"] != true {
			t.Fatal("tool must be read only")
		}
	}
	if len(b.searches) != 1 || b.searches[0].Query != "FWQ" || len(b.contexts) != 1 || len(b.shown) != 1 {
		t.Fatalf("backend calls wrong: %+v", b)
	}
	if responses[2].Result.(map[string]any)["isError"] != false {
		t.Fatal("search tool failed")
	}
}

func TestMCPFailuresAndNegotiation(t *testing.T) {
	responses := runMCP(t, &fakeBackend{},
		"not json", `[]`, `{"jsonrpc":"2.0","id":true,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		strings.ReplaceAll(initialization, "2025-11-25", "9999-99-99"),
		`{"jsonrpc":"2.0","id":7,"method":"unknown"}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"delete_all","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"archive_search","arguments":{"limit":-1}}}`,
		`{"jsonrpc":"2.0","id":10,"method":"resources/read","params":{"uri":"file:///etc/passwd"}}`,
		`{"jsonrpc":"2.0","method":"unknown"}`)
	wantCodes := []int{-32700, -32600, -32600, -32002}
	for i, want := range wantCodes {
		if responses[i].Error == nil || responses[i].Error.Code != want {
			t.Errorf("%d: %+v", i, responses[i])
		}
	}
	if responses[4].Result.(map[string]any)["protocolVersion"] != "2025-11-25" {
		t.Fatal("unsupported version not negotiated")
	}
	if responses[5].Error.Code != -32601 || responses[6].Error.Code != -32602 || responses[8].Error.Code != -32602 {
		t.Fatal("wrong protocol errors")
	}
	if responses[7].Result.(map[string]any)["isError"] != true {
		t.Fatal("invalid arguments should be tool error")
	}
	if len(responses) != 9 {
		t.Fatal("notification must not receive a response")
	}
	old := runMCP(t, &fakeBackend{}, strings.ReplaceAll(initialization, "2025-11-25", "2024-11-05"))
	if old[0].Result.(map[string]any)["protocolVersion"] != "2024-11-05" {
		t.Fatal("older supported protocol lost")
	}
}

func TestMCPInputBound(t *testing.T) {
	var output bytes.Buffer
	err := ServeMCP(context.Background(), strings.NewReader(strings.Repeat("x", (1<<20)+1)), &output, &fakeBackend{})
	if err == nil || !strings.Contains(err.Error(), "maximum line size") {
		t.Fatalf("expected bound error, got %v", err)
	}
	for _, raw := range []string{`true`, `[]`, `{}`, `"id"`, `123`, `null`} {
		got := validRPCID(json.RawMessage(raw))
		want := raw == `"id"` || raw == `123` || raw == `null`
		if got != want {
			t.Errorf("%s: valid=%v", raw, got)
		}
	}
}

func ExampleNewHandler() {
	fmt.Println("cav serve --listen 127.0.0.1:7080")
	// Output: cav serve --listen 127.0.0.1:7080
}
