package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SimonWaldherr/chatgpt-archive-viewer/internal/cli"
	"github.com/SimonWaldherr/chatgpt-archive-viewer/internal/model"
)

type commandResult struct {
	code   int
	stdout []byte
	stderr string
}

func invoke(ctx context.Context, workspace, input string, args ...string) commandResult {
	var out, errOut bytes.Buffer
	argv := append([]string{"--workspace", workspace, "--offline"}, args...)
	code := cli.Run(ctx, argv, strings.NewReader(input), &out, &errOut)
	return commandResult{code: code, stdout: out.Bytes(), stderr: errOut.String()}
}

func successJSON(t *testing.T, workspace string, value any, args ...string) []byte {
	t.Helper()
	result := invoke(context.Background(), workspace, "", append([]string{"--json"}, args...)...)
	if result.code != 0 || result.stderr != "" {
		t.Fatalf("cav %v: exit=%d stdout=%s stderr=%s", args, result.code, result.stdout, result.stderr)
	}
	decoder := json.NewDecoder(bytes.NewReader(result.stdout))
	if err := decoder.Decode(value); err != nil {
		t.Fatalf("cav %v did not return JSON: %s (%v)", args, result.stdout, err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		t.Fatalf("cav %v polluted machine stdout with extra output: %s", args, result.stdout)
	}
	return result.stdout
}

func importedWorkspace(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	workspace := filepath.Join(root, "archive")
	var initialized struct {
		Initialized bool `json:"initialized"`
	}
	successJSON(t, workspace, &initialized, "init")
	if !initialized.Initialized {
		t.Fatal("init did not initialize a workspace")
	}
	input := filepath.Join(root, "example.md")
	if err := os.WriteFile(input, []byte("# Freedom notes\n\nFWQ is a proposed autonomy measure. Its meaning remains uncertain.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var imported struct {
		Imports []model.ImportReport `json:"imports"`
	}
	successJSON(t, workspace, &imported, "import", input, "--project", "Philosophy")
	if len(imported.Imports) != 1 || imported.Imports[0].Added != 1 {
		t.Fatalf("unexpected import: %+v", imported)
	}
	return workspace, input
}

func TestOfflineCLIImportSearchContextAndReadOnly(t *testing.T) {
	workspace, input := importedWorkspace(t)
	var imported struct {
		Imports []model.ImportReport `json:"imports"`
	}
	successJSON(t, workspace, &imported, "import", input)
	if imported.Imports[0].Added != 0 || imported.Imports[0].Updated != 0 || imported.Imports[0].Unchanged != 1 {
		t.Fatalf("identical import was not idempotent: %+v", imported)
	}
	var found model.SearchResponse
	successJSON(t, workspace, &found, "search", "FWQ from:user", "--project", "Philosophy", "--read-only")
	if found.SchemaVersion != model.SchemaVersion || found.Mode != "lexical" || found.Total != 1 || len(found.Results) != 1 {
		t.Fatalf("unexpected search result: %+v", found)
	}
	hit := found.Results[0]
	if !strings.HasPrefix(hit.Source.URI, "cav://messages/") || len(hit.Source.ContentHash) != 64 {
		t.Fatalf("missing reproducible provenance: %+v", hit.Source)
	}
	var message model.Message
	successJSON(t, workspace, &message, "show", hit.Source.URI)
	if message.ID != hit.MessageID || message.ContentHash != hit.Source.ContentHash || !strings.Contains(message.Text, "FWQ") {
		t.Fatalf("show did not resolve search provenance: %+v", message)
	}
	var pack model.ContextPack
	successJSON(t, workspace, &pack, "context", "build", "--query", "FWQ", "--max-tokens", "900", "--neighbors", "0")
	if len(pack.Items) != 1 || pack.EstimatedTokens != len(pack.Markdown) || pack.EstimatedTokens > 900 || !strings.Contains(pack.Markdown, "[S1]") {
		t.Fatalf("invalid context package: %+v", pack)
	}
	var before, after model.Stats
	successJSON(t, workspace, &before, "stats")
	draft := filepath.Join(t.TempDir(), "dry-run.md")
	if err := os.WriteFile(draft, []byte("# Draft\nA different archive passage.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	successJSON(t, workspace, &imported, "import", draft, "--read-only", "--dry-run")
	if !imported.Imports[0].DryRun || imported.Imports[0].Added != 1 {
		t.Fatalf("dry-run was not reported: %+v", imported)
	}
	successJSON(t, workspace, &after, "stats")
	if before != after {
		t.Fatalf("dry-run mutated archive counts: before=%+v after=%+v", before, after)
	}
	var empty model.SearchResponse
	raw := successJSON(t, workspace, &empty, "search", "absentuniqueterm")
	if empty.Total != 0 || len(empty.Results) != 0 || !bytes.Contains(raw, []byte(`"results": []`)) {
		t.Fatalf("empty result contract changed: %s", raw)
	}
	line := invoke(context.Background(), workspace, "", "search", "FWQ", "--jsonl")
	var jsonlHit model.SearchResult
	if line.code != 0 || line.stderr != "" || json.Unmarshal(line.stdout, &jsonlHit) != nil || jsonlHit.ID != hit.ID {
		t.Fatalf("JSONL search is not pipeline-safe: %+v", line)
	}
}

func TestCLIBackupRestorePreservesSearchAndOriginals(t *testing.T) {
	workspace, _ := importedWorkspace(t)
	var original model.SearchResponse
	successJSON(t, workspace, &original, "search", "FWQ")
	backup := filepath.Join(t.TempDir(), "archive.zip")
	var output map[string]any
	successJSON(t, workspace, &output, "backup", "create", backup, "--read-only")
	restored := filepath.Join(t.TempDir(), "restored")
	successJSON(t, workspace, &output, "restore", backup, restored)
	var restoredSearch model.SearchResponse
	successJSON(t, restored, &restoredSearch, "search", "FWQ")
	if restoredSearch.Total != original.Total || len(restoredSearch.Results) != 1 || restoredSearch.Results[0].Source != original.Results[0].Source {
		t.Fatalf("backup restore changed provenance: original=%+v restored=%+v", original, restoredSearch)
	}
	var health struct {
		OK bool `json:"ok"`
	}
	successJSON(t, restored, &health, "doctor")
	if !health.OK {
		t.Fatal("restored database or original hashes failed integrity checks")
	}
	result := invoke(context.Background(), workspace, "", "--json", "restore", backup, restored)
	if result.code == 0 {
		t.Fatal("restore overwrote an existing workspace")
	}
}

func TestCLIMachineErrorCodesAndOutputProtection(t *testing.T) {
	workspace, input := importedWorkspace(t)
	tests := []struct {
		name string
		args []string
		code int
	}{
		{"unknown flag", []string{"search", "FWQ", "--does-not-exist"}, 2},
		{"missing query", []string{"search"}, 2},
		{"unexpected positional", []string{"stats", "unexpected"}, 2},
		{"wrong flag", []string{"stats", "--limit", "1"}, 2},
		{"invalid integer", []string{"search", "FWQ", "--limit", "many"}, 2},
		{"not found", []string{"show", "msg_does_not_exist"}, 3},
		{"read only", []string{"import", input, "--read-only"}, 4},
		{"offline inference", []string{"embed", "build", "--embedding-model", "example"}, 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result := invoke(context.Background(), workspace, "", append([]string{"--json"}, test.args...)...)
			var envelope struct {
				SchemaVersion string `json:"schema_version"`
				Error         struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if result.code != test.code || result.stderr != "" || json.Unmarshal(result.stdout, &envelope) != nil || envelope.Error.Code != test.code || envelope.Error.Message == "" || envelope.SchemaVersion != model.SchemaVersion {
				t.Fatalf("unstable machine error contract: exit=%d stdout=%s stderr=%s", result.code, result.stdout, result.stderr)
			}
		})
	}
	for _, test := range []struct {
		name string
		tail []string
		json bool
	}{
		{"late json", []string{"--json"}, true},
		{"late jsonl", []string{"--jsonl"}, true},
		{"late format value", []string{"--format", "json"}, true},
		{"late inline format", []string{"--format=jsonl"}, true},
		{"missing value before json", []string{"--limit", "--json"}, true},
		{"bad boolean before json", []string{"--quiet=invalid", "--json"}, true},
		{"terminator", []string{"--", "--json"}, false},
		{"inline json is a value", []string{"--query=--json"}, false},
		{"inline jsonl is a value", []string{"--query=--jsonl"}, false},
		{"spaced text is a value", []string{"--query", "text --json"}, false},
		{"unknown inline value", []string{"--another-unknown=--json"}, false},
		{"explicit false", []string{"--json=false"}, false},
		{"terminator keeps prior format", []string{"--json", "--", "--json=false"}, true},
	} {
		t.Run("error format "+test.name, func(t *testing.T) {
			args := append([]string{"search", "FWQ", "--does-not-exist"}, test.tail...)
			result := invoke(context.Background(), workspace, "", args...)
			if result.code != 2 {
				t.Fatalf("parser error disappeared: %+v", result)
			}
			if test.json {
				var envelope struct {
					Error struct {
						Code    int    `json:"code"`
						Message string `json:"message"`
					} `json:"error"`
				}
				if result.stderr != "" || json.Unmarshal(result.stdout, &envelope) != nil || envelope.Error.Code != 2 || envelope.Error.Message != "unknown flag --does-not-exist" {
					t.Fatalf("late format lost the first error: stdout=%s stderr=%s", result.stdout, result.stderr)
				}
			} else if len(result.stdout) != 0 || !strings.Contains(result.stderr, "unknown flag --does-not-exist") {
				t.Fatalf("argument value incorrectly selected machine output: stdout=%s stderr=%s", result.stdout, result.stderr)
			}
		})
	}
	for _, timed := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		want := 130
		if timed {
			cancel()
			ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			want = 124
		}
		cancel()
		result := invoke(ctx, workspace, "", "--json", "stats")
		if result.code != want {
			t.Fatalf("cancellation mapping: want %d got %d (%s)", want, result.code, result.stdout)
		}
	}
	destination := filepath.Join(t.TempDir(), "existing.json")
	if err := os.WriteFile(destination, []byte("keep this file"), 0600); err != nil {
		t.Fatal(err)
	}
	result := invoke(context.Background(), workspace, "", "--json", "stats", "--output", destination)
	contents, err := os.ReadFile(destination)
	if result.code == 0 || err != nil || string(contents) != "keep this file" {
		t.Fatal("--output replaced an existing file")
	}
	uncreated := filepath.Join(t.TempDir(), "invalid-format")
	result = invoke(context.Background(), uncreated, "", "init", "--format", "invalid")
	if result.code != 2 {
		t.Fatalf("invalid output format was not a usage error: %+v", result)
	}
	if _, err := os.Stat(uncreated); !os.IsNotExist(err) {
		t.Fatal("invalid output format allowed initialization before validation")
	}
}

func TestCLIDiscoveryAndEmbeddedSchemaContracts(t *testing.T) {
	workspace, _ := importedWorkspace(t)
	var registry struct {
		SchemaVersion string        `json:"schema_version"`
		Commands      []cli.Command `json:"commands"`
	}
	successJSON(t, workspace, &registry, "schema", "commands")
	if registry.SchemaVersion != model.SchemaVersion || len(registry.Commands) < 20 {
		t.Fatalf("command discovery incomplete: %+v", registry)
	}
	for _, name := range []string{"search", "context", "error", "config"} {
		var schema map[string]any
		successJSON(t, workspace, &schema, "schema", "output", name)
		if schema["$schema"] != "https://json-schema.org/draft/2020-12/schema" || schema["type"] != "object" || schema["required"] == nil {
			t.Fatalf("%s is not a discoverable versioned JSON Schema: %+v", name, schema)
		}
	}
	var capabilities struct {
		Initialized bool     `json:"workspace_initialized"`
		SearchModes []string `json:"search_modes"`
		ReadOnlyMCP bool     `json:"mcp_read_only"`
	}
	missing := filepath.Join(t.TempDir(), "not-created")
	successJSON(t, missing, &capabilities, "capabilities")
	if capabilities.Initialized || !capabilities.ReadOnlyMCP || len(capabilities.SearchModes) != 3 {
		t.Fatalf("capabilities invented an initialized workspace: %+v", capabilities)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("capabilities created a missing workspace")
	}
	doc := invoke(context.Background(), workspace, "", "docs", "agents")
	if doc.code != 0 || len(doc.stdout) < 100 || doc.stderr != "" {
		t.Fatalf("bundled agent documentation unavailable: exit=%d stderr=%s", doc.code, doc.stderr)
	}
}

func TestCLIMCPStdioSearchUsesRealArchive(t *testing.T) {
	workspace, _ := importedWorkspace(t)
	requests := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"cli-test","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"archive_search","arguments":{"query":"FWQ","mode":"lexical"}}}`,
	}, "\n") + "\n"
	result := invoke(context.Background(), workspace, requests, "mcp", "serve", "--transport", "stdio", "--read-only")
	if result.code != 0 || result.stderr != "" {
		t.Fatalf("MCP CLI failed: exit=%d stderr=%s", result.code, result.stderr)
	}
	decoder := json.NewDecoder(bytes.NewReader(result.stdout))
	var initialized struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id"`
	}
	if err := decoder.Decode(&initialized); err != nil || initialized.ID != 1 || initialized.JSONRPC != "2.0" {
		t.Fatalf("initialize response: %s (%v)", result.stdout, err)
	}
	var searched struct {
		ID     int `json:"id"`
		Result struct {
			IsError bool                 `json:"isError"`
			Data    model.SearchResponse `json:"structuredContent"`
		} `json:"result"`
	}
	if err := decoder.Decode(&searched); err != nil || searched.ID != 2 || searched.Result.IsError || searched.Result.Data.Total != 1 || len(searched.Result.Data.Results) != 1 {
		t.Fatalf("MCP retrieval did not reach real archive: %s (%v)", result.stdout, err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		t.Fatal("notification or diagnostic text polluted MCP stdout")
	}
}
