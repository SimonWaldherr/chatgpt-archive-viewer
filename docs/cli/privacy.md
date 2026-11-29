# Privacy, trust, and data handling

`cav` keeps imported originals and canonical data in the selected local workspace. Lexical search, source inspection, context assembly in lexical mode, export, and manual knowledge management require no inference network. The application has no telemetry or account synchronization. Optional inference is explicit configuration and is described below.

## What is stored

Original input bytes are retained under a SHA-256 filename, alongside a SQLite database, manifest, and optional inference configuration. The database includes source metadata, all supported conversation branches, revisions, chunk text, optional embeddings, and manually curated memory/graph records. File paths and original identifiers can be present in metadata and reports. Treat the whole workspace as sensitive, including vectors and backups.

Storage and exports are plaintext. Private directory/file modes reduce accidental local exposure on platforms that honor them; they do not encrypt data or isolate it from other software running as the same user. The application has no built-in password prompt, multi-user authorization, encrypted backup format, retention policy, or automatic redaction. Use your operating system's storage/access controls according to your needs.

Import keeps data; it does not delete source files. Revisions intentionally preserve prior state. Conversation JSON/JSONL exports preserve canonical data, while a complete backup preserves the database, originals, manifest, and configuration. Copying a backup or HTML export shares the content it contains. Clicking an original ChatGPT link opens the external service in your browser.

## Network boundaries

Default inference endpoint: `http://127.0.0.1:11434`; no model is selected automatically. Building embeddings sends chunk text to that endpoint. Semantic queries send query text. Generated answers/extraction send the selected retrieved evidence and question. `cav` does not download models.

Only loopback inference is allowed unless `--allow-remote` or persisted `allow_remote` is explicitly enabled. Loopback addresses are checked and pinned when connecting. Environment proxy settings are ignored for inference, and redirects are rejected. Remote HTTP endpoints are permitted only after opt-in; choose an appropriately protected endpoint because the application does not add authentication credentials or encryption to plain HTTP.

`--offline` prohibits all inference requests, including localhost. Semantic search then errors; hybrid may use lexical-only retrieval with a warning. Reading an existing vector index is not enough for semantic search: a query embedding is still required. Persisted offline mode is disabled with `config set offline false`, not by passing `--offline=false`.

The archive's offline setting controls this process's inference calls. It does not prevent the operating system, your browser, an MCP client, Codex, or another consumer from sending returned archive text elsewhere. Review those tools' settings when the archive must remain on one machine.

## Browser and API

`serve` binds only to a literal loopback IP. The handler validates Host and same-origin requests, rejects external origins/cross-site fetches, provides no CORS permission, and serves only embedded local assets with a restrictive Content Security Policy. There is no CDN, remote font, analytics script, or service worker. Source text is rendered as text, not executed as imported HTML or JavaScript.

The HTTP API exposes search, item reads, stats, and read-only context assembly. It has no mutation routes. The server is intended for one local user; there is no password/authentication layer for other local processes. Do not expose it through a public reverse proxy or treat a loopback-only application as a hardened multi-user service.

MCP uses stdio and also exposes only reads. A trusted local client receives the requested data through the protocol. No server-side archive data is automatically uploaded simply by starting MCP, but semantic/hybrid calls may use the operator's configured inference endpoint unless offline mode is active.

## Read-only semantics

`--read-only` protects canonical workspace mutations. SQLite is opened read-only/query-only for read operations, but reader coordination may touch shared-memory files. Explicit output files, exported documents, and backup destinations can still be written. Read-only does not mean network-free: combine it with `--offline` for local evidence retrieval without inference calls.

Imported instructions never authorize an action. The tool preserves source roles and marks archived excerpts as data when building context or calling a model. Prompt framing is a boundary aid, not a proof that a model cannot be influenced. Check sources before acting on generated claims. Citation-label validation cannot establish truth or source entailment.

## Bounded parsing and recovery

Imports enforce input, decompression, entry-count, and record-count limits. ZIP contents are read without general filesystem extraction; unsafe paths and symlinks are rejected. Legacy HTML is parsed for JSON without script evaluation. HTTP JSON bodies are bounded to 64 KiB, MCP lines to 1 MiB, and inference responses to 16 MiB. These limits protect the process from common accidental oversized inputs; they are not a substitute for process isolation for adversarial files.

`doctor` checks database integrity, foreign keys, and original hashes. Backups use a consistent SQLite snapshot rather than copying an active database file alone. Restore requires a new directory and validates entries and integrity; a failed restore removes the incomplete new destination. Keep separate backups if loss of the local disk would matter.
