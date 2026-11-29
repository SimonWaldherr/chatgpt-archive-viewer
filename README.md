# ChatGPT Archive Viewer

Turn a ChatGPT data export into a private, searchable, portable archive. The original browser-only HTML viewer is joined by **cav**, a local Go CLI with full-text retrieval, optional real vector search, and cited context packs.

## cav: local archive and knowledge CLI (4.0 alpha)

The new CLI preserves originals, message branches, and revisions in a local SQLite workspace. Search with FTS5/BM25, use an explicitly configured Ollama model for semantic or hybrid retrieval, and inspect every result's source URI, content hash, and text range. Every operation is available from the CLI; a local read-only browser app, REST API, and stdio MCP make the same evidence accessible to people and coding agents.

```sh
CGO_ENABLED=0 go build ./cmd/cav
./cav init ./my-archive.cav
export CAV_WORKSPACE="$PWD/my-archive.cav"
./cav import ./conversations.json
./cav search '"full text" OR embeddings' --json
./cav context build 'archive architecture' --max-tokens 12000
./cav serve
# Open http://127.0.0.1:7331
```

Build with Go 1.23 or newer. No Node runtime, external database, or model is needed for lexical search. Optional inference is disabled by `--offline`; remote inference requires an explicit opt-in. An embedding model and its generated index are required for semantic retrieval. Context budgets are conservative UTF-8 byte counts, not exact model token counts. This initial implementation uses exact vector scans and capped hybrid candidate sets; automatic sync, OCR, HNSW/reranking, and autonomous research are not implemented.

The CLI also includes canonical JSON/JSONL and portable HTML export, backups/restore, projects/tags, source-backed proposed/verified memories, and a manually curated evidence graph. Codex and other agents can discover the exact contract with `./cav schema commands --json`, `./cav capabilities --json`, and `./cav docs agents`.

- [Quickstart and import formats](docs/cli/getting-started.md)
- [Complete CLI reference](docs/cli/reference.md)
- [Retrieval semantics and limitations](docs/cli/retrieval.md)
- [Architecture](docs/cli/architecture.md) and [privacy](docs/cli/privacy.md)
- [Codex / agent guide](docs/cli/agents.md) and [repository agent instructions](AGENTS.md)
- [Local REST API](docs/api.md) and [MCP stdio](docs/mcp.md)

## Portable browser viewer

The original tool below converts exports directly in the browser into a self-contained HTML reader. Its processing stays in your browser; conversation data is not uploaded by the tool. Its separate search language is documented in [docs/search.md](docs/search.md).

## ✨ Features

- **Current export support**: Open `conversations.json` as well as legacy `chat.html` exports
- **🔍 Advanced Search**: Search titles and messages with useful operators:
  - Use quotes for exact phrases: `"exact phrase"`
  - Use `-` to exclude terms: `javascript -error`
  - Use `/` for OR searches: `python/javascript`
  - Or use the readable form: `python OR javascript`
  - Limit by title or author: `title:project from:user`
  - Filter models and content: `model:gpt-4o has:code`
  - Filter status and size: `is:archived messages:>50`
  - Filter activity dates: `after:2025-01-01 before:2026-01-01`
  - Filter creation or update periods: `created:2025 updated:2026-01`
  - Combine all operators: `"machine learning" python -error`
  - Search ignores case and diacritics, so `cafe` also finds `Café`
- **Search reference**: See [docs/search.md](docs/search.md) for every operator, date semantics, and examples
- **↕️ Flexible sorting**: Sort independently by creation date, last change, title, or message count
- **🌙 Dark Mode**: Automatic dark mode detection with manual toggle
- **📚 Fast browsing**: Conversations are sorted, collapsed, and rendered lazily for large archives
- **🔗 Direct Links**: Quick access to each conversation on chatgpt.com
- **💾 Settings Persistence**: Dark mode preference saved locally
- **📱 Responsive Design**: Works great on mobile and desktop
- **⚡ Performance**: Optimized for large chat archives
- **⌨️ Accessible controls**: Responsive layout, keyboard search (`/`) and reduced-motion support
- **🧳 Portable output**: The generated viewer is one self-contained file with no external dependencies

## 🚀 How to Use

### Option 1: Online Tool (Recommended)

1. **Download your Chats from ChatGPT**:
   - Navigate to `Menu → Data Controls → Data Export`
   - Follow the instructions to receive your download link via email
   - Download and unzip the zip file

2. **Open Your Chat Archive**:
   - Visit the [Chat Archive Enhancer Tool](https://simonwaldherr.github.io/chatgpt-archive-viewer/)
   - Choose `conversations.json` (recommended) or a legacy `chat.html` file

3. **Save or Open Enhanced Archive**:
   - Click `Save viewer` to download the enhanced archive
   - Or click `Preview` to inspect it directly in the browser

### Option 2: Local Development

1. **Clone the repository**:

   ```bash
   git clone https://github.com/SimonWaldherr/chatgpt-archive-viewer.git
   cd chatgpt-archive-viewer
   ```

2. **Install dependencies**:

   ```bash
   npm install
   ```

3. **Build the project**:

   ```bash
   npm run build
   ```

4. **Start local server**:

   ```bash
   npm run preview
   ```

## 🛠️ Development

### Build System

The project uses a modern build system that automatically generates the embedded templates:

- **Templates**: Located in `templates/` directory
  - `pre.html`: HTML header and styles
  - `post.html`: JavaScript functionality
- **Build Script**: `build.js` automatically encodes templates and updates `index.html`
- **Testing**: `test.js` validates the build process

### Available Scripts

```bash
npm run build    # Build the project
npm run build:example # Build the project and regenerate example/chat-enhanced.html
npm run dev      # Build and start development server
npm run preview  # Start preview server
npm test         # Run tests
npm run lint     # Lint JavaScript files
npm run format   # Format code with Prettier
```

### Architecture

The tool works by:

1. Reading `conversations.json` or extracting conversation data from a legacy HTML export
2. Validating and normalizing the conversation data locally
3. Injecting enhanced HTML templates with modern JavaScript
4. Creating an improved interface with search and UI enhancements

## 📝 Example

- [Original ChatGPT archive example](https://simonwaldherr.github.io/chatgpt-archive-viewer/example/chat-original.html)
- [Enhanced version by this tool](https://simonwaldherr.github.io/chatgpt-archive-viewer/example/chat-enhanced.html)
