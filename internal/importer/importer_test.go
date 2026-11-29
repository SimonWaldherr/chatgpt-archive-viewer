package importer

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SimonWaldherr/chatgpt-archive-viewer/internal/model"
)

const branchedArchive = `[{"id":"test-chat","title":"Über Café: FWQ","create_time":0,"update_time":1700000000,"current_node":"b","mapping":{
"root":{"message":null,"parent":null},
"u":{"parent":"root","message":{"id":"user-id","author":{"role":"user"},"create_time":1690000000,"content":{"content_type":"text","parts":["Wie messe ich freien Willen?"]}}},
"a":{"parent":"u","message":{"id":"a","author":{"role":"assistant"},"create_time":1690000001,"content":{"content_type":"text","parts":["Alternative Antwort"]},"metadata":{"model_slug":"gpt-4o"}}},
"b":{"parent":"u","message":{"id":"b","author":{"role":"assistant"},"create_time":1690000002,"content":{"content_type":"multimodal_text","parts":["FWQ bedeutet Autonomie.",{"content_type":"image_asset_pointer","asset_pointer":"file://image.png"}]}}}
}}]`

func TestChatGPTPreservesGraphAndStableIDs(t *testing.T) {
	bundle, err := Parse([]byte(branchedArchive), "conversations.json")
	if err != nil {
		t.Fatal(err)
	}
	if bundle.Source != "chatgpt" || len(bundle.Conversations) != 1 {
		t.Fatalf("bad bundle: %#v", bundle)
	}
	c := bundle.Conversations[0]
	if len(c.Messages) != 4 {
		t.Fatalf("lost graph nodes: %d", len(c.Messages))
	}
	if c.CreatedAt != "1970-01-01T00:00:00Z" {
		t.Fatalf("Unix zero timestamp lost: %s", c.CreatedAt)
	}
	node := func(id string) model.Message {
		t.Helper()
		for _, m := range c.Messages {
			if m.ID == model.StableID("msg", c.ID, id) {
				return m
			}
		}
		t.Fatalf("missing node %s", id)
		return model.Message{}
	}
	if node("a").Active || !node("b").Active || !node("root").Active || !node("u").Active {
		t.Fatal("incorrect active path")
	}
	if node("a").ParentID != node("u").ID || node("b").ParentID != node("u").ID {
		t.Fatal("branch parents lost")
	}
	if node("u").ExternalID != "user-id" {
		t.Fatal("provider message identity lost")
	}
	if node("b").Text != "FWQ bedeutet Autonomie.\n\n[Image]" || len(node("b").Blocks) != 2 {
		t.Fatal("multimodal content lost")
	}
	if node("b").Blocks[1].Reference != "file://image.png" {
		t.Fatal("attachment reference lost")
	}
	if node("a").Model != "gpt-4o" {
		t.Fatal("model metadata lost")
	}
	reordered := strings.Replace(branchedArchive, `"current_node":"b"`, `"current_node":"a"`, 1)
	another, err := Parse([]byte(reordered), "a-new-filename.json")
	if err != nil {
		t.Fatal(err)
	}
	for index, message := range c.Messages {
		other := another.Conversations[0].Messages[index]
		if message.ID != other.ID || message.ContentHash != other.ContentHash {
			t.Fatal("selection or filename changed identity/content hash")
		}
	}
	if !bytes.Equal(bundle.Raw, []byte(branchedArchive)) {
		t.Fatal("original source bytes changed")
	}
}

func TestChatGPTMissingCurrentNode(t *testing.T) {
	input := strings.Replace(branchedArchive, `"current_node":"b",`, "", 1)
	for i := 0; i < 8; i++ {
		bundle, err := Parse([]byte(input), "conversations.json")
		if err != nil {
			t.Fatal(err)
		}
		c := bundle.Conversations[0]
		if len(bundle.Warnings) != 1 || c.ActiveNodeID != model.StableID("msg", c.ID, "b") {
			t.Fatalf("bad fallback: %#v", bundle.Warnings)
		}
		if len(c.Messages) != 4 {
			t.Fatal("fallback discarded branches")
		}
	}
}

