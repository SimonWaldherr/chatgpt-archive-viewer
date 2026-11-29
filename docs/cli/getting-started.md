# Getting started with cav

`cav` is the local command-line companion to ChatGPT Archive Viewer. It imports conversation exports into a private workspace, preserves their original bytes and conversation branches, and searches message passages using SQLite FTS5. Optional Ollama models add vector search, hybrid retrieval, and answers with source references. The original single-file browser viewer remains available.

This is the initial `4.0.0-alpha.1` implementation. Basic import, lexical search, context assembly, export, and curated knowledge management work without an inference server. Semantic retrieval needs real embeddings; no synthetic vectors or model answers are substituted when a provider is unavailable.

## Build

From the repository root, use Go 1.23 or newer:

```sh
CGO_ENABLED=0 go build ./cmd/cav
./cav version
./cav --help
```

This produces `cav` in the current directory (`cav.exe` on Windows). SQLite is included through a pure Go driver; no separately installed SQLite server or C compiler is required. Go may download build dependencies. Node.js is only needed to develop the original HTML viewer. Put the binary on your `PATH` to use the shorter `cav` commands shown below.

## Import and search locally

```sh
cav init ./my-archive.cav
export CAV_WORKSPACE="$PWD/my-archive.cav"

cav import ./conversations.json --dry-run --json
cav import ./conversations.json --json
cav stats --json
cav search 'SQLite OR PostgreSQL' --mode lexical --json
cav search '"full text" from:user branch:all' --json
```

`CAV_WORKSPACE` selects a workspace for subsequent commands. Alternatively, supply `--workspace /absolute/path/my-archive.cav` on each invocation. Without either, the default is `~/.cav`. `init PATH` requires a new or empty directory and creates a workspace, but does not change later commands' workspace selection.

Use the `message_id`, `conversation_id`, and `source.uri` returned by search to inspect evidence:

```sh
cav show msg_REPLACE_WITH_RESULT_ID --json
cav show conv_REPLACE_WITH_RESULT_ID --json
cav context build 'SQLite OR PostgreSQL' --max-tokens 12000 --neighbors 1
cav context build 'SQLite OR PostgreSQL' --json --output context.json
```

`--max-tokens` uses a conservative UTF-8 byte budget for the rendered context pack, including citations and metadata. It is not an exact model token count. A pack reports its budget method and any omitted or shortened evidence.

Reimport the same export to check idempotency. Identical source bytes are recognized; changed conversations update the canonical state and preserve revisions. An older timestamped export keeps the current conversation state and recovers previously unseen historical nodes as inactive, with a warning. Each imported file is committed independently. A later failure in a multi-file command does not roll back files already imported.

## Supported sources

| Input | Behavior |
| --- | --- |
| ChatGPT `conversations.json` | Reads mapping nodes, authors, current branch, timestamps, content blocks, and original IDs. |
| Legacy ChatGPT `chat.html` | Extracts strict JSON from the embedded `jsonData` assignment. Imported scripts are never executed. |
| ChatGPT export ZIP | Selects `conversations.json`, falling back to `chat.html`; retains the ZIP as the original. Does not extract attachments onto the filesystem. |
| Claude conversation JSON | Reads supported `chat_messages` conversation exports and preserves content blocks. |
| Canonical JSON / JSONL | Reimports `cav export` output; JSONL contains one conversation per line. |
| Markdown / UTF-8 text | Imports one document as one conversation. |
| Directory | `import DIRECTORY --recursive` walks supported extensions in sorted order; skips symlink entries and hidden subdirectories. |

```sh
cav import ./chatgpt-export.zip
cav import ./notes --recursive --project Research
```

The importer accepts at most 256 MiB per input file, and 256 MiB total source bytes per recursive directory call. ZIP files may contain at most 10,000 entries; the selected payload is also limited to 256 MiB after decompression. A parsed archive is limited to 200,000 conversations and 2,000,000 messages. Files must contain valid UTF-8 text after any ZIP extraction. Unsupported shapes, ambiguous ZIP payloads, and unsafe ZIP paths produce errors rather than silent omissions. Import reports retain warnings about incomplete source metadata.

## Optional semantic and hybrid search

Run an Ollama server with an embedding model already installed. `cav` does not download models. Replace the model names below with models actually available on your server:

```sh
cav config set ollama_url http://127.0.0.1:11434
cav config set embedding_model YOUR_EMBEDDING_MODEL
cav embed build --timeout 30m --json

cav search 'How did we plan to make old chats discoverable?' --mode semantic --json
cav search 'How did we plan to make old chats discoverable?' --mode hybrid --json
```

Incremental embedding builds resume completed batches and skip current chunks. If the weights behind an existing model tag change, run `cav embed build --force --timeout 30m` before using that tag again. The index key includes the configured endpoint and model name; it does not identify a model's immutable weight digest. Forced rebuilds replace vectors atomically after generation succeeds.

Configure a chat model separately for generated answers and extraction:

```sh
cav config set chat_model YOUR_CHAT_MODEL
cav ask 'What decisions did we make about the archive?' --mode hybrid --json
cav extract 'archive requirements' --type requirement --json
```

`ask` returns both the generated answer and the exact retrieved context. Citation validation checks whether cited labels exist; it does not prove that each generated claim follows from the sources. `extract` returns proposed memories for review and never writes or verifies them automatically.

## Browser, automation, and portable export

```sh
cav serve
# Open http://127.0.0.1:7331

cav export --format html --output archive.html
cav export --format json --output archive.json
cav backup create archive-backup.cav.zip
cav restore archive-backup.cav.zip ./restored-archive.cav

cav --read-only --offline mcp serve --transport stdio
```

The local web app supports search, filters, branches, source inspection, and context packs. Its REST API and MCP server are read-only. Projects, memories, graph editing, imports, configuration, and backups use the CLI. Every browser operation has a CLI equivalent. HTML exports are portable offline readers; use JSON or a backup when preserving full canonical metadata matters.

Output destinations must not already exist. Backups contain plaintext archive data and configuration. Store them with the same care as the original export.

## Discover the contract

```sh
cav capabilities --json
cav schema commands --json
cav schema output search --json
cav schema output context --json
cav schema config --json
cav docs reference
cav docs agents
cav docs privacy
```

The documentation and schemas are embedded in the binary. `capabilities` describes supported operations and configured state without probing model availability. See `cav docs retrieval` for query semantics and `cav docs architecture` for data layout and implementation limits.
