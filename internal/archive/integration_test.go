package archive_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SimonWaldherr/chatgpt-archive-viewer/internal/archive"
	"github.com/SimonWaldherr/chatgpt-archive-viewer/internal/importer"
	"github.com/SimonWaldherr/chatgpt-archive-viewer/internal/model"
)

func testStore(t *testing.T) *archive.Store {
	t.Helper()
	store, err := archive.Init(filepath.Join(t.TempDir(), "knowledge.cav"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func TestInitDoesNotOverwriteExistingManifest(t *testing.T) {
	directory := t.TempDir()
	manifest := filepath.Join(directory, "manifest.json")
	original := []byte(`{"application":"another-tool","important":"keep this"}`)
	if err := os.WriteFile(manifest, original, 0600); err != nil {
		t.Fatal(err)
	}
	store, err := archive.Init(directory)
	if store != nil {
		store.Close()
	}
	after, readErr := os.ReadFile(manifest)
	if readErr != nil || !bytes.Equal(original, after) {
		t.Fatalf("init overwrote an existing manifest: %q (%v)", after, readErr)
	}
	if err == nil {
		t.Fatal("init should report the conflicting existing manifest")
	}
}

func TestWorkspacePathsPreserveUnicodeAndURIMetacharacters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Archive #1 % café.cav")
	store, err := archive.Init(path)
	if err != nil {
		t.Fatal(err)
	}
	importBundle(t, store, realisticBundle(t, 1748865700, "Escaped path evidence."))
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	reader, err := archive.Open(path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if response := search(t, reader, `"Escaped path"`); response.Total != 1 {
		t.Fatal("read-only URI did not reopen the same workspace")
	}
}

func realisticBundle(t *testing.T, updated int64, activeText string) model.ImportBundle {
	t.Helper()
	message := func(id, parent, role, text string, created int64) map[string]any {
		return map[string]any{"parent": parent, "message": map[string]any{"id": id, "author": map[string]any{"role": role}, "create_time": created, "content": map[string]any{"content_type": "text", "parts": []any{text}}, "metadata": map[string]any{"model_slug": "gpt-4o"}}}
	}
	current := message("current", "user", "assistant", activeText, 1748865600)
	currentMessage := current["message"].(map[string]any)
	currentMessage["content"] = map[string]any{"content_type": "multimodal_text", "parts": []any{activeText, map[string]any{"content_type": "image_asset_pointer", "asset_pointer": "image-1"}, map[string]any{"content_type": "audio_asset_pointer", "asset_pointer": "audio-1"}}}
	input := []any{map[string]any{
		"id": "realistic-chat", "title": "Architecture review", "create_time": 1735689600, "update_time": updated, "current_node": "current", "is_archived": false,
		"mapping": map[string]any{
			"root":        map[string]any{"parent": nil, "message": nil},
			"user":        message("user", "root", "user", "FWQ autonomy Café Straße; rejected cloud service.", 1748779200),
			"alternative": message("alternative", "user", "assistant", "Abandoned branch with oldprototype.", 1748865500),
			"current":     current,
		},
	}}
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := importer.Parse(raw, "conversations.json")
	if err != nil {
		t.Fatal(err)
	}
	return bundle
}

func importBundle(t *testing.T, store *archive.Store, bundle model.ImportBundle) model.ImportReport {
	t.Helper()
	report, err := store.Import(context.Background(), bundle, model.ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return report
}
func search(t *testing.T, store *archive.Store, query string) model.SearchResponse {
	t.Helper()
	response, err := store.LexicalSearch(context.Background(), model.SearchOptions{Query: query, Limit: 1000})
	if err != nil {
		t.Fatalf("search %q: %v", query, err)
	}
	return response
}

func TestImportIdempotencyRevisionsAndVectorInvalidation(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	first := realisticBundle(t, 1748865700, "Current answer uses local SQLite storage.\n```go\nfunc search() {}\n```")
	report := importBundle(t, store, first)
	if report.Added != 4 || report.Updated != 0 {
		t.Fatalf("unexpected import report: %+v", report)
	}
	initial, err := store.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	report = importBundle(t, store, first)
	after, err := store.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if initial != after || report.Added != 0 || report.Unchanged != 4 {
		t.Fatalf("repeat import not idempotent: %+v; %+v", report, after)
	}
	results := search(t, store, "SQLite")
	if len(results.Results) != 1 {
		t.Fatal("initial message not searchable")
	}
	result := results.Results[0]
	chunks, err := store.Chunks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var target model.Chunk
	for _, chunk := range chunks {
		if chunk.ID == result.ID {
			target = chunk
		}
	}
	if err = store.PutEmbeddings(ctx, []model.Embedding{{ChunkID: target.ID, ContentHash: target.ContentHash, Model: "test-model", Vector: []float32{1, 0}}}); err != nil {
		t.Fatal(err)
	}
	second := realisticBundle(t, 1748865800, "Refined answer uses an embedded database.")
	report = importBundle(t, store, second)
	if report.Updated != 1 || report.Unchanged != 3 {
		t.Fatalf("revision report wrong: %+v", report)
	}
	if search(t, store, "SQLite").Total != 0 || search(t, store, "Refined").Total != 1 {
		t.Fatal("FTS still contains stale text")
	}
	embeddings, err := store.Embeddings(ctx, "test-model")
	if err != nil {
		t.Fatal(err)
	}
	if len(embeddings) != 0 {
		t.Fatal("stale embedding survived text revision")
	}
	revisions, err := store.Revisions(ctx, result.MessageID)
	if err != nil {
		t.Fatal(err)
	}
	if len(revisions) != 2 {
		t.Fatalf("want two source revisions, got %d", len(revisions))
	}
	conversationRevisions, err := store.Revisions(ctx, "cav://conversations/"+result.ConversationID)
	if err != nil || len(conversationRevisions) != 2 {
		t.Fatalf("conversation metadata history is unavailable: %v, %d revisions", err, len(conversationRevisions))
	}
	var old model.Message
	if err = json.Unmarshal(revisions[0], &old); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(old.Text, "SQLite") || old.ContentHash != result.Source.ContentHash {
		t.Fatal("old source evidence lost")
	}
	if err = store.PutEmbeddings(ctx, []model.Embedding{{ChunkID: target.ID, ContentHash: target.ContentHash, Model: "test-model", Vector: []float32{1, 0}}}); err == nil {
		t.Fatal("accepted embedding of deleted stale chunk")
	}
	// An unseen but older snapshot must not roll back current text or selection.
	older := realisticBundle(t, 1748865600, "Obsolete answer should never replace current content.")
	report = importBundle(t, store, older)
	if len(report.Warnings) == 0 || search(t, store, "Obsolete").Total != 0 || search(t, store, "Refined").Total != 1 {
		t.Fatal("older snapshot rolled back current text")
	}
}

func TestQuotedOperatorsAndPaths(t *testing.T) {
	store := testStore(t)
	importBundle(t, store, realisticBundle(t, 1748865700, "Use the OR operator. The file is src/main.go and the literal filter is title:archive."))
	for _, q := range []string{`"OR"`, `"src/main.go"`, `"title:archive"`} {
		if response := search(t, store, q); response.Total != 1 {
			t.Errorf("quoted text %s did not identify its source: %+v", q, response)
		}
	}
	if response := search(t, store, `"src/other.go"`); response.Total != 0 {
		t.Fatal("quoted path was split into OR terms")
	}
}

func TestBranchesRoleScopeAndGraphNeighbors(t *testing.T) {
	store := testStore(t)
	bundle := realisticBundle(t, 1748865700, "Only the assistant mentioned confidentialneedle.")
	importBundle(t, store, bundle)
	if search(t, store, "oldprototype").Total != 0 || search(t, store, "oldprototype branch:all").Total != 1 {
		t.Fatal("active/all branch filtering wrong")
	}
	if search(t, store, "confidentialneedle from:user").Total != 0 || search(t, store, "confidentialneedle from:assistant").Total != 1 {
		t.Fatal("role filter matched a different author's message")
	}
	if search(t, store, "FWQ from:user").Total != 1 {
		t.Fatal("own message not searchable")
	}
	userID := model.StableID("msg", bundle.Conversations[0].ID, "user")
	neighbors, err := store.Neighbors(context.Background(), userID, 3)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range neighbors {
		if strings.Contains(m.Text, "oldprototype") || strings.Contains(m.Text, "confidentialneedle") {
			t.Fatal("neighbors crossed an ambiguous branch")
		}
	}
	// Omitted branches are retained but become inactive when a newer export omits them.
	var raw []map[string]any
	if err = json.Unmarshal(bundle.Raw, &raw); err != nil {
		t.Fatal(err)
	}
	raw[0]["update_time"] = 1748865800.0
	delete(raw[0]["mapping"].(map[string]any), "alternative")
	encoded, _ := json.Marshal(raw)
	updated, err := importer.Parse(encoded, "new.json")
	if err != nil {
		t.Fatal(err)
	}
	importBundle(t, store, updated)
	if search(t, store, "oldprototype branch:all").Total != 1 || search(t, store, "oldprototype").Total != 0 {
		t.Fatal("omitted historical branch was lost or incorrectly reactivated")
	}
}

func TestActiveBranchSelectionUpdatesWithoutContentRevision(t *testing.T) {
	store := testStore(t)
	bundle := realisticBundle(t, 1748865700, "The current answer remains unchanged.")
	importBundle(t, store, bundle)
	var raw []map[string]any
	if err := json.Unmarshal(bundle.Raw, &raw); err != nil {
		t.Fatal(err)
	}
	raw[0]["update_time"] = 1748865800.0
	raw[0]["current_node"] = "alternative"
	encoded, _ := json.Marshal(raw)
	changed, err := importer.Parse(encoded, "selection-changed.json")
	if err != nil {
		t.Fatal(err)
	}
	report := importBundle(t, store, changed)
	if report.Updated != 0 || report.Unchanged != 4 {
		t.Fatalf("branch selection created unnecessary content revisions: %+v", report)
	}
	if search(t, store, "oldprototype").Total != 1 || search(t, store, "unchanged").Total != 0 {
		t.Fatal("branch selection was ignored because message content hashes did not change")
	}
	c, err := store.GetConversation(context.Background(), bundle.Conversations[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if c.ActiveNodeID != changed.Conversations[0].ActiveNodeID {
		t.Fatal("conversation's selected node does not match the current branch")
	}
	for _, message := range c.Messages {
		if message.ExternalID == "current" && message.Active {
			t.Fatal("conversation API returned stale active state")
		}
	}
}

func TestOlderSnapshotRetainsPreviouslyUnseenHistory(t *testing.T) {
	store := testStore(t)
	newer := realisticBundle(t, 1748865800, "Newest authoritative answer.")
	var raw []map[string]any
	if err := json.Unmarshal(newer.Raw, &raw); err != nil {
		t.Fatal(err)
	}
	delete(raw[0]["mapping"].(map[string]any), "alternative")
	encoded, _ := json.Marshal(raw)
	newer, err := importer.Parse(encoded, "newer.json")
	if err != nil {
		t.Fatal(err)
	}
	importBundle(t, store, newer)
	older := realisticBundle(t, 1748865700, "Older superseded answer.")
	importBundle(t, store, older)
	if search(t, store, "Newest").Total != 1 || search(t, store, "superseded").Total != 0 {
		t.Fatal("older snapshot replaced the current answer")
	}
	if search(t, store, "oldprototype branch:all").Total != 1 {
		t.Fatal("previously unseen historical branch was skipped with the older snapshot")
	}
	if search(t, store, "oldprototype").Total != 0 {
		t.Fatal("historical branch replaced the selected current branch")
	}
	currentID := model.StableID("msg", newer.Conversations[0].ID, "current")
	revisions, err := store.Revisions(context.Background(), currentID)
	if err != nil {
		t.Fatal(err)
	}
	foundOlder := false
	for _, raw := range revisions {
		var message model.Message
		if err := json.Unmarshal(raw, &message); err != nil {
			t.Fatal(err)
		}
		foundOlder = foundOlder || strings.Contains(message.Text, "superseded")
	}
	if !foundOlder {
		t.Fatal("older message evidence was discarded instead of retained as a revision")
	}
}

func TestBM25OperatorsUnicodeAndMetadata(t *testing.T) {
	store := testStore(t)
	bundle := realisticBundle(t, 1748865700, "Current answer uses local SQLite storage.\n```go\nfunc search() {}\n```")
	importBundle(t, store, bundle)
	ctx := context.Background()
	id := bundle.Conversations[0].ID
	if err := store.CreateProject(ctx, "R3", "Knowledge retrieval"); err != nil {
		t.Fatal(err)
	}
	if err := store.AssignProject(ctx, id, "R3"); err != nil {
		t.Fatal(err)
	}
	if err := store.Tag(ctx, id, "important", false); err != nil {
		t.Fatal(err)
	}
	cases := map[string]int{
		"FWQ autonomy":            1,
		"FWQ SQLite":              0,
		"FWQ OR SQLite":           2,
		"FWQ/SQLite":              2,
		`"local SQLite"`:          1,
		`SQLite -"cloud service"`: 1,
		`FWQ -"cloud service"`:    0,
		`FWQ -"service cloud"`:    1,
		"cafe":                    1,
		"stra*":                   1,
		`title:"Architecture review" source:chatgpt project:R3 tag:important from:user created:2025 after:2025-06-01 before:2025-06-02`: 1,
		"SQLite model:gpt-4 has:code lang:go": 1,
		"SQLite is:archived":                  0,
		"SQLite is:active messages:>=3":       1,
		"SQLite project:wrong":                0,
	}
	for query, total := range cases {
		t.Run(query, func(t *testing.T) {
			result := search(t, store, query)
			if result.Total != total {
				t.Fatalf("want %d, got %d", total, result.Total)
			}
		})
	}
	ordered := search(t, store, "FWQ OR SQLite")
	for i := 1; i < len(ordered.Results); i++ {
		if ordered.Results[i-1].Scores.BM25 > ordered.Results[i].Scores.BM25 {
			t.Fatal("BM25 scores not sorted")
		}
	}
	page, err := store.LexicalSearch(ctx, model.SearchOptions{Query: "FWQ OR SQLite", Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 2 || page.NextOffset == nil || *page.NextOffset != 1 || len(page.Results) != 1 {
		t.Fatal("pagination metadata wrong")
	}
	for _, query := range []string{`"unclosed`, `OR FWQ`, `FWQ OR`, `FWQ OR from:user`, `created:2025-99`, `messages:3..1`, `has:unicorn`, `branch:no`} {
		if _, err := store.LexicalSearch(ctx, model.SearchOptions{Query: query}); err == nil {
			t.Errorf("accepted malformed query %q", query)
		}
	}
}

func TestRealChatGPTAttachmentFilters(t *testing.T) {
	store := testStore(t)
	importBundle(t, store, realisticBundle(t, 1748865700, "Illustrated answer."))
	for _, feature := range []string{"image", "audio", "attachment"} {
		t.Run(feature, func(t *testing.T) {
			if result := search(t, store, "has:"+feature+" from:assistant"); result.Total != 1 {
				t.Fatalf("real ChatGPT %s pointer not recognized; got %d", feature, result.Total)
			}
		})
	}
}

func TestChunkProvenanceUsesOriginalRuneOffsets(t *testing.T) {
	store := testStore(t)
	text := strings.Repeat("Ä 😀 日本語 café. ", 420) + "\nThe final retrieval needle.\n"
	bundle, err := importer.Parse([]byte(text), "unicode.txt")
	if err != nil {
		t.Fatal(err)
	}
	importBundle(t, store, bundle)
	result := search(t, store, "needle")
	if len(result.Results) != 1 {
		t.Fatalf("want final chunk, got %d", len(result.Results))
	}
	found := result.Results[0]
	runes := []rune(text)
	if found.Source.Start <= 0 || found.Source.End > len(runes) || string(runes[found.Source.Start:found.Source.End]) != found.Text {
		t.Fatal("chunk offsets are not valid rune positions into original message")
	}
	if found.Source.ContentHash != bundle.Conversations[0].Messages[0].ContentHash {
		t.Fatal("source reference does not identify message revision")
	}
	shown, err := store.Show(context.Background(), found.Source.URI)
	if err != nil {
		t.Fatal(err)
	}
	if shown.(model.Message).Text != text {
		t.Fatal("source URI did not resolve original message")
	}
}

func fileState(t *testing.T, directory string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(directory, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		// SQLite readers update shared-memory lock markers even when they make no
		// durable or logical writes. Check database/WAL/original bytes, not locks.
		if strings.HasSuffix(path, "-shm") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		relative, _ := filepath.Rel(directory, path)
		files[relative] = model.Hash(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestDryRunAndReadOnlyCannotMutateWorkspace(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	bundle := realisticBundle(t, 1748865700, "A local answer.")
	before := fileState(t, store.Path)
	report, err := store.Import(ctx, bundle, model.ImportOptions{DryRun: true})
	if err != nil || !report.DryRun || report.Added != 4 {
		t.Fatalf("dry run report: %+v, %v", report, err)
	}
	if after := fileState(t, store.Path); !reflect.DeepEqual(before, after) {
		t.Fatalf("dry-run touched workspace files: before=%v after=%v", before, after)
	}
	importBundle(t, store, bundle)
	readOnly, err := archive.Open(store.Path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer readOnly.Close()
	if _, err = readOnly.Import(ctx, bundle, model.ImportOptions{}); !errors.Is(err, archive.ErrReadOnly) {
		t.Fatalf("read-only import: %v", err)
	}
	if err = readOnly.RebuildIndex(ctx); !errors.Is(err, archive.ErrReadOnly) {
		t.Fatalf("read-only rebuild: %v", err)
	}
	if err = readOnly.CreateProject(ctx, "forbidden", ""); !errors.Is(err, archive.ErrReadOnly) {
		t.Fatalf("read-only project: %v", err)
	}
	if _, err = readOnly.DB.ExecContext(ctx, "DELETE FROM messages"); err == nil {
		t.Fatal("SQLite read-only connection accepted write")
	}
	if got := search(t, readOnly, "local"); got.Total != 1 {
		t.Fatal("read-only search unavailable")
	}
}

func TestCanonicalExportRoundTripAndSafeHTML(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	bundle := realisticBundle(t, 1748865700, `Example </script><script>alert("untrusted")</script> and <img src=x onerror=alert(1)>`)
	importBundle(t, store, bundle)
	original, err := store.Conversations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"json", "jsonl"} {
		t.Run(format, func(t *testing.T) {
			var out bytes.Buffer
			if err := store.Export(ctx, &out, format, nil); err != nil {
				t.Fatal(err)
			}
			parsed, err := importer.Parse(out.Bytes(), "export."+format)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(original, parsed.Conversations) {
				want, _ := json.MarshalIndent(original, "", "  ")
				got, _ := json.MarshalIndent(parsed.Conversations, "", "  ")
				// Pretty JSON may change the whitespace in json.RawMessage
				// metadata. Compare normalized JSON values without discarding
				// numeric precision, IDs, hashes or unknown metadata fields.
				if !bytes.Equal(want, got) {
					t.Fatalf("canonical export/reimport changed data:\nwant=%s\ngot=%s", want, got)
				}
			}
		})
	}
	var html bytes.Buffer
	if err = store.Export(ctx, &html, "html", nil); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(html.String(), `</script><script>alert`) || strings.Count(html.String(), "<script>") != 1 {
		t.Fatal("untrusted archive escaped the script data context")
	}
	portable, err := importer.Parse(html.Bytes(), "portable.html")
	if err != nil {
		t.Fatal(err)
	}
	c := portable.Conversations[0]
	if c.Title != original[0].Title || len(c.Messages) != len(original[0].Messages) {
		t.Fatal("portable HTML lost conversation content")
	}
	var renderedText string
	for _, m := range c.Messages {
		if m.Active && strings.Contains(m.Text, "untrusted") {
			renderedText = m.Text
		}
	}
	if renderedText == "" {
		t.Fatal("portable HTML lost exact original text")
	}
}

func TestPortableHTMLPreservesDates(t *testing.T) {
	store := testStore(t)
	bundle := realisticBundle(t, 1748865700, "Dated answer.")
	importBundle(t, store, bundle)
	var out bytes.Buffer
	if err := store.Export(context.Background(), &out, "html", nil); err != nil {
		t.Fatal(err)
	}
	parsed, err := importer.Parse(out.Bytes(), "chat.html")
	if err != nil {
		t.Fatal(err)
	}
	c := parsed.Conversations[0]
	if c.CreatedAt != bundle.Conversations[0].CreatedAt || c.UpdatedAt != bundle.Conversations[0].UpdatedAt {
		t.Fatalf("HTML export lost creation/update dates: %q, %q", c.CreatedAt, c.UpdatedAt)
	}
	for _, m := range c.Messages {
		if m.Text == "FWQ autonomy Café Straße; rejected cloud service." && m.CreatedAt == "" {
			t.Fatal("HTML export lost message timestamp")
		}
	}
}

func TestWALBackupRestoreAndDoctor(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	bundle := realisticBundle(t, 1748865700, "Durable local answer.")
	importBundle(t, store, bundle)
	if _, err := os.Stat(filepath.Join(store.Path, "archive.sqlite-wal")); err != nil {
		t.Fatal("test needs uncheckpointed WAL database")
	}
	// CLI backup opens the source read-only while the original writer can still
	// have uncheckpointed WAL data. Snapshotting must handle both conditions.
	backupSource, err := archive.Open(store.Path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer backupSource.Close()
	backup := filepath.Join(t.TempDir(), "backup.cav.zip")
	if err := backupSource.Backup(ctx, backup); err != nil {
		t.Fatal(err)
	}
	if err := backupSource.Backup(ctx, backup); err == nil {
		t.Fatal("backup unexpectedly overwrote an existing file")
	}
	restoredPath := filepath.Join(t.TempDir(), "restored")
	if err := archive.Restore(ctx, backup, restoredPath); err != nil {
		t.Fatal(err)
	}
	restored, err := archive.Open(restoredPath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	expected, err := store.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	actual, err := restored.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if expected != actual {
		t.Fatalf("WAL content missing from backup: want %+v got %+v", expected, actual)
	}
	if got := search(t, restored, "Durable"); got.Total != 1 {
		t.Fatal("restored FTS did not include WAL content")
	}
	health, err := restored.Doctor(ctx)
	if err != nil || !health.OK {
		t.Fatalf("restored health: %+v %v", health, err)
	}
	original := filepath.Join(restoredPath, "originals", model.Hash(bundle.Raw))
	if err = os.WriteFile(original, []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	health, err = restored.Doctor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if health.OK || len(health.CorruptOriginals) != 1 {
		t.Fatal("doctor missed original corruption")
	}
	if err = os.Remove(original); err != nil {
		t.Fatal(err)
	}
	health, err = restored.Doctor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if health.OK || len(health.MissingOriginals) != 1 {
		t.Fatal("doctor missed missing original")
	}
	if err = archive.Restore(ctx, backup, restoredPath); err == nil {
		t.Fatal("restore overwrote an existing workspace")
	}
}

func TestSearchSQLMetacharactersAreData(t *testing.T) {
	store := testStore(t)
	importBundle(t, store, realisticBundle(t, 1748865700, "Needle in local database."))
	for _, term := range []string{`title:"' OR 1=1 --"`, `project:"' OR 1=1 --"`, `tag:"'); DROP TABLE messages; --"`} {
		if result := search(t, store, term); result.Total != 0 {
			t.Fatalf("metacharacters became query logic: %s", term)
		}
	}
	if result := search(t, store, "Needle"); result.Total != 1 {
		t.Fatal("workspace damaged by SQL metacharacters")
	}
}