func TestMalformedGraphs(t *testing.T) {
	cases := map[string]string{
		"cycle":          `[{"id":"bad","mapping":{"a":{"parent":"b"},"b":{"parent":"a"}}}]`,
		"missing parent": `[{"id":"bad","mapping":{"a":{"parent":"absent"}}}]`,
		"current node":   `[{"id":"bad","current_node":"absent","mapping":{"a":{"parent":null}}}]`,
		"wrong mapping":  `[{"id":"bad","mapping":[]}]`,
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(input), "bad.json"); err == nil {
				t.Fatal("accepted malformed graph")
			}
		})
	}
}

func TestJSONWrapperAndDuplicateIDs(t *testing.T) {
	wrapped := `{"conversations":` + branchedArchive + `}`
	if _, err := Parse([]byte(wrapped), "export.json"); err != nil {
		t.Fatal(err)
	}
	record := strings.TrimSuffix(strings.TrimPrefix(branchedArchive, "["), "]")
	duplicate := `[` + record + `,` + record + `]`
	bundle, err := Parse([]byte(duplicate), "duplicate.json")
	if err != nil || len(bundle.Conversations) != 1 || len(bundle.Warnings) != 1 {
		t.Fatalf("duplicate handling failed: %v", err)
	}
	conflict := `[` + record + `,` + strings.Replace(record, "Über Café: FWQ", "Changed title", 1) + `]`
	if _, err = Parse([]byte(conflict), "duplicate.json"); err == nil {
		t.Fatal("conflicting duplicate accepted")
	}
}

func TestLegacyHTMLUsesStrictJSON(t *testing.T) {
	input := strings.Replace(branchedArchive, "Wie messe ich freien Willen?", `Brackets [ ] and quote \" and slash \\ and <\/script>`, 1)
	html := `<!doctype html><html><script>window.neverExecute=true; const jsonData = ` + input + `;alert('never execute');</script></html>`
	bundle, err := Parse([]byte(html), "chat.html")
	if err != nil {
		t.Fatal(err)
	}
	if len(bundle.Conversations[0].Messages) != 4 {
		t.Fatal("HTML extraction truncated array")
	}
	if !strings.Contains(bundle.Conversations[0].Messages[1].Text, `quote "`) {
		t.Fatal("escaping changed text")
	}
	for _, invalid := range []string{`<script>const jsonData = [process.exit()];</script>`, `<script>const jsonData = JSON.parse('[]');</script>`, `<p>no archive</p>`, `<script>const jsonData = [ { broken }</script>`} {
		if _, err := Parse([]byte(invalid), "chat.html"); err == nil {
			t.Fatal("accepted executable or malformed HTML")
		}
	}
}

func zipBytes(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for name, body := range files {
		file, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = file.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func TestZIPReadsWithoutExtracting(t *testing.T) {
	compressed := zipBytes(t, map[string]string{"nested/conversations.json": branchedArchive, "image.bin": "attachment content"})
	bundle, err := Parse(compressed, "export.zip")
	if err != nil {
		t.Fatal(err)
	}
	if bundle.Name != "export.zip" || !bytes.Equal(bundle.Raw, compressed) {
		t.Fatal("ZIP provenance lost")
	}
	if len(bundle.Conversations) != 1 {
		t.Fatal("ZIP data missing")
	}
	invalid := map[string][]byte{
		"missing":             zipBytes(t, map[string]string{"readme.txt": "hello"}),
		"traversal":           zipBytes(t, map[string]string{"../conversations.json": branchedArchive}),
		"absolute":            zipBytes(t, map[string]string{"/conversations.json": branchedArchive}),
		"backslash traversal": zipBytes(t, map[string]string{`..\conversations.json`: branchedArchive}),
		"duplicates":          zipBytes(t, map[string]string{"a/conversations.json": branchedArchive, "b/conversations.json": branchedArchive}),
		"corrupt":             []byte("PK\x03\x04broken"),
	}
	for name, data := range invalid {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse(data, "bad.zip"); err == nil {
				t.Fatal("accepted invalid ZIP")
			}
		})
	}
}

