package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/SimonWaldherr/chatgpt-archive-viewer/internal/archive"
	"github.com/SimonWaldherr/chatgpt-archive-viewer/internal/model"
)

func fixtureStore(t *testing.T) *archive.Store {
	t.Helper()
	store, err := archive.Init(filepath.Join(t.TempDir(), "knowledge"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	conversation := model.Conversation{ID: "conv_test", ExternalID: "original-conversation", Title: "Freedom notes", Source: "chatgpt", Project: "Philosophy", CreatedAt: "2025-01-01T00:00:00Z", UpdatedAt: "2025-02-01T00:00:00Z", Tags: []string{}, Messages: []model.Message{
		{ID: "msg_user", ConversationID: "conv_test", Role: "user", Text: "FWQ is a proposed measure of autonomy.", ContentHash: model.Hash([]byte("user-v1")), Active: true, Ordinal: 1},
		{ID: "msg_assistant", ConversationID: "conv_test", ParentID: "msg_user", Role: "assistant", Text: "An autonomy quotient is hypothetical, not an established result.", ContentHash: model.Hash([]byte("assistant-v1")), Active: true, Ordinal: 2},
		{ID: "msg_branch", ConversationID: "conv_test", ParentID: "msg_user", Role: "assistant", Text: "FWQ alternate branch of the autonomy conversation.", ContentHash: model.Hash([]byte("branch-v1")), Active: false, Ordinal: 3},
	}}
	other := model.Conversation{ID: "conv_other", Title: "Other project", Source: "chatgpt", Project: "Other", Tags: []string{}, Messages: []model.Message{{ID: "msg_other", ConversationID: "conv_other", Role: "user", Text: "Unrelated gardening text.", ContentHash: model.Hash([]byte("other-v1")), Active: true, Ordinal: 1}}}
	if _, err := store.Import(context.Background(), model.ImportBundle{Source: "chatgpt", Name: "fixture", Raw: []byte("fixture-v1"), Conversations: []model.Conversation{conversation, other}}, model.ImportOptions{}); err != nil {
		t.Fatal(err)
	}
	return store
}

type fakeOllama struct {
	requests     atomic.Int64
	failAt       atomic.Int64
	chatResponse string
	badDimension atomic.Bool
}

func (f *fakeOllama) handler(w http.ResponseWriter, r *http.Request) {
	requestNumber := f.requests.Add(1)
	w.Header().Set("Content-Type", "application/json")
	if failAt := f.failAt.Load(); failAt > 0 && requestNumber >= failAt {
		http.Error(w, `{"error":"model server interrupted"}`, http.StatusServiceUnavailable)
		return
	}
	switch r.URL.Path {
	case "/api/embed":
		var request struct {
			Model    string   `json:"model"`
			Input    []string `json:"input"`
			Truncate bool     `json:"truncate"`
		}
		if json.NewDecoder(r.Body).Decode(&request) != nil {
			http.Error(w, "bad input", 400)
			return
		}
		vectors := make([][]float32, len(request.Input))
		for i, text := range request.Input {
			switch {
			case strings.Contains(strings.ToLower(text), "gardening"):
				vectors[i] = []float32{0, 1, 0}
			case strings.Contains(text, "hypothetical"):
				vectors[i] = []float32{.9, .1, 0}
			default:
				vectors[i] = []float32{1, 0, 0}
			}
			if f.badDimension.Load() {
				vectors[i] = []float32{1, 0}
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"embeddings": vectors})
	case "/api/chat":
		text := f.chatResponse
		if text == "" {
			text = "FWQ was proposed as a measure of autonomy [S1]."
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"message": map[string]string{"role": "assistant", "content": text}, "done": true})
	default:
		http.NotFound(w, r)
	}
}

func fixtureEngine(t *testing.T) (*Engine, *fakeOllama) {
	t.Helper()
	fake := &fakeOllama{}
	server := httptest.NewServer(http.HandlerFunc(fake.handler))
	t.Cleanup(server.Close)
	return &Engine{Store: fixtureStore(t), Config: Config{BaseURL: server.URL, EmbeddingModel: "test-embedding", ChatModel: "test-chat", Timeout: time.Second}}, fake
}

func TestEmbeddingResumeSemanticMetadataAndRRF(t *testing.T) {
	e, fake := fixtureEngine(t)
	ctx := context.Background()
	report, err := e.BuildEmbeddings(ctx, false)
	if err != nil || report.Generated != 4 || report.Dimension != 3 {
		t.Fatalf("build: %+v %v", report, err)
	}
	calls := fake.requests.Load()
	report, err = e.BuildEmbeddings(ctx, false)
	if err != nil || report.Generated != 0 || report.Skipped != 4 || fake.requests.Load() != calls {
		t.Fatalf("resume: %+v %v", report, err)
	}
	result, err := e.Search(ctx, model.SearchOptions{Query: "freedom from:user", Mode: "semantic", Project: "Philosophy", Branch: "active"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Total != 1 || result.Results[0].MessageID != "msg_user" {
		t.Fatalf("metadata escaped: %+v", result)
	}
	result, err = e.Search(ctx, model.SearchOptions{Query: "FWQ", Mode: "hybrid", Branch: "all", Project: "Philosophy"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Mode != "hybrid" || result.Total != 3 {
		t.Fatalf("hybrid: %+v", result)
	}
	if result.Results[0].Scores.LexicalRank == 0 || result.Results[0].Scores.SemanticRank == 0 || result.Results[0].Scores.Fusion <= 0 {
		t.Fatalf("missing rank fusion: %+v", result.Results[0])
	}
	page, err := e.Search(ctx, model.SearchOptions{Query: "freedom", Mode: "semantic", Project: "Philosophy", Branch: "all", Limit: 1, Offset: 1})
	if err != nil || page.Total != 3 || len(page.Results) != 1 || page.Results[0].Rank != 2 || page.NextOffset == nil || *page.NextOffset != 2 {
		t.Fatalf("pagination: %+v %v", page, err)
	}
}

func TestOfflineAndMissingIndexAreExplicit(t *testing.T) {
	e, fake := fixtureEngine(t)
	ctx := context.Background()
	if _, err := e.Search(ctx, model.SearchOptions{Query: "FWQ", Mode: "semantic"}); err == nil {
		t.Fatal("semantic search pretended to work without an index")
	}
	result, err := e.Search(ctx, model.SearchOptions{Query: "FWQ", Mode: "hybrid"})
	if err != nil || result.Mode != "lexical" || len(result.Warnings) == 0 {
		t.Fatalf("missing fallback: %+v %v", result, err)
	}
	if fake.requests.Load() != 0 {
		t.Fatal("missing index must not call inference")
	}
	if _, err := e.BuildEmbeddings(ctx, false); err != nil {
		t.Fatal(err)
	}
	calls := fake.requests.Load()
	e.Config.Offline = true
	if _, err := e.Search(ctx, model.SearchOptions{Query: "FWQ", Mode: "semantic"}); err == nil {
		t.Fatal("offline semantic query should fail")
	}
	result, err = e.Search(ctx, model.SearchOptions{Query: "FWQ", Mode: "hybrid"})
	if err != nil || result.Mode != "lexical" || len(result.Warnings) == 0 {
		t.Fatalf("offline fallback: %+v %v", result, err)
	}
	if _, err := e.BuildEmbeddings(ctx, false); err == nil {
		t.Fatal("offline build should fail")
	}
	if fake.requests.Load() != calls {
		t.Fatal("offline operation made a network request")
	}
}

func TestFailedForceBuildPreservesEntirePreviousIndex(t *testing.T) {
	e, fake := fixtureEngine(t)
	ctx := context.Background()
	conversation := model.Conversation{ID: "conv_batches", Title: "Batch test", Source: "markdown", Tags: []string{}}
	for i := 0; i < 17; i++ {
		text := fmt.Sprintf("Autonomy archive item %d.", i)
		conversation.Messages = append(conversation.Messages, model.Message{ID: fmt.Sprintf("msg_batch_%d", i), ConversationID: conversation.ID, Role: "user", Text: text, ContentHash: model.Hash([]byte(text)), Active: true, Ordinal: i})
	}
	if _, err := e.Store.Import(ctx, model.ImportBundle{Source: "markdown", Raw: []byte("batch-fixture"), Conversations: []model.Conversation{conversation}}, model.ImportOptions{}); err != nil {
		t.Fatal(err)
	}
	initial, err := e.BuildEmbeddings(ctx, false)
	if err != nil || initial.Generated <= 16 {
		t.Fatalf("initial multi-batch build: %+v %v", initial, err)
	}
	fake.badDimension.Store(true)
	fake.failAt.Store(fake.requests.Load() + 2)
	report, err := e.BuildEmbeddings(ctx, true)
	if err == nil || report.Generated != 0 || len(report.Warnings) == 0 {
		t.Fatalf("failed force report: %+v %v", report, err)
	}
	key, err := e.Config.ModelKey()
	if err != nil {
		t.Fatal(err)
	}
	preserved, err := e.Store.Embeddings(ctx, key)
	if err != nil || len(preserved) != initial.Generated {
		t.Fatalf("old index incomplete after failed rebuild: %d %v", len(preserved), err)
	}
	for _, embedding := range preserved {
		if len(embedding.Vector) != 3 {
			t.Fatal("failed force rebuild partially replaced the existing model index")
		}
	}
	fake.failAt.Store(0)
	report, err = e.BuildEmbeddings(ctx, true)
	if err != nil || report.Generated != initial.Generated || report.Dimension != 2 {
		t.Fatalf("successful atomic replacement: %+v %v", report, err)
	}
}

func TestInvalidVectorsDimensionsAndStaleHashes(t *testing.T) {
	for _, vector := range [][]float32{nil, {0, 0}, {float32(math.NaN()), 1}, {float32(math.Inf(1)), 1}} {
		if validateVector(vector) == nil {
			t.Fatalf("accepted invalid vector: %v", vector)
		}
	}
	e, fake := fixtureEngine(t)
	ctx := context.Background()
	if _, err := e.BuildEmbeddings(ctx, false); err != nil {
		t.Fatal(err)
	}
	fake.badDimension.Store(true)
	if _, err := e.Search(ctx, model.SearchOptions{Query: "freedom", Mode: "semantic"}); err == nil || !strings.Contains(err.Error(), "dimension") {
		t.Fatalf("mismatched dimension not rejected: %v", err)
	}
	fake.badDimension.Store(false)
	if _, err := e.Store.DB.Exec("UPDATE embeddings SET content_hash='obsolete'"); err != nil {
		t.Fatal(err)
	}
	calls := fake.requests.Load()
	if _, err := e.Search(ctx, model.SearchOptions{Query: "freedom", Mode: "semantic"}); err == nil {
		t.Fatalf("stale embeddings not rejected: %v", err)
	}
	if fake.requests.Load() != calls {
		t.Fatal("stale index should not call inference")
	}
	report, err := e.BuildEmbeddings(ctx, false)
	if err != nil || report.Generated != 4 {
		t.Fatalf("stale embeddings not regenerated: %+v %v", report, err)
	}
}

func TestContextBudgetRangesAndSources(t *testing.T) {
	e, _ := fixtureEngine(t)
	ctx := context.Background()
	text := strings.Repeat("FWQ Überlegungen zur Freiheit. ", 150)
	c := model.Conversation{ID: "conv_long", Title: "Long note", Source: "markdown", Tags: []string{}, Messages: []model.Message{{ID: "msg_long", ConversationID: "conv_long", Role: "user", Text: text, ContentHash: model.Hash([]byte(text)), Active: true}}}
	if _, err := e.Store.Import(ctx, model.ImportBundle{Source: "markdown", Raw: []byte("long-note"), Conversations: []model.Conversation{c}}, model.ImportOptions{}); err != nil {
		t.Fatal(err)
	}
	pack, err := e.Context(ctx, model.ContextOptions{Search: model.SearchOptions{Query: "Überlegungen", Mode: "lexical"}, MaxTokens: 850, Neighbors: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(pack.Items) == 0 || pack.EstimatedTokens != len(pack.Markdown) || pack.EstimatedTokens > 850 {
		t.Fatalf("budget violated: %+v", pack)
	}
	if !utf8.ValidString(pack.Markdown) {
		t.Fatal("context splits UTF-8")
	}
	if len(pack.Warnings) == 0 {
		t.Fatal("truncation must be explicit")
	}
	for _, item := range pack.Items {
		m, err := e.Store.GetMessage(ctx, item.Source.MessageID)
		if err != nil {
			t.Fatal(err)
		}
		if item.Text != string([]rune(m.Text)[item.Source.Start:item.Source.End]) {
			t.Fatal("source offsets no longer identify the excerpt")
		}
		if item.Source.ContentHash != m.ContentHash {
			t.Fatal("missing revision identity")
		}
	}
}

func TestAskValidatesLabelsAndNoEvidenceSkipsModel(t *testing.T) {
	e, fake := fixtureEngine(t)
	ctx := context.Background()
	answer, err := e.Ask(ctx, "FWQ", "lexical", 4000)
	if err != nil || !answer.CitationValid || len(answer.Citations) != 1 {
		t.Fatalf("ask: %+v %v", answer, err)
	}
	if answer.Context.Items[0].Source.URI == "" || !strings.Contains(answer.Grounding, "not automatically verified") {
		t.Fatal("missing provenance qualification")
	}
	fake.chatResponse = "Invented source [S999]."
	answer, err = e.Ask(ctx, "FWQ", "lexical", 4000)
	if err != nil || answer.CitationValid || len(answer.Warnings) == 0 {
		t.Fatalf("invalid citation accepted: %+v %v", answer, err)
	}
	calls := fake.requests.Load()
	answer, err = e.Ask(ctx, "nonexistentuniquephrase", "lexical", 4000)
	if err != nil || fake.requests.Load() != calls || len(answer.Context.Items) != 0 {
		t.Fatalf("no evidence: %+v %v", answer, err)
	}
}

func TestInferenceTransportPolicyAndCancellation(t *testing.T) {
	cfg := Config{BaseURL: "http://example.com:11434", EmbeddingModel: "test"}
	if _, err := cfg.embed(context.Background(), []string{"private"}); err == nil || !strings.Contains(err.Error(), "remote inference") {
		t.Fatalf("remote accepted: %v", err)
	}
	for _, base := range []string{"file:///etc/passwd", "http://user:pass@localhost:11434", "http://localhost:11434?token=x"} {
		cfg.BaseURL = base
		if _, err := cfg.ModelKey(); err == nil {
			t.Fatalf("unsafe endpoint accepted: %s", base)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://example.com/api/embed", http.StatusFound)
	}))
	defer server.Close()
	cfg.BaseURL = server.URL
	if _, err := cfg.embed(context.Background(), []string{"private"}); err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("redirect accepted: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := cfg.embed(ctx, []string{"private"}); err == nil {
		t.Fatal("cancelled request succeeded")
	}
}

func TestRRFUsesRanksAndStableTies(t *testing.T) {
	lexical := []model.SearchResult{{ID: "a", Scores: model.Scores{BM25: -100}}, {ID: "b", Scores: model.Scores{BM25: -1}}}
	semantic := []model.SearchResult{{ID: "b", Scores: model.Scores{Cosine: .9}}, {ID: "a", Scores: model.Scores{Cosine: .8}}}
	result := fuse(lexical, semantic)
	if len(result) != 2 || result[0].ID != "a" || result[1].ID != "b" {
		t.Fatalf("stable rank tie: %+v", result)
	}
	expected := 1.0/61 + 1.0/62
	if math.Abs(result[0].Scores.Fusion-expected) > 1e-12 {
		t.Fatal("RRF mixed score scales")
	}
}

func TestExtractionDoesNotTrustInventedProvenance(t *testing.T) {
	e, fake := fixtureEngine(t)
	fake.chatResponse = `{"proposals":[{"title":"Autonomy measure","text":"The user proposed an autonomy measure.","source_labels":["S1"]}]}`
	out, err := e.Extract(context.Background(), "FWQ", "idea", 4000)
	if err != nil || len(out.Proposals) != 1 || out.Proposals[0].Status != "proposed" || len(out.Proposals[0].Sources) != 1 {
		t.Fatalf("extraction: %+v %v", out, err)
	}
	fake.chatResponse = `{"proposals":[{"title":"Invented","text":"Invented","source_labels":["S500"]}]}`
	if _, err := e.Extract(context.Background(), "FWQ", "idea", 4000); err == nil {
		t.Fatal("invented extraction provenance accepted")
	}
	stats, err := e.Store.Stats(context.Background())
	if err != nil || stats.Memories != 0 {
		t.Fatal("extraction mutated curated memories")
	}
}
