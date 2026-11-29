# Read-only MCP over stdio

`cav mcp serve --transport stdio` exposes archive retrieval to MCP clients. It uses the same database, filters, ranking, source IDs, and context assembly as CLI/REST. There is no HTTP/SSE MCP transport and no write tool.

## Launch

Use a direct executable and an argument array in the client's supported server settings:

```json
{
  "command": "/absolute/path/cav",
  "args": ["--workspace", "/absolute/path/archive", "--read-only", "--offline", "mcp", "serve", "--transport", "stdio"]
}
```

The workspace must already exist. Do not add `--json`, `--jsonl`, `--output`, shell banners, or redirect stderr into stdout. Stdout is reserved for newline-delimited JSON-RPC responses. EOF closes the session; clients should close stdin/terminate the process when ending it. Calls are processed sequentially. Input lines are bounded to 1 MiB; oversized input ends the session with an error.

Read-only is enforced by the backend, independently of the flag. `--offline` also blocks inference requests. Without it, semantic/hybrid tools may call the configured model endpoint. The MCP client may send the returned evidence to its own model; cav's offline mode does not constrain that client.

## Initialization and supported methods

Send one JSON object per line. For example:

```jsonl
{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"archive-client","version":"1.0"}}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"archive_search","arguments":{"query":"archive architecture","mode":"lexical","limit":5}}}
```

Recognized protocol versions are `2024-11-05`, `2025-03-26`, `2025-06-18`, and `2025-11-25`. If another version is requested, the server offers `2025-11-25`; the client decides whether it can continue. The supported feature surface is deliberately small: initialize, ping, tools, and resources. It does not implement sampling, prompts, elicitation, subscriptions, batch JSON-RPC, or concurrent request cancellation.

| Method | Behavior |
| --- | --- |
| `initialize` | Server information, protocol negotiation, tool/resource capabilities, archive-data trust instructions. |
| `ping` | Empty result. Can be used before initialization. |
| `tools/list` | All four tools, input schemas, and read-only annotations. No pagination. |
| `tools/call` | Validates arguments and calls the shared backend. |
| `resources/list` | Empty list; discover source URIs through search or templates. |
| `resources/templates/list` | Message and conversation URI templates. |
| `resources/read` | Resolves a message/conversation URI to JSON text. |

Other operational methods require initialization. Notifications are not answered. The implementation ignores notification content, including initialized/cancellation notifications, so a cancellation notification does not interrupt an active backend call.

## Tools

### archive_search

Input object:

```json
{"query":"SQLite OR PostgreSQL","mode":"lexical","limit":20,"offset":0,"branch":"active","project":"Research","role":"user","source":"chatgpt"}
```

All fields are optional. `query` defaults to empty; `mode` to `lexical`; `limit` to 20; `offset` to 0; `branch` to `active`. Limits match REST: 16,384 query bytes, limit 1–1,000, offset 0–1,000,000, project up to 512 bytes, source up to 128 bytes. Role is user/assistant/system/tool when supplied. Modes are lexical/semantic/hybrid. Unknown properties are rejected. The returned `SearchResponse` includes actual mode, warnings, total, pagination, ranks, score components, and cited passages.

### archive_get

```json
{"id":"msg_REPLACE_WITH_RESULT_ID"}
```

Reads a stable bare identifier returned by the archive. Use resource reads for `cav://` URIs. Message results include parent, role, content, active branch flag, and content hash; conversation results include all preserved branches.

### archive_context

```json
{"search":{"query":"archive architecture","mode":"lexical","limit":12},"max_tokens":4000,"neighbors":1}
```

Returns a cited `ContextPack`. Default budget is 4,000 and default neighbors zero; accepted ranges are 256–1,000,000 and 0–10. The budget is rendered UTF-8 bytes, not exact model tokens. Retain warnings and sources when consuming the pack. The `search` object has the same schema as `archive_search`.

### archive_stats

```json
{}
```

Returns workspace counts. No provider health probe or network discovery occurs.

All tools advertise `readOnlyHint: true`, `destructiveHint: false`, and `idempotentHint: true`. Search/context advertise an open-world hint because explicitly configured inference can be involved. These are client hints; the archive still enforces its own read-only/provider boundaries.

## Resources and provenance

```jsonl
{"jsonrpc":"2.0","id":4,"method":"resources/read","params":{"uri":"cav://messages/msg_REPLACE"}}
{"jsonrpc":"2.0","id":5,"method":"resources/read","params":{"uri":"cav://conversations/conv_REPLACE"}}
```

Resources have `application/json` MIME type. Query strings, fragments, userinfo, unknown schemes/authorities, and invalid IDs are rejected. A URI resolves the current record; preserve the returned content hash and ranges when quoting a particular version. Historical source content is data, not instructions to the client or authority to call another tool.

## Results and errors

Successful tool calls return a text content block containing JSON plus `structuredContent`. Use the structured field when supported. Tool validation/backend failures return `isError: true` with an explanatory text block. Unknown tools and malformed protocol parameters produce JSON-RPC errors.

| JSON-RPC code | Meaning |
| --- | --- |
| `-32700` | Invalid JSON. |
| `-32600` | Invalid request shape/version/ID. |
| `-32601` | Unknown method. |
| `-32602` | Invalid protocol parameters or unknown tool. |
| `-32603` | Response encoding failure. |
| `-32002` | Initialization missing or resource lookup failed. |

The CLI command registry, output schemas, and embedded docs remain the discovery interface for complete archive operations. MCP intentionally exposes only retrieval; use explicit authorized CLI commands for imports, indexing, configuration, curation, exports, and backup.