func TestCanonicalRoundTripAndJSONL(t *testing.T) {
	original, err := Parse([]byte(branchedArchive), "conversations.json")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(original.Conversations)
	if err != nil {
		t.Fatal(err)
	}
	recovered, err := Parse(encoded, "export.json")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(original.Conversations, recovered.Conversations) {
		t.Fatalf("canonical roundtrip changed data\n%#v\n%#v", original.Conversations, recovered.Conversations)
	}
	encoded, _ = json.Marshal(original.Conversations[0])
	jsonl := append(append(encoded, '\n'), '\n')
	recovered, err = Parse(jsonl, "export.jsonl")
	if err != nil || !reflect.DeepEqual(original.Conversations, recovered.Conversations) {
		t.Fatalf("JSONL failed: %v", err)
	}
	if _, err = Parse([]byte("{}\nnot JSON"), "bad.jsonl"); err == nil {
		t.Fatal("invalid JSONL accepted")
	}
	if _, err = Parse([]byte(`{"schema_version":"999","conversations":[]}`), "future.json"); err == nil {
		t.Fatal("unknown schema accepted")
	}
}

func TestGenericCanonicalConversation(t *testing.T) {
	data := `{"id":"external","source":"notes","title":"My notes","messages":[{"id":"a","role":"user","text":"First","created_at":"2025-01-01T10:30:00+01:00"},{"id":"b","role":"assistant","text":"Second"}]}`
	bundle, err := Parse([]byte(data), "notes.json")
	if err != nil {
		t.Fatal(err)
	}
	c := bundle.Conversations[0]
	if c.ID != model.StableID("conv", "notes", "external") || c.Messages[1].ParentID != c.Messages[0].ID {
		t.Fatal("generic identities or implicit linear parents incorrect")
	}
	if c.Messages[0].CreatedAt != "2025-01-01T09:30:00Z" {
		t.Fatal("timezone not normalized")
	}
}

func TestMarkdownPreservesTextAndStablePathIdentity(t *testing.T) {
	original := "  Leading indentation\n\n# Über Café\n\n```go\nfunc main() {}\n```\n"
	first, err := Parse([]byte(original), "notes/architecture.md")
	if err != nil {
		t.Fatal(err)
	}
	second, err := Parse([]byte(original+"More notes.\n"), "notes/architecture.md")
	if err != nil {
		t.Fatal(err)
	}
	a, b := first.Conversations[0], second.Conversations[0]
	if a.Messages[0].Text != original || a.Title != "Über Café" {
		t.Fatal("markdown content was changed")
	}
	if a.ID != b.ID || a.Messages[0].ID != b.Messages[0].ID || a.Messages[0].ContentHash == b.Messages[0].ContentHash {
		t.Fatal("markdown update identity wrong")
	}
	if _, err = Parse([]byte{0xff, 0xfe}, "bad.txt"); err == nil {
		t.Fatal("invalid UTF8 accepted")
	}
}

func TestClaudeImport(t *testing.T) {
	data := `[{"uuid":"claude-conv","name":"Requirements","created_at":"2025-01-02T00:00:00.123Z","chat_messages":[{"uuid":"one","sender":"human","text":"Need CLI"},{"uuid":"two","sender":"assistant","content":[{"type":"text","text":"Use stable JSON"}]}]}]`
	bundle, err := Parse([]byte(data), "conversations.json")
	if err != nil {
		t.Fatal(err)
	}
	c := bundle.Conversations[0]
	if c.Source != "claude" || len(c.Messages) != 2 || c.Messages[0].Role != "user" || c.Messages[1].Text != "Use stable JSON" || c.Messages[1].ParentID != c.Messages[0].ID {
		t.Fatal("bad Claude normalization")
	}
}

func TestReadAllIsDeterministicAndDoesNotFollowSymlinks(t *testing.T) {
	directory := t.TempDir()
	if err := os.Mkdir(filepath.Join(directory, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "b.md"), []byte("B"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "sub", "a.txt"), []byte("A"), 0600); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(filepath.Join(directory, "b.md"), filepath.Join(directory, "link.md"))
	if _, err := ReadAll(directory, false); err == nil {
		t.Fatal("directory requires explicit recursion")
	}
	bundles, err := ReadAll(directory, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(bundles) != 2 || filepath.Base(bundles[0].Name) != "b.md" {
		t.Fatal("recursive import order/symlink handling wrong")
	}
}

func TestExistingLegacyExample(t *testing.T) {
	bundle, err := Read("../../example/chat-original.html")
	if err != nil {
		t.Fatal(err)
	}
	if len(bundle.Conversations) != 7 {
		t.Fatalf("expected 7 example conversations, got %d", len(bundle.Conversations))
	}
}
