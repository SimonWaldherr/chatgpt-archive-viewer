// Package cli implements the human and machine command contract.
package cli

type Command struct {
	Name    string   `json:"name"`
	Summary string   `json:"summary"`
	Usage   string   `json:"usage"`
	Writes  bool     `json:"writes"`
	Flags   []string `json:"flags"`
}

var Commands = []Command{
	{"init", "Create a private local workspace", "init [PATH]", true, nil},
	{"import", "Import ChatGPT, Claude, canonical JSON/JSONL or Markdown; preserve originals and branches", "import PATH [PATH...]", true, []string{"recursive", "dry-run", "project"}},
	{"search", "Find cited message passages using BM25, vectors or hybrid RRF", "search QUERY", false, []string{"mode", "limit", "offset", "branch", "project", "role", "source"}},
	{"show", "Read a conversation, message, chunk or memory by stable ID/URI", "show ID", false, []string{"revisions"}},
	{"stats", "Inspect workspace counts", "stats", false, nil},
	{"doctor", "Check database, foreign keys and original file hashes", "doctor", false, nil},
	{"index build", "Rebuild the disposable FTS5 index", "index build", true, nil},
	{"embed build", "Generate real Ollama embeddings in resumable batches", "embed build", true, []string{"force"}},
	{"context build", "Build a cited context pack within a conservative budget", "context build [QUERY]", false, []string{"query", "max-tokens", "neighbors", "mode", "limit", "offset", "branch", "project", "role", "source"}},
	{"ask", "Answer from retrieved passages with source labels using Ollama", "ask QUESTION", false, []string{"mode", "max-tokens"}},
	{"extract", "Return unverified, source-checked memory proposals; never auto-approve", "extract QUERY", false, []string{"type", "max-tokens"}},
	{"export", "Export complete canonical data or portable offline HTML", "export", false, []string{"ids", "ids-from-stdin"}},
	{"backup create", "Create a consistent SQLite snapshot and immutable-original backup", "backup create PATH", false, nil},
	{"restore", "Validate and restore a backup into a new directory", "restore BACKUP DESTINATION", true, nil},
	{"project create", "Create a named project", "project create NAME", true, []string{"description"}},
	{"project list", "List projects and conversation counts", "project list", false, nil},
	{"project show", "Show project metadata and conversations", "project show NAME", false, nil},
	{"project assign", "Assign a conversation to an existing project", "project assign CONVERSATION_ID PROJECT", true, nil},
	{"tag add", "Attach a tag to a conversation", "tag add CONVERSATION_ID TAG", true, nil},
	{"tag remove", "Remove a conversation tag", "tag remove CONVERSATION_ID TAG", true, nil},
	{"memory add", "Add a proposed memory with required source messages", "memory add TITLE", true, []string{"text", "type", "sources", "project"}},
	{"memory list", "List curated memories", "memory list", false, []string{"type", "project", "query"}},
	{"memory show", "Read a memory and its provenance", "memory show ID", false, nil},
	{"memory verify", "Explicitly mark a proposed memory as verified", "memory verify ID", true, nil},
	{"memory invalidate", "Mark a memory as invalidated while preserving its provenance", "memory invalidate ID", true, nil},
	{"graph add", "Add an evidenced relationship between named concepts", "graph add FROM RELATION TO", true, []string{"source-message"}},
	{"graph neighbors", "Read direct incoming and outgoing relationships", "graph neighbors NODE", false, nil},
	{"graph path", "Find a shortest undirected path in the curated graph", "graph path FROM TO", false, nil},
	{"graph export", "Export all evidenced relationships as JSON or Mermaid", "graph export", false, nil},
	{"timeline", "Order matching passages chronologically; all branches by default", "timeline [QUERY]", false, []string{"project", "limit", "role", "source"}},
	{"config show", "Read workspace inference settings", "config show", false, nil},
	{"config set", "Set one documented workspace inference setting", "config set KEY VALUE", true, nil},
	{"provider list", "Describe configured providers without network discovery", "provider list", false, nil},
	{"capabilities", "Describe installed commands, formats and configured model/index state", "capabilities", false, nil},
	{"schema commands", "Print the command registry as versioned JSON", "schema commands", false, nil},
	{"schema output", "Print the JSON Schema for a documented output", "schema output NAME", false, nil},
	{"schema config", "Print the workspace configuration JSON Schema", "schema config", false, nil},
	{"docs", "Print bundled usage documentation", "docs [TOPIC]", false, nil},
	{"serve", "Serve the local read-only web app and REST API", "serve", false, []string{"listen"}},
	{"mcp serve", "Run read-only MCP over stdio", "mcp serve", false, []string{"transport"}},
	{"version", "Print application and schema versions", "version", false, nil},
}
var globalFlags = []string{"workspace", "format", "json", "jsonl", "output", "read-only", "offline", "non-interactive", "no-color", "quiet", "verbose", "timeout", "ollama-url", "embedding-model", "chat-model", "allow-remote", "help"}
var boolFlags = map[string]bool{"json": true, "jsonl": true, "read-only": true, "offline": true, "non-interactive": true, "no-color": true, "quiet": true, "verbose": true, "allow-remote": true, "help": true, "recursive": true, "dry-run": true, "revisions": true, "force": true, "ids-from-stdin": true}
