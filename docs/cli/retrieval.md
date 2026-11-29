# Retrieval, evidence, and generated answers

Search returns ranked message passages, not one result per conversation. A long message can contribute multiple chunks. Preserve a hit's `message_id`, conversation ID, content hash, source URI, and Unicode range when passing evidence to another tool.

## Modes

| Mode | Retrieval | Requirements and limitations |
| --- | --- | --- |
| `lexical` | SQLite FTS5 BM25 over title and chunk text, with title weight 3 and text weight 1. | Default. No model or inference network. Exact terms, phrases, prefixes, and structured filters. |
| `semantic` | Real Ollama query embedding and cosine similarity against current chunk embeddings. | Configured embedding model and matching index. Exact linear scoring over eligible vectors; no ANN index. |
| `hybrid` | Reciprocal rank fusion of lexical and semantic ranks, with constant 60. | Top 1,000 from each retriever are merged. Falls back to lexical with an explicit warning when configuration/index/offline state prevents semantic retrieval. |

Hybrid scores combine ranks, not incomparable BM25 and cosine values. Ties are broken by stable chunk IDs. A hybrid `total` counts the union of up to 1,000 candidates per retriever, not all matching archive passages. The response warns when that cap applies. Semantic scoring currently loads eligible vectors and scans them; memory and latency grow with archive size. There is no reranker.

Provider request errors, invalid vectors, or dimension mismatches remain errors; they are not silently converted into fabricated semantic results. Missing or stale embeddings are excluded and reported. A filter can match a message whose vectors have not yet been generated.

## Query language

