# cav command reference

The executable command registry is in `internal/cli/registry.go`; `cav schema commands --json` exposes it without reading source code. This reference documents version `4.0.0-alpha.1`, schema `1.0`.

## Invocation and output

```text
cav [GLOBAL_OPTIONS] COMMAND [POSITIONAL_ARGUMENTS] [COMMAND_OPTIONS]
```

Flags may appear before or after positional arguments. Quote multi-word queries as a single argument. Use `--` before positional text beginning with `--`. Boolean flags accept `--flag`, `--flag=true`, or `--flag=false`; `--flag false` passes `false` as a positional argument. Repeated flags and unknown flags are errors. `-h` means `--help`; `-v` means `--verbose`.

| Global option | Contract |
| --- | --- |
| `--workspace PATH` | Overrides `$CAV_WORKSPACE`, then `~/.cav`. |
| `--json` / `--format json` | Structured JSON on stdout. Prefer this for agents and for warnings/pagination. |
| `--jsonl` / `--format jsonl` | Search/timeline hits and memory lists: one item per line. Other ordinary commands: one result object. Export: one conversation per line. |
| `--format text` | Human output for commands with a text presentation; other ordinary results remain readable JSON. |
| `--output PATH` | Creates a new output file with private permissions; existing files are never overwritten. Not valid for servers. |
| `--read-only` | Rejects commands that mutate the workspace, except `import --dry-run`. Output files and backups remain allowed. |
| `--offline` | Forbids inference HTTP calls, including localhost. Lexical operations remain available. |
| `--timeout DURATION` | Positive Go duration, e.g. `30s`, `2m`, `30m`. Default `2m`. Server processes continue running; inference and HTTP response timeouts still apply. |
| `--ollama-url URL` | Overrides the inference endpoint for this invocation. |
| `--embedding-model NAME` | Overrides the embedding model for this invocation. |
| `--chat-model NAME` | Overrides the generation model for this invocation. |
| `--allow-remote[=true\|false]` | Explicitly controls permission to send inference data to a non-loopback endpoint. |
| `--non-interactive` | Accepted for automation; commands never prompt in this implementation. |
| `--no-color` | Accepted; current output has no ANSI coloring. |
| `--quiet` | Suppresses ordinary human result rendering. JSON and explicit streamed exports/documents remain output. |
| `--verbose` | Accepted compatibility option; no extra logging is currently emitted. |
| `--help` | Lists commands; after a command, shows its usage and command-specific flags. |

`context build --format markdown`, `export --format markdown|html`, and `graph export --format mermaid` have command-specific document output. JSONL search output omits the response envelope, including warnings and `next_offset`; use JSON when you need those fields. `docs` always prints Markdown. Do not add output flags to `mcp serve`: its stdout is the protocol stream.

Errors in JSON/JSONL mode have this shape:

```json
{"schema_version":"1.0","error":{"code":3,"message":"not found"}}
```

Text-mode errors go to stderr. Machine-mode errors go to stdout, even when a result `--output` file was requested. Output flags are recognized before or after an invalid argument; `--` still ends flag parsing and flag values are never interpreted as flags. Diagnostics never share successful JSON stdout. Treat the process exit code as authoritative.

| Exit code | Meaning |
| --- | --- |
| `0` | Success; zero search matches is a successful result. |
| `1` | Operational error, invalid query/data, provider failure, or integrity failure. |
| `2` | Command/argument usage error. |
| `3` | Requested archive item not found. |
| `4` | Write rejected in read-only mode. |
| `124` | Timeout. |
| `130` | Cancellation. |

## Workspace and import

| Command | Options / behavior |
| --- | --- |
| `init [PATH]` | Creates a workspace in a new or empty directory. A positional path overrides the selected workspace for this command only. |
| `import PATH [PATH...]` | `--recursive`, `--dry-run`, `--project NAME`. Supported formats and limits: `cav docs getting-started`. |
| `stats` | Counts conversations, messages, chunks, imports, revisions, embeddings, and memories. |
| `doctor` | Checks SQLite integrity, foreign keys, and stored originals' hashes. Fails if checks fail. |
| `index build` | Rebuilds FTS5 from canonical chunks. Does not generate vectors. |
| `embed build` | Generates real Ollama vectors for missing/current chunks. `--force` rebuilds all current chunks atomically; use after model tag changes. |

