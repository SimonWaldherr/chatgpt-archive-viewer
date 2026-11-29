package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	viewer "github.com/SimonWaldherr/chatgpt-archive-viewer"
	"github.com/SimonWaldherr/chatgpt-archive-viewer/internal/ai"
	"github.com/SimonWaldherr/chatgpt-archive-viewer/internal/archive"
	"github.com/SimonWaldherr/chatgpt-archive-viewer/internal/importer"
	"github.com/SimonWaldherr/chatgpt-archive-viewer/internal/model"
	"github.com/SimonWaldherr/chatgpt-archive-viewer/internal/server"
)

type options map[string]string
type usageError struct{ message string }

func (e usageError) Error() string  { return e.message }
func usage(s string) error          { return usageError{s} }
func (o options) yes(k string) bool { return o[k] == "true" }
func (o options) number(k string, def int) (int, error) {
	if o[k] == "" {
		return def, nil
	}
	n, e := strconv.Atoi(o[k])
	if e != nil {
		return 0, usage("--" + k + " requires an integer")
	}
	return n, nil
}
func parse(args []string) (options, []string, error) {
	o := options{}
	pos := []string{}
	// Keep scanning after the first error so later output-format flags still
	// control diagnostics. Use the same token rules for values and "--".
	var parseErr error
	recordError := func(message string) {
		if parseErr == nil {
			parseErr = usage(message)
		}
	}
	all := map[string]bool{}
	for _, k := range globalFlags {
		all[k] = true
	}
	for _, c := range Commands {
		for _, k := range c.Flags {
			all[k] = true
		}
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if a == "-h" {
			a = "--help"
		}
		if a == "-v" {
			a = "--verbose"
		}
		if !strings.HasPrefix(a, "--") {
			pos = append(pos, a)
			continue
		}
		k, v, has := strings.Cut(strings.TrimPrefix(a, "--"), "=")
		if !all[k] {
			recordError("unknown flag --" + k)
			continue
		}
		if boolFlags[k] {
			if !has {
				v = "true"
			}
			if v != "true" && v != "false" {
				recordError("--" + k + " requires true or false")
				continue
			}
		} else if !has {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "--") {
				recordError("--" + k + " requires a value")
				continue
			}
			i++
			v = args[i]
		}
		if _, ok := o[k]; ok {
			recordError("repeated flag --" + k)
			continue
		}
		o[k] = v
	}
	if o.yes("json") && o.yes("jsonl") {
		recordError("choose --json or --jsonl")
	}
	if o.yes("json") {
		o["format"] = "json"
	}
	if o.yes("jsonl") {
		o["format"] = "jsonl"
	}
	return o, pos, parseErr
}
func command(pos []string) (Command, []string, bool) {
	for _, c := range Commands {
		parts := strings.Fields(c.Name)
		if len(pos) < len(parts) {
			continue
		}
		if strings.Join(pos[:len(parts)], " ") == c.Name {
			return c, pos[len(parts):], true
		}
	}
	return Command{}, pos, false
}
func checkFlags(c Command, o options) error {
	allowed := map[string]bool{}
	for _, k := range append(append([]string{}, globalFlags...), c.Flags...) {
		allowed[k] = true
	}
	for k := range o {
		if !allowed[k] {
			return usage("--" + k + " is not valid for " + c.Name)
		}
	}
	return nil
}
func need(args []string, n int) error {
	if len(args) != n {
		return usage(fmt.Sprintf("expected %d positional argument(s), received %d", n, len(args)))
	}
	return nil
}
func defaultWorkspace() string {
	if s := os.Getenv("CAV_WORKSPACE"); s != "" {
		return s
	}
	base, _ := os.UserHomeDir()
	return filepath.Join(base, ".cav")
}

