# Architecture and data model

`cav` is a single Go executable with embedded documentation, JSON schemas, browser assets, and the existing portable viewer templates. The core uses a local SQLite database with FTS5. Ollama inference is optional. CLI, HTTP, and MCP call the same archive/retrieval services; the browser never maintains a second archive database.

## Modules

| Location | Responsibility |
| --- | --- |
| `cmd/cav` | Process entry point and cancellation. |
| `internal/cli` | Registry, argument contract, output, orchestration, and workspace/config selection. |
| `internal/model` | Canonical types, source references, stable IDs, and version constants. |
| `internal/importer` | Bounded parsing of supported exports and documents; never evaluates source scripts. |
| `internal/archive` | SQLite schema, import transactions, revisions, chunking, lexical retrieval, projects, memory, graph, export, and backup. |
| `internal/ai` | Ollama client, embedding lifecycle, cosine scoring, reciprocal rank fusion, context assembly, answers, and extraction. |
| `internal/server` | Embedded browser UI, read-only local REST, and read-only stdio MCP. |
| `templates`, `index.html`, `build.js` | Existing browser-only conversion and portable viewer. |

The Go implementation uses a pure Go SQLite driver. The service interfaces are ordinary Go interfaces and all HTTP/MCP transport code uses the standard library. The browser app has no third-party scripts, fonts, CDN dependencies, or build step.

## Workspace

The default path is `~/.cav`, overridden by `$CAV_WORKSPACE` or `--workspace`. A workspace contains `archive.sqlite`, `manifest.json`, optional `config.json`, and `originals/` files named by SHA-256 of their exact input bytes. SQLite may also create WAL and shared-memory coordination files. New workspace directories and sensitive files use private permissions where the platform honors them.

Keep workspaces outside source repositories, or use a directory ending in `.cav` when working inside this checkout; that convention and `.cav.zip` backups are excluded by the repository’s `.gitignore`.

The original input and its hash establish provenance. Canonical records are a normalized view of those sources; source-specific metadata and multimodal block references are retained where supported. Attachments referenced inside exports are not automatically downloaded, decoded, OCRed, or transcribed. Plaintext files are not encrypted by the application.

## Core records

| Record | Key information |
| --- | --- |
| Conversation | Stable ID, source/original ID, title, timestamps, active node, archive state, project, tags, metadata. |
| Message | Stable ID, conversation, original ID, parent, role, text, content blocks, timestamp, model, active flag, ordinal, content hash. |
| Chunk | Stable ID, source message, exact text, code-point start/end, hash. Retrieval granularity; rebuildable from canonical messages. |
| Import | Source bytes' hash, stored original, import report/state. |
| Revision | Retained message text versions and conversation metadata snapshots. |
| Embedding | Chunk ID/hash, endpoint/model namespace, finite nonzero vector. |
| Memory | Typed statement, proposed/verified/invalidated status, project, source references, timestamps. |
| Graph edge | Named from/to nodes, relation, and required evidence message ID. |

Source references include `cav://messages/{id}`, message and conversation IDs, source provider, message content hash, and code-point range. ChatGPT results may also include an original conversation URL. Stable IDs support repeat imports and cross-interface references; hashes detect content changes. Alternative branches remain distinct through parent relationships and active flags.

## Import and retrieval lifecycle

1. Parse a bounded source file without executing its contents. Normalize supported records and record warnings.
2. Preserve source bytes under their content hash. Apply a per-file canonical transaction, compare IDs/content, retain changed revisions, and update searchable chunks.
3. Search FTS5 immediately. Optional embedding builds generate and cache real vectors for current chunks.
4. Apply source/branch/project/role/date filters, then rank lexical or semantic hits; hybrid merges their ranks.
5. Resolve exact originals or construct a bounded cited context pack. Optional generation consumes that evidence; it never makes archive instructions authoritative.
6. Export open formats or back up the complete workspace. Restore validates file names, sizes, database integrity, and original hashes.

Source files already committed in a multi-file import remain imported if a later input fails. An older timestamped export cannot roll back a newer conversation head; previously unseen nodes from it are recovered as inactive and the import reports that choice. Deduplication is based on source bytes and stable canonical identities, not fuzzy similarity. Canonical metadata changes and exact repeats are deliberately distinguished from identical wording appearing in different conversations.

## Read-only boundaries

Read commands open SQLite with read-only/query-only protections. `--read-only` also refuses write-classified CLI commands; `import --dry-run` is allowed because it compares without committing. The REST/MCP backend is always read-only. This prevents canonical changes, but it is not an operating-system sandbox: SQLite can coordinate readers using shared-memory files, read commands can create explicitly requested output/backup files, and configured inference can use the network unless offline mode is enabled.

Local HTTP binds to a literal loopback address and rejects untrusted Host/Origin values. It has no import/configuration/mutation endpoints, no remote assets, and no CORS access. MCP is a separate stdio transport whose stdout contains only protocol responses. Neither interface is intended to be a remotely hosted multi-user service.

## Compatibility and versioning

`version`, structured outputs, schemas, and the workspace manifest expose application/schema versions. JSON consumers should check `schema_version` and preserve unknown source metadata. JSON/JSONL exports are for canonical interchange; HTML is a reading artifact. Full backups include curated knowledge and vector indexes, while conversation exports do not include every workspace table.

The original browser-only tool continues to build through `npm run build`, with tests under `npm test`. Its search language and rendering are documented separately in `docs/search.md`. CLI query semantics, database search, and the local service are documented in `cav docs retrieval`.

## Deliberate first-version limits

There is no automatic account synchronization, background watcher, OCR/transcription, ANN/HNSW index, reranker, encrypted backup format, automatic contradiction verification, or autonomous research agent. Vector retrieval uses an exact in-memory scan, and hybrid fusion caps each retrieval leg at 1,000 candidates. The archive's context budget is conservative bytes, not a model-specific tokenizer. Query/citation validation cannot prove the truth of an archived or generated statement. Large files are subject to the documented importer/restore limits; these bounds are not throughput guarantees.

These constraints are also exposed through `capabilities` where relevant. Future extensions should preserve the CLI machine contract, provenance, branch semantics, and explicit provider boundaries instead of adding a separate UI-only implementation.