`import --dry-run` requires an existing workspace. It parses and compares inputs but does not write canonical records or originals. A successful dry run is a report, not a reservation: concurrent imports can change the later result. Imports are transactions per source file, not one transaction over all command arguments.

## Retrieval

| Command | Options / behavior |
| --- | --- |
| `search QUERY` | Exactly one query argument; use `""` to browse. Search options below. |
| `show ID` | Conversation, message, chunk, memory ID, or supported `cav://` URI. `--revisions` reads text revisions for a message, or metadata snapshots for a conversation. |
| `context build [QUERY]` | Optional positional query or `--query QUERY`, not both. Search options plus `--max-tokens N`, `--neighbors N`. Defaults: 12,000 budget units, one branch-aware neighbor each way. |
| `ask QUESTION` | `--mode lexical|semantic|hybrid`, `--max-tokens N`. Retrieves up to 20 hits and one neighbor; generation requires a chat model when evidence exists. |
| `extract QUERY` | `--type KIND`, `--max-tokens N`. Default kind `idea`; lexical retrieval and chat generation; returns proposals only. |
| `timeline [QUERY]` | `--project`, `--limit`, `--role`, `--source`. Includes all branches and sorts the retrieved page by timestamp. Default limit 1,000. Truncation is reported. |

Search options shared by `search` and `context build`:

| Option | Default / range |
| --- | --- |
| `--mode` | `lexical`; also `semantic`, `hybrid`. |
| `--limit` | `20`; 1–1,000 result passages. |
| `--offset` | `0`; nonnegative. Follow JSON `next_offset` for subsequent pages. |
| `--branch` | `active`; also `all`. An explicit `branch:` query filter takes precedence. |
| `--project` | Exact project name. |
| `--role` | Message author, usually `user`, `assistant`, `system`, or `tool`. |
| `--source` | Source identifier such as `chatgpt`, `claude`, `markdown`, or `text`. |

Context budget range is 256–1,000,000; neighbor range is 0–10. Despite the historical option name `--max-tokens`, the budget counts UTF-8 bytes in the rendered Markdown, not exact tokens. Use `--json` to inspect `tokenizer`, `estimated_tokens`, warnings, source ranges, and labels. It budgets retrieved evidence before neighboring turns and never intentionally mixes adjacent turns from different branches.

```sh
cav search 'title:archive from:user "full text"' --branch all --limit 20 --json
cav search 'project:Research after:2025-01 before:2026-01' --json
cav context build --query 'hybrid search' --mode hybrid --max-tokens 12000 --json
cav timeline 'tag:architecture' --project Research --json
```

## Export and backup

| Command | Options / behavior |
| --- | --- |
| `export` | `--format json|jsonl|markdown|html`; default JSON. Exports all conversations and all stored branches. |
| `export --ids ID,ID` | Selects conversation IDs. Missing IDs fail rather than silently disappearing. |
| `export --ids-from-stdin` | Reads whitespace-separated conversation IDs from stdin, at most 1 MiB. Can be combined with `--ids`. |
| `backup create PATH` | Creates a ZIP containing a consistent SQLite snapshot, manifest, optional config, and verified immutable originals. |
| `restore BACKUP DESTINATION` | Restores only into a destination that does not exist; validates entries and runs integrity checks. |

JSON/JSONL exports preserve canonical conversation/message data. Markdown exposes source references and branches for reading. HTML uses the original portable viewer templates; it does not carry the SQLite index, memory/graph tables, or every canonical metadata field. A complete workspace backup preserves those tables and embeddings. Restore limits are 4 GiB per entry and 8 GiB total declared uncompressed size; duplicate/symlink/unexpected paths are rejected.