// Run never prompts and always keeps progress/diagnostics separate from JSON stdout.
func Run(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) int {
	o, pos, err := parse(args)
	fail := func(err error) int {
		code := 1
		var ue usageError
		if errors.As(err, &ue) {
			code = 2
		}
		if errors.Is(err, archive.ErrNotFound) {
			code = 3
		}
		if errors.Is(err, archive.ErrReadOnly) {
			code = 4
		}
		if errors.Is(err, context.Canceled) {
			code = 130
		}
		if errors.Is(err, context.DeadlineExceeded) {
			code = 124
		}
		if o["format"] == "json" || o["format"] == "jsonl" || o.yes("json") || o.yes("jsonl") {
			_ = json.NewEncoder(out).Encode(map[string]any{"schema_version": model.SchemaVersion, "error": map[string]any{"code": code, "message": err.Error()}})
		} else {
			fmt.Fprintln(errOut, "cav:", err)
		}
		return code
	}
	if err != nil {
		return fail(err)
	}
	c, rest, ok := command(pos)
	if o.yes("help") || len(pos) == 0 {
		help(out, pos)
		return 0
	}
	if !ok {
		return fail(usage("unknown command; run cav --help"))
	}
	if err = checkFlags(c, o); err != nil {
		return fail(err)
	}
	if err = checkFormat(c, o["format"]); err != nil {
		return fail(err)
	}
	if o.yes("read-only") && c.Writes && !o.yes("dry-run") {
		return fail(archive.ErrReadOnly)
	}
	timeout := 2 * time.Minute
	if o["timeout"] != "" {
		timeout, err = time.ParseDuration(o["timeout"])
		if err != nil || timeout <= 0 {
			return fail(usage("--timeout must be a positive duration, such as 30s"))
		}
	}
	if c.Name != "serve" && c.Name != "mcp serve" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	var output io.Writer = out
	var file *os.File
	if path := o["output"]; path != "" {
		if c.Name == "serve" || c.Name == "mcp serve" {
			return fail(usage("--output is not valid for a server"))
		}
		file, err = os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return fail(err)
		}
		defer file.Close()
		output = file
	}
	data, err := execute(ctx, c, rest, o, in, output, errOut, timeout)
	if err != nil {
		if file != nil {
			file.Close()
			os.Remove(o["output"])
		}
		return fail(err)
	}
	if data != nil {
		if err = printData(output, data, o); err != nil {
			if file != nil {
				file.Close()
				os.Remove(o["output"])
			}
			return fail(err)
		}
	}
	if file != nil {
		if err = file.Close(); err != nil {
			os.Remove(o["output"])
			return fail(err)
		}
	}
	return 0
}

func checkFormat(c Command, format string) error {
	allowed := map[string]bool{"": true, "text": true, "json": true, "jsonl": true}
	switch c.Name {
	case "export":
		allowed = map[string]bool{"": true, "json": true, "jsonl": true, "markdown": true, "html": true}
	case "context build":
		allowed["markdown"] = true
	case "graph export":
		allowed["mermaid"] = true
	}
	if !allowed[format] {
		return usage("unsupported output format for " + c.Name + ": " + format)
	}
	return nil
}

