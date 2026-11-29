# Local read-only REST API

Start the same backend used by the CLI:

```sh
cav --workspace /absolute/path/archive --read-only --offline serve --listen 127.0.0.1:7331
```

The browser app is served at `/`. All archive endpoints are read-only; context uses POST only to carry query options. The handler accepts local `localhost`, `127.0.0.1`, or `[::1]` Host authorities with valid ports. The CLI listener requires a literal loopback IP. Origin headers must exactly match the request scheme/authority. Cross-site fetches and CORS preflights are rejected. A command-line client without an Origin header can use the local API.

## Endpoints

| Method and path | Response |
| --- | --- |
| `GET /health` | Minimal ready/version response; not a full database integrity check. |
| `GET /api/stats` | Workspace counts. |
| `GET /api/search` | `SearchResponse`, same hit/provenance shape as CLI JSON. |
| `GET /api/item/{id}` | Conversation, message, chunk, or memory returned by the backend. Pass a bare stable ID. |
| `POST /api/context` | `ContextPack`, including source objects, rendered Markdown, budget metadata, and warnings. |

Other methods are rejected. `GET` routes support standard HTTP HEAD behavior. No import, deletion, configuration, model-build, or knowledge-edit routes exist. Use the CLI for those operations.

## Search

```sh
curl --get http://127.0.0.1:7331/api/search \
  --data-urlencode 'q="full text" from:user' \
  --data-urlencode 'mode=lexical' \
  --data-urlencode 'branch=all' \
  --data-urlencode 'limit=20'
```

| Parameter | Default / validation |
| --- | --- |
| `q` | Empty string, up to 16,384 bytes. Same query language as `cav search`. |
| `mode` | `lexical`; `semantic` or `hybrid` also accepted. |
| `limit` | `20`; integer 1–1,000. |
| `offset` | `0`; integer 0–1,000,000. |
| `branch` | `active`; or `all`. |
| `project` | Exact project name; up to 512 bytes. |
| `role` | Empty, `user`, `assistant`, `system`, or `tool`. |
| `source` | Source identifier; up to 128 bytes. |

Unknown or repeated query parameters fail. Response `mode` reports the actual retrieval mode, so a hybrid lexical fallback is visible. Always inspect warnings and use `next_offset` for pagination. Hybrid total is the capped candidate union described in `docs/cli/retrieval.md`.

## Source inspection and context

```sh
curl http://127.0.0.1:7331/api/item/msg_REPLACE

curl http://127.0.0.1:7331/api/context \
  --header 'Content-Type: application/json' \
  --data '{"search":{"query":"archive architecture","mode":"lexical","limit":12,"branch":"active"},"max_tokens":4000,"neighbors":1}'
```

Context JSON accepts `search` with the same options as MCP/CLI JSON (`query`, not `q`), `max_tokens` from 256 through 1,000,000, and `neighbors` from 0 through 10. Defaults are 4,000 and zero. A zero omitted numeric field selects its documented default. `max_tokens` is a conservative UTF-8 byte budget, not an exact tokenizer. JSON must be one object, with no unknown fields, and the request body is limited to 64 KiB. Require `application/json`.

## Errors and headers

Application errors are JSON:

```json
{"schema_version":"1.0","error":{"code":"invalid_argument","message":"mode must be lexical, semantic, or hybrid"}}
```

| Status | Meaning |
| --- | --- |
| `400` | Invalid input or actionable query/provider/backend failure. |
| `403` | Host, Origin, or fetch-origin rejected. |
| `404` | Missing archive item or route. |
| `405` | Unsupported method/CORS preflight. |
| `408` | Operation cancelled. |
| `415` | Context request is not JSON. |
| `504` | Operation deadline exceeded. |

Generic router 404/405 responses can be plain text; check HTTP status before parsing a body. Backend error text is retained for local troubleshooting. Successful responses use `Cache-Control: no-store`; content sniffing and framing are disabled. No credentials or archive data are stored in a service worker or remote asset cache. There is no authentication for other local processes, so keep the service local.

Read-only refers to canonical mutations. Semantic/hybrid requests can contact configured inference unless the server starts with `--offline`. API request parameters cannot override the operator's provider, remote-permission, or offline settings.