```sh
cav export --format html --output portable.html
cav export --ids conv_FIRST,conv_SECOND --format json --output selected.json
cav search 'tag:release' --json | jq -r '.results[].conversation_id' | sort -u | cav export --ids-from-stdin --format markdown --output release.md
cav backup create archive.cav.zip
cav restore archive.cav.zip ./archive-restored.cav
```

`jq` in the pipeline is optional external tooling, not a runtime dependency. Output files and backup archives must be new paths. Backups are not encrypted.

## Projects, tags, memories, and graph

| Command | Options / behavior |
| --- | --- |
| `project create NAME` | `--description TEXT`. Creates a named project. |
| `project list` | Lists project metadata and conversation counts. |
| `project show NAME` | Returns project metadata and assigned conversation summaries. |
| `project assign CONVERSATION_ID PROJECT` | Requires an existing project and conversation. |
| `tag add CONVERSATION_ID TAG` | Adds a conversation tag. |
| `tag remove CONVERSATION_ID TAG` | Removes that tag. |
| `memory add TITLE` | Required `--text TEXT` and `--sources MESSAGE_ID[,MESSAGE_ID]`. Optional `--type KIND`, `--project NAME`. Starts as `proposed`. |
| `memory list` | Optional `--type`, `--project`, `--query`; query is case-insensitive title/text substring matching. |
| `memory show ID` | Returns the memory, status, and stored source references. |
| `memory verify ID` | Explicitly sets status to `verified`. |
| `memory invalidate ID` | Sets status to `invalidated`, retaining the record and provenance. |
| `graph add FROM RELATION TO` | Requires `--source-message MESSAGE_ID`. Names are arbitrary concept labels; the evidence must be an existing message. |
| `graph neighbors NODE` | Returns incoming and outgoing curated relationships. |
| `graph path FROM TO` | Returns a shortest undirected path; empty if no path exists. |
| `graph export` | JSON by default; `--format mermaid` emits a diagram definition. |

Memory kinds: `decision`, `requirement`, `idea`, `procedure`, `concept`, `question`, `note`. Default for manual addition is `note`; extraction defaults to `idea` and supports the other six kinds, excluding `note`. Existing sources are resolved by the application; caller-supplied hashes are not trusted. A verified status means an operator explicitly verified the record, not that a model proved it true. Curated memory and graph records do not automatically change search ranking or generation context.

```sh
cav project create Archive --description 'Conversation archive tooling'
cav project assign conv_REPLACE Archive
cav tag add conv_REPLACE architecture
cav memory add 'Use local storage' --type decision --text 'The selected archive is stored locally.' --sources msg_REPLACE --project Archive
cav memory verify mem_REPLACE
cav graph add Archive uses SQLite --source-message msg_REPLACE
cav graph path Archive SQLite --json
```

## Configuration, discovery, and servers

| Command | Contract |
| --- | --- |
| `config show` | Effective inference settings, including command-line overrides. |
| `config set KEY VALUE` | Keys: `ollama_url`, `embedding_model`, `chat_model`, `allow_remote`, `offline`. Boolean values are `true`/`false`. |
| `provider list` | Describes local/no-model and Ollama operations. Does not contact a provider. |
| `capabilities` | Registry, formats, configured models/index counts, and explicit unsupported features. Available even before init. |
| `schema commands` | Machine-readable command registry and flags. |
| `schema output NAME` | JSON Schema for `search`, `context`, `error`, or `config`. |
| `schema config` | Alias for the configuration schema. |
| `docs [TOPIC]` | `getting-started` (default), `reference`, `architecture`, `agents`, `retrieval`, or `privacy`. |
| `serve` | `--listen 127.0.0.1:7331` by default; requires a literal loopback address. Read-only UI/REST. |
| `mcp serve` | `--transport stdio` only. Read-only newline JSON-RPC; stdout reserved for protocol messages. |
| `version` | Application and schema versions. |

The config JSON field for `ollama_url` is named `base_url`. No embedding/chat model is selected by default. `--offline` can enable offline behavior for a command; use `config set offline false` to disable persisted offline mode. A provider's reported configuration is not a health check. See `docs/api.md`, `docs/mcp.md`, and `cav docs privacy` for endpoint and trust details.