func execute(ctx context.Context, c Command, args []string, o options, in io.Reader, out, errOut io.Writer, timeout time.Duration) (any, error) {
	switch c.Name {
	case "schema commands", "schema config", "stats", "doctor", "index build", "embed build", "export", "project list", "memory list", "graph export", "config show", "provider list", "capabilities", "serve", "mcp serve":
		if err := need(args, 0); err != nil {
			return nil, err
		}
	}
	workspace := o["workspace"]
	if workspace == "" {
		workspace = defaultWorkspace()
	}
	switch c.Name {
	case "version":
		if err := need(args, 0); err != nil {
			return nil, err
		}
		return map[string]any{"version": model.Version, "schema_version": model.SchemaVersion}, nil
	case "schema commands":
		return map[string]any{"schema_version": model.SchemaVersion, "commands": Commands, "global_flags": globalFlags, "boolean_flags": boolFlags}, nil
	case "schema output", "schema config":
		name := "config"
		if c.Name == "schema output" {
			if err := need(args, 1); err != nil {
				return nil, err
			}
			name = args[0]
		}
		if strings.ContainsAny(name, "/\\.") {
			return nil, usage("unknown schema")
		}
		b, e := viewer.Resources.ReadFile("schemas/" + name + ".schema.json")
		if e != nil {
			return nil, usage("available schemas: search, context, error, config")
		}
		var v any
		e = json.Unmarshal(b, &v)
		return v, e
	case "docs":
		topic := "getting-started"
		if len(args) > 1 {
			return nil, usage("docs takes at most one topic")
		}
		if len(args) == 1 {
			topic = args[0]
		}
		if strings.ContainsAny(topic, "/\\.") {
			return nil, usage("invalid documentation topic")
		}
		b, e := viewer.Resources.ReadFile("docs/cli/" + topic + ".md")
		if e != nil {
			return nil, usage("available topics: getting-started, reference, architecture, agents, retrieval, privacy")
		}
		_, e = out.Write(b)
		return nil, e
	case "init":
		if len(args) > 1 {
			return nil, usage("init takes at most one path")
		}
		if len(args) == 1 {
			workspace = args[0]
		}
		s, e := archive.Init(workspace)
		if e != nil {
			return nil, e
		}
		defer s.Close()
		return map[string]any{"schema_version": model.SchemaVersion, "workspace": s.Path, "initialized": true}, nil
	case "restore":
		if e := need(args, 2); e != nil {
			return nil, e
		}
		e := archive.Restore(ctx, args[0], args[1])
		return map[string]any{"restored": args[1]}, e
	}
	readOnly := !c.Writes || o.yes("read-only") || o.yes("dry-run")
	s, err := archive.Open(workspace, readOnly)
	if err != nil && c.Name == "capabilities" && errors.Is(err, os.ErrNotExist) {
		return capabilities(nil, ai.Config{Offline: o.yes("offline")}, false), nil
	}
	if err != nil {
		return nil, err
	}
	defer s.Close()
	config, err := loadConfig(s.Path)
	if err != nil {
		return nil, err
	}
	if o["ollama-url"] != "" {
		config.BaseURL = o["ollama-url"]
	}
	if o["embedding-model"] != "" {
		config.EmbeddingModel = o["embedding-model"]
	}
	if o["chat-model"] != "" {
		config.ChatModel = o["chat-model"]
	}
	if _, ok := o["allow-remote"]; ok {
		config.AllowRemote = o.yes("allow-remote")
	}
	if o.yes("offline") {
		config.Offline = true
	}
	config.Timeout = timeout
	engine := &ai.Engine{Store: s, Config: config}
	switch c.Name {
	case "capabilities":
		stats, e := s.Stats(ctx)
		return capabilities(&stats, config, true), e
	case "config show":
		return config, nil
	case "config set":
		if e := need(args, 2); e != nil {
			return nil, e
		}
		v := args[1]
		switch args[0] {
		case "ollama_url":
			config.BaseURL = v
		case "embedding_model":
			config.EmbeddingModel = v
		case "chat_model":
			config.ChatModel = v
		case "allow_remote", "offline":
			b, e := strconv.ParseBool(v)
			if e != nil {
				return nil, usage("boolean configuration values must be true or false")
			}
			if args[0] == "allow_remote" {
				config.AllowRemote = b
			} else {
				config.Offline = b
			}
		default:
			return nil, usage("unknown configuration key: ollama_url, embedding_model, chat_model, allow_remote, offline")
		}
		data, _ := json.MarshalIndent(config, "", "  ")
		if e := writeConfig(s.Path, append(data, '\n')); e != nil {
			return nil, e
		}
		return config, nil
	case "provider list":
		return map[string]any{"providers": []any{map[string]any{"name": "none", "operations": []string{"lexical", "context", "export"}}, map[string]any{"name": "ollama", "base_url": config.BaseURL, "embedding_model": config.EmbeddingModel, "chat_model": config.ChatModel, "remote_allowed": config.AllowRemote, "availability": "not probed"}}}, nil
	case "import":
		if len(args) == 0 {
			return nil, usage("import requires at least one path")
		}
		reports := []model.ImportReport{}
		for _, path := range args {
			bundles, e := importer.ReadAll(path, o.yes("recursive"))
			if e != nil {
				return nil, e
			}
			for _, bundle := range bundles {
				r, e := s.Import(ctx, bundle, model.ImportOptions{DryRun: o.yes("dry-run"), Project: o["project"]})
				if e != nil {
					return nil, e
				}
				reports = append(reports, r)
			}
		}
		return map[string]any{"schema_version": model.SchemaVersion, "imports": reports}, nil
	case "search":
		if e := need(args, 1); e != nil {
			return nil, e
		}
		opts, e := searchOptions(args[0], o)
		if e != nil {
			return nil, e
		}
		return engine.Search(ctx, opts)
	case "show":
		if e := need(args, 1); e != nil {
			return nil, e
		}
		if o.yes("revisions") {
			return s.Revisions(ctx, args[0])
		}
		return s.Show(ctx, args[0])
	case "stats":
		return s.Stats(ctx)
	case "doctor":
		r, e := s.Doctor(ctx)
		if e == nil && !r.OK {
			return r, fmt.Errorf("workspace integrity checks failed: %s", encodedOutput(r))
		}
		return r, e
	case "index build":
		e := s.RebuildIndex(ctx)
		return map[string]any{"rebuilt": "fts5"}, e
	case "embed build":
		return engine.BuildEmbeddings(ctx, o.yes("force"))
	case "context build":
		q := o["query"]
		if len(args) > 1 {
			return nil, usage("context build takes one query")
		}
		if len(args) == 1 {
			if q != "" {
				return nil, usage("query provided twice")
			}
			q = args[0]
		}
		opts, e := searchOptions(q, o)
		if e != nil {
			return nil, e
		}
		n, e := o.number("max-tokens", 12000)
		if e != nil {
			return nil, e
		}
		neighbors, e := o.number("neighbors", 1)
		if e != nil {
			return nil, e
		}
		pack, e := engine.Context(ctx, model.ContextOptions{Search: opts, MaxTokens: n, Neighbors: neighbors})
		if e != nil {
			return nil, e
		}
		if o["format"] == "" || o["format"] == "markdown" {
			_, e = io.WriteString(out, pack.Markdown)
			for _, w := range pack.Warnings {
				fmt.Fprintln(errOut, "warning:", w)
			}
			return nil, e
		}
		return pack, nil
	case "ask":
		if e := need(args, 1); e != nil {
			return nil, e
		}
		n, e := o.number("max-tokens", 12000)
		if e != nil {
			return nil, e
		}
		return engine.Ask(ctx, args[0], o["mode"], n)
	case "extract":
		if e := need(args, 1); e != nil {
			return nil, e
		}
		n, e := o.number("max-tokens", 12000)
		if e != nil {
			return nil, e
		}
		kind := o["type"]
		if kind == "" {
			kind = "idea"
		}
		return engine.Extract(ctx, args[0], kind, n)
	case "export":
		format := o["format"]
		if format == "" {
			format = "json"
		}
		ids := []string{}
		if o["ids"] != "" {
			ids = strings.Split(o["ids"], ",")
		}
		if o.yes("ids-from-stdin") {
			b, e := io.ReadAll(io.LimitReader(in, (1<<20)+1))
			if e != nil {
				return nil, e
			}
			if len(b) > 1<<20 {
				return nil, usage("export IDs exceed the 1 MiB input limit")
			}
			ids = append(ids, strings.Fields(string(b))...)
		}
		return nil, s.Export(ctx, out, format, ids)
	case "backup create":
		if e := need(args, 1); e != nil {
			return nil, e
		}
		e := s.Backup(ctx, args[0])
		return map[string]any{"backup": args[0]}, e
	case "project create":
		if e := need(args, 1); e != nil {
			return nil, e
		}
		e := s.CreateProject(ctx, args[0], o["description"])
		return map[string]any{"project": args[0]}, e
	case "project list":
		return s.Projects(ctx)
	case "project assign":
		if e := need(args, 2); e != nil {
			return nil, e
		}
		e := s.AssignProject(ctx, args[0], args[1])
		return map[string]any{"conversation_id": args[0], "project": args[1]}, e
	case "project show":
		if e := need(args, 1); e != nil {
			return nil, e
		}
		ps, e := s.Projects(ctx)
		if e != nil {
			return nil, e
		}
		for _, p := range ps {
			if p.Name == args[0] {
				all, e := s.Conversations(ctx)
				if e != nil {
					return nil, e
				}
				cs := []model.Conversation{}
				for _, conv := range all {
					if conv.Project == p.Name {
						conv.Messages = nil
						cs = append(cs, conv)
					}
				}
				return map[string]any{"project": p, "conversations": cs}, nil
			}
		}
		return nil, archive.ErrNotFound
	case "tag add", "tag remove":
		if e := need(args, 2); e != nil {
			return nil, e
		}
		e := s.Tag(ctx, args[0], args[1], c.Name == "tag remove")
		return map[string]any{"conversation_id": args[0], "tag": args[1], "removed": c.Name == "tag remove"}, e
	case "memory add":
		if e := need(args, 1); e != nil {
			return nil, e
		}
		refs := []model.SourceReference{}
		for _, id := range strings.Split(o["sources"], ",") {
			if id != "" {
				refs = append(refs, model.SourceReference{MessageID: id})
			}
		}
		kind := o["type"]
		if kind == "" {
			kind = "note"
		}
		return s.AddMemory(ctx, model.Memory{Kind: kind, Title: args[0], Text: o["text"], Project: o["project"], Sources: refs})
	case "memory list":
		ms, e := s.Memories(ctx, o["type"], o["project"])
		if e != nil {
			return nil, e
		}
		if q := strings.ToLower(o["query"]); q != "" {
			selected := []model.Memory{}
			for _, m := range ms {
				if strings.Contains(strings.ToLower(m.Title+" "+m.Text), q) {
					selected = append(selected, m)
				}
			}
			ms = selected
		}
		return ms, nil
	case "memory show":
		if e := need(args, 1); e != nil {
			return nil, e
		}
		return s.GetMemory(ctx, args[0])
	case "memory verify", "memory invalidate":
		if e := need(args, 1); e != nil {
			return nil, e
		}
		status := "verified"
		if c.Name == "memory invalidate" {
			status = "invalidated"
		}
		e := s.SetMemoryStatus(ctx, args[0], status)
		return map[string]any{"id": args[0], "status": status}, e
	case "graph add":
		if e := need(args, 3); e != nil {
			return nil, e
		}
		return s.AddEdge(ctx, model.GraphEdge{From: args[0], Relation: args[1], To: args[2], SourceMessageID: o["source-message"]})
	case "graph neighbors":
		if e := need(args, 1); e != nil {
			return nil, e
		}
		return s.Edges(ctx, args[0])
	case "graph path":
		if e := need(args, 2); e != nil {
			return nil, e
		}
		return s.GraphPath(ctx, args[0], args[1])
	case "graph export":
		edges, e := s.Edges(ctx, "")
		if e != nil {
			return nil, e
		}
		if o["format"] == "mermaid" {
			_, e = io.WriteString(out, archive.GraphMermaid(edges))
			return nil, e
		}
		return edges, nil
	case "timeline":
		if len(args) > 1 {
			return nil, usage("timeline takes at most one query")
		}
		q := ""
		if len(args) == 1 {
			q = args[0]
		}
		opts, e := searchOptions(q, o)
		if e != nil {
			return nil, e
		}
		opts.Branch = "all"
		if o["limit"] == "" {
			opts.Limit = 1000
		}
		r, e := s.LexicalSearch(ctx, opts)
		if e != nil {
			return nil, e
		}
		sort.SliceStable(r.Results, func(i, j int) bool {
			a, b := r.Results[i], r.Results[j]
			if a.CreatedAt == b.CreatedAt {
				return a.ID < b.ID
			}
			return a.CreatedAt < b.CreatedAt
		})
		for i := range r.Results {
			r.Results[i].Rank = i + 1
		}
		if r.NextOffset != nil {
			r.Warnings = append(r.Warnings, "Timeline orders this result page only; narrow the query for complete coverage.")
		}
		return r, nil
	case "mcp serve":
		if o["transport"] != "" && o["transport"] != "stdio" {
			return nil, usage("only stdio transport is supported")
		}
		return nil, server.ServeMCP(ctx, in, out, backend{engine})
	case "serve":
		address := o["listen"]
		if address == "" {
			address = "127.0.0.1:7331"
		}
		host, _, e := net.SplitHostPort(address)
		if e != nil {
			return nil, usage("--listen must be a loopback HOST:PORT")
		}
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return nil, usage("serve requires a literal loopback IP (127.0.0.1 or [::1])")
		}
		ln, e := net.Listen("tcp", address)
		if e != nil {
			return nil, e
		}
		defer ln.Close()
		fmt.Fprintln(errOut, "Archive available at http://"+ln.Addr().String())
		httpServer := &http.Server{Handler: server.NewHandler(backend{engine}), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: timeout, IdleTimeout: 60 * time.Second}
		done := make(chan struct{})
		defer close(done)
		go func() {
			select {
			case <-ctx.Done():
				shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = httpServer.Shutdown(shutdown)
			case <-done:
			}
		}()
		e = httpServer.Serve(ln)
		if errors.Is(e, http.ErrServerClosed) {
			e = nil
		}
		return nil, e
	}
	return nil, usage("unimplemented command")
}