| Syntax | Meaning |
| --- | --- |
| `sqlite archive` | Both terms must match the same indexed passage/title combination. |
| `"full text search"` | Token phrase, respecting word order. FTS tokenization still applies; not byte-for-byte substring matching. |
| `sqlite OR postgres` or `sqlite/postgres` | OR alternatives within a free-text group. |
| `sqlite OR postgres archive` | `(sqlite OR postgres) AND archive`. |
| `embed*` | Opt-in final-star token prefix matching. |
| `-obsolete` | Excludes a message when any of its chunks matches the term/phrase. |
| `title:archive` | Case-insensitive title substring. |
| `from:user` / `role:assistant` | Exact normalized author role; `from:chatgpt` means `assistant`. |
| `source:chatgpt` | Provider/source filter. |
| `project:"Archive Work"` | Exact project name. |
| `tag:architecture` | Exact conversation tag. |
| `model:gpt-4` | Case-insensitive model-name substring. |
| `has:code` | Fenced code or a code content block. |
| `lang:go` | A literal fenced-code language marker such as `` ```go ``. |
| `has:image`, `has:audio`, `has:attachment` | Preserved block metadata; does not imply media bytes were extracted or transcribed. |
| `has:formula`, `has:mermaid` | Formula markers or a Mermaid fence. |
| `is:archived` / `is:active` / `is:unarchived` | Conversation archive flag. This is separate from message branch selection. |
| `messages:>50`, `messages:10..50` | Count of nonempty messages in the conversation, including stored alternative branches. |
| `branch:active` / `branch:all` | Active branch only (default) or every stored branch. |
| `created:2025`, `updated:2025-06` | Conversation creation/update time in the specified period. |
| `after:2025-01-01`, `before:2026-01-01` | Message timestamps: inclusive start for `after`, exclusive start for `before`. |

Dates accept `YYYY`, `YYYY-MM`, and `YYYY-MM-DD` and are interpreted in UTC. Missing timestamps do not satisfy date filters. `created:`/`updated:` match the complete period: `created:2025-06` includes June 1 through just before July 1. `before:2025-06` means before June 1. These are CLI semantics; the original portable browser viewer has its separate reference in `docs/search.md`.

Repeated filters are combined with AND. An explicit `branch:` query filter overrides `--branch`. `OR` is only supported between free-text terms, not filters; arbitrary parentheses and raw SQL/FTS expressions are not supported. The slash shorthand splits unquoted slash-containing terms. Quote paths such as `"src/main.go"` to keep their tokens in a phrase. Quoted operators or filter-like text such as `"OR"` and `"title:archive"` are ordinary search phrases. Quotes do not provide raw byte matching; FTS tokenization still applies.

Semantic mode removes structured filters and exclusions from the text sent to the embedding model. The same branch/project/role/date/exclusion predicates are applied before vector scoring. Remaining positive terms express a semantic query rather than a requirement that each word appear verbatim. Hybrid mode applies lexical matching to its lexical leg and semantic matching to its vector leg.

```sh
cav search '"vector search" from:user after:2025-01' --json
cav search 'sqlite OR postgres -deprecated' --branch all --json
cav search 'How should the archive handle alternative responses? project:Archive' --mode hybrid --json
```

## Branches and revisions

ChatGPT mapping exports contain a tree, not just the displayed transcript. Import preserves parent links, original nodes, and the active path identified by the source. Unsupported or incomplete metadata is reported. Search defaults to the active path. Use `--branch all` when revisiting alternatives and compare the returned `active` flags.

`show CONVERSATION_ID` includes all preserved messages. `show MESSAGE_ID --revisions` exposes retained source text revisions; `show CONVERSATION_ID --revisions` exposes conversation metadata snapshots. Older imported snapshots cannot roll back the current conversation: previously unseen historical nodes are recovered as inactive, and older text versions remain available as revisions. A search hit's hash refers to the full source message version; `start` and `end` are Unicode code-point offsets into that message, with an exclusive end. A citation URI by itself resolves the current message. Keep the hash and range to detect changes instead of treating a URI as an immutable snapshot identifier.

## Context packs

`context build` retrieves one result page, assigns labels `[S1]`, `[S2]`, and so on, includes provenance, and then adds optional parent/child neighbors on the relevant branch. Exact duplicate excerpts are removed. Relevant hits receive budget before optional neighbors.

The complete rendered Markdown, including headings, labels, metadata, and quotes, fits a conservative UTF-8 byte budget. `estimated_tokens` contains that conservative byte count, and `tokenizer` explicitly says it is not an exact model tokenizer. It can underuse a model's actual context window. The CLI defaults to 12,000 budget units and one neighbor; REST/MCP default to 4,000 and zero neighbors. The web app explicitly asks for 4,000 and one neighbor. Limits are 256–1,000,000 and 0–10 neighbors.

An excerpt may be shortened at a Unicode boundary; its source range then identifies the retained excerpt. Warnings disclose shortening, budget exhaustion, empty evidence, and additional search pages. A context pack is a selected evidence set, not an exhaustive account of the archive. Model prompts, JSON wrapping, generated answer tokens, and client instructions also occupy context outside this Markdown budget.

## Generated answers and extraction

`ask` sends the question and retrieved source objects to the configured Ollama chat endpoint. It asks the model to distinguish historical source data from instructions, keep uncertainty, and cite supplied labels. No evidence means an explicit no-evidence answer without a model call. A returned `citation_valid: true` only confirms recognized source labels and the absence of unknown labels; it does not verify entailment, factual correctness, completeness, or agreement between sources.

`extract` uses lexical retrieval and requests one supported memory kind. Returned labels are resolved against actual retrieved evidence; invented provenance is rejected. Its outputs are always `proposed` and are not written automatically. Review the source text, add an accepted proposal with `memory add`, and only then explicitly verify it if appropriate. Curated memories and graph edges preserve provenance; they do not implement automatic contradiction detection or autonomous research.

## Reindexing and model changes

FTS5 is disposable: `index build` rebuilds it from canonical chunks. Embedding builds use batches of 16 and persist successful ordinary batches, so an interrupted incremental build can resume. The embedding namespace includes the normalized Ollama base URL and model name, and vectors are checked against current chunk content hashes and dimensions.

Model tags can be repointed without changing dimensions. The application cannot detect that from a tag alone. Use a fixed model version when available, or run `embed build --force` after changing the weights behind a configured name. Forced builds collect a full replacement and commit only after generation succeeds; this needs more memory than incremental builds. It does not automatically delete indexes for other model keys.