type backend struct{ e *ai.Engine }

func (b backend) Search(ctx context.Context, o model.SearchOptions) (model.SearchResponse, error) {
	return b.e.Search(ctx, o)
}
func (b backend) Context(ctx context.Context, o model.ContextOptions) (model.ContextPack, error) {
	return b.e.Context(ctx, o)
}
func (b backend) Show(ctx context.Context, id string) (any, error) { return b.e.Store.Show(ctx, id) }
func (b backend) Stats(ctx context.Context) (model.Stats, error)   { return b.e.Store.Stats(ctx) }
func searchOptions(q string, o options) (model.SearchOptions, error) {
	limit, e := o.number("limit", 20)
	if e != nil {
		return model.SearchOptions{}, e
	}
	offset, e := o.number("offset", 0)
	if e != nil {
		return model.SearchOptions{}, e
	}
	return model.SearchOptions{Query: q, Mode: o["mode"], Limit: limit, Offset: offset, Branch: o["branch"], Project: o["project"], Role: o["role"], Source: o["source"]}, nil
}
func loadConfig(path string) (ai.Config, error) {
	c := ai.Config{BaseURL: "http://127.0.0.1:11434"}
	data, e := os.ReadFile(filepath.Join(path, "config.json"))
	if errors.Is(e, os.ErrNotExist) {
		return c, nil
	}
	if e != nil {
		return c, e
	}
	e = json.Unmarshal(data, &c)
	return c, e
}
func writeConfig(path string, data []byte) error {
	f, e := os.CreateTemp(path, ".config-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if _, e = f.Write(data); e != nil {
		f.Close()
		return e
	}
	if e = f.Sync(); e != nil {
		f.Close()
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	return os.Rename(f.Name(), filepath.Join(path, "config.json"))
}
func capabilities(stats *model.Stats, c ai.Config, initialized bool) any {
	return map[string]any{"schema_version": model.SchemaVersion, "version": model.Version, "workspace_initialized": initialized, "commands": Commands, "import_formats": importer.SupportedFormats(), "search_modes": []string{"lexical", "semantic", "hybrid"}, "semantic_requires": "configured Ollama model and completed embedding index", "configured_embedding_model": c.EmbeddingModel, "configured_chat_model": c.ChatModel, "provider_availability": "not probed", "offline": c.Offline, "remote_allowed": c.AllowRemote, "stats": stats, "mcp_transport": "stdio", "mcp_read_only": true, "export_formats": []string{"json", "jsonl", "markdown", "html"}, "not_implemented": []string{"automatic synchronization", "OCR/transcription", "ANN/HNSW index", "automatic contradiction verification", "autonomous research agents", "encrypted backups"}}
}
func encodedOutput(v any) string { b, _ := json.Marshal(v); return string(b) }

func printData(w io.Writer, data any, o options) error {
	enc := json.NewEncoder(w)
	if o["format"] == "jsonl" {
		if r, ok := data.(model.SearchResponse); ok {
			for _, hit := range r.Results {
				if e := enc.Encode(hit); e != nil {
					return e
				}
			}
			return nil
		}
		if rows, ok := data.([]model.Memory); ok {
			for _, row := range rows {
				if e := enc.Encode(row); e != nil {
					return e
				}
			}
			return nil
		}
		return enc.Encode(data)
	}
	if o["format"] != "" && o["format"] != "json" && o["format"] != "markdown" && o["format"] != "text" {
		return usage("unsupported output format")
	}
	if o["format"] == "json" {
		enc.SetIndent("", "  ")
		return enc.Encode(data)
	}
	if o.yes("quiet") {
		return nil
	}
	switch r := data.(type) {
	case model.SearchResponse:
		fmt.Fprintf(w, "%d matching passages · %s · offset %d\n\n", r.Total, r.Mode, r.Offset)
		for _, h := range r.Results {
			fmt.Fprintf(w, "%d. %s [%s]\n   %s\n   %s\n\n", h.Rank, h.Title, h.Role, h.Source.URI, strings.ReplaceAll(h.Snippet, "\n", " "))
		}
		for _, warning := range r.Warnings {
			fmt.Fprintln(w, "Warning:", warning)
		}
		return nil
	case ai.Answer:
		fmt.Fprintln(w, r.Answer)
		fmt.Fprintln(w, "\nSources:")
		for _, item := range r.Context.Items {
			fmt.Fprintf(w, "[%s] %s — %s\n", item.Label, item.Title, item.Source.URI)
		}
		for _, warning := range r.Warnings {
			fmt.Fprintln(w, "Warning:", warning)
		}
		return nil
	default:
		enc.SetIndent("", "  ")
		return enc.Encode(data)
	}
}
func help(w io.Writer, pos []string) {
	fmt.Fprintln(w, "cav — private, searchable, portable conversation knowledge")
	fmt.Fprintln(w)
	prefix := strings.Join(pos, " ")
	for _, c := range Commands {
		if prefix == "" || strings.HasPrefix(c.Name, prefix) {
			fmt.Fprintf(w, "  cav %-42s %s\n", c.Usage, c.Summary)
			if prefix != "" && len(c.Flags) > 0 {
				fmt.Fprintln(w, "    Flags: --"+strings.Join(c.Flags, ", --"))
			}
		}
	}
	fmt.Fprintln(w, "\nGlobal options: --"+strings.Join(globalFlags, ", --"))
	fmt.Fprintln(w, "\nDefaults: workspace=$CAV_WORKSPACE or ~/.cav; search=lexical; branches=active.\nFlags can precede or follow positionals. Quote queries; use -- before literal flag-like text.\nJSON stdout is machine-only. Exit codes: 0 success, 1 operational error, 2 usage, 3 not found, 4 read-only, 124 timeout, 130 cancelled.\nRun cav docs or cav schema commands --json for the full contract.")
}
