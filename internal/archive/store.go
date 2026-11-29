// Package archive owns canonical storage. Search indexes are disposable projections.
package archive

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SimonWaldherr/chatgpt-archive-viewer/internal/model"
	_ "modernc.org/sqlite"
)

var ErrReadOnly = errors.New("workspace is read-only")
var ErrNotFound = errors.New("item not found")

type Store struct {
	DB       *sql.DB
	Path     string
	ReadOnly bool
}

const schema = `
CREATE TABLE IF NOT EXISTS meta(key TEXT PRIMARY KEY,value TEXT NOT NULL);
INSERT OR IGNORE INTO meta VALUES('schema_version','1');
CREATE TABLE IF NOT EXISTS imports(id TEXT PRIMARY KEY,source TEXT NOT NULL,name TEXT NOT NULL,hash TEXT NOT NULL,created_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS conversations(id TEXT PRIMARY KEY,source TEXT NOT NULL,title TEXT NOT NULL,created_at TEXT NOT NULL,updated_at TEXT NOT NULL,archived INTEGER NOT NULL,project TEXT NOT NULL,tags TEXT NOT NULL,json TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS messages(id TEXT PRIMARY KEY,conversation_id TEXT NOT NULL REFERENCES conversations(id),parent_id TEXT NOT NULL,role TEXT NOT NULL,text TEXT NOT NULL,created_at TEXT NOT NULL,model TEXT NOT NULL,active INTEGER NOT NULL,ordinal INTEGER NOT NULL,content_hash TEXT NOT NULL,json TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS messages_conversation ON messages(conversation_id,ordinal,id);
CREATE INDEX IF NOT EXISTS messages_parent ON messages(parent_id);
CREATE TABLE IF NOT EXISTS message_revisions(message_id TEXT NOT NULL,content_hash TEXT NOT NULL,json TEXT NOT NULL,import_id TEXT NOT NULL REFERENCES imports(id),seen_at TEXT NOT NULL,PRIMARY KEY(message_id,content_hash));
CREATE TABLE IF NOT EXISTS conversation_revisions(conversation_id TEXT NOT NULL,content_hash TEXT NOT NULL,json TEXT NOT NULL,import_id TEXT NOT NULL REFERENCES imports(id),seen_at TEXT NOT NULL,PRIMARY KEY(conversation_id,content_hash));
CREATE TABLE IF NOT EXISTS chunks(rowid INTEGER PRIMARY KEY,id TEXT NOT NULL UNIQUE,message_id TEXT NOT NULL REFERENCES messages(id),conversation_id TEXT NOT NULL REFERENCES conversations(id),start INTEGER NOT NULL,end INTEGER NOT NULL,title TEXT NOT NULL,text TEXT NOT NULL,content_hash TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS chunks_message ON chunks(message_id);
CREATE VIRTUAL TABLE IF NOT EXISTS chunk_fts USING fts5(title,text,content='chunks',content_rowid='rowid',tokenize='unicode61 remove_diacritics 2');
CREATE TRIGGER IF NOT EXISTS chunks_ai AFTER INSERT ON chunks BEGIN INSERT INTO chunk_fts(rowid,title,text) VALUES(new.rowid,new.title,new.text); END;
CREATE TRIGGER IF NOT EXISTS chunks_ad AFTER DELETE ON chunks BEGIN INSERT INTO chunk_fts(chunk_fts,rowid,title,text) VALUES('delete',old.rowid,old.title,old.text); END;
CREATE TRIGGER IF NOT EXISTS chunks_au AFTER UPDATE ON chunks BEGIN INSERT INTO chunk_fts(chunk_fts,rowid,title,text) VALUES('delete',old.rowid,old.title,old.text); INSERT INTO chunk_fts(rowid,title,text) VALUES(new.rowid,new.title,new.text); END;
CREATE TABLE IF NOT EXISTS embeddings(chunk_id TEXT NOT NULL REFERENCES chunks(id) ON DELETE CASCADE,model TEXT NOT NULL,content_hash TEXT NOT NULL,dimensions INTEGER NOT NULL,vector TEXT NOT NULL,PRIMARY KEY(chunk_id,model));
CREATE TABLE IF NOT EXISTS projects(name TEXT PRIMARY KEY,description TEXT NOT NULL,created_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS memories(id TEXT PRIMARY KEY,kind TEXT NOT NULL,title TEXT NOT NULL,text TEXT NOT NULL,status TEXT NOT NULL,project TEXT NOT NULL,sources TEXT NOT NULL,created_at TEXT NOT NULL,updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS edges(id TEXT PRIMARY KEY,from_id TEXT NOT NULL,to_id TEXT NOT NULL,relation TEXT NOT NULL,source_message_id TEXT NOT NULL REFERENCES messages(id));
`

func Init(path string) (*Store, error) {
	full, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if entries, readErr := os.ReadDir(full); readErr == nil {
		if len(entries) != 0 {
			return nil, fmt.Errorf("init requires a new or empty directory: %s", full)
		}
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return nil, readErr
	}
	if _, err = os.Stat(filepath.Join(full, "archive.sqlite")); err == nil {
		return nil, fmt.Errorf("workspace already exists: %s", full)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err = os.MkdirAll(filepath.Join(full, "originals"), 0700); err != nil {
		return nil, err
	}
	reserved, err := os.OpenFile(filepath.Join(full, "archive.sqlite"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	if err = reserved.Close(); err != nil {
		return nil, err
	}
	db, err := openDB(full, false)
	if err != nil {
		return nil, err
	}
	if _, err = db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	manifest := map[string]any{"format": "cav", "schema_version": model.SchemaVersion, "created_at": now(), "application_version": model.Version}
	data, _ := json.MarshalIndent(manifest, "", "  ")
	manifestFile, err := os.OpenFile(filepath.Join(full, "manifest.json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		db.Close()
		return nil, err
	}
	_, err = manifestFile.Write(append(data, '\n'))
	closeErr := manifestFile.Close()
	if err != nil || closeErr != nil {
		db.Close()
		return nil, errors.Join(err, closeErr)
	}
	_ = os.Chmod(filepath.Join(full, "archive.sqlite"), 0600)
	return &Store{DB: db, Path: full}, nil
}

func Open(path string, readOnly bool) (*Store, error) {
	full, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if _, err = os.Stat(filepath.Join(full, "archive.sqlite")); err != nil {
		return nil, fmt.Errorf("workspace not initialized at %s; run cav init PATH: %w", full, err)
	}
	db, err := openDB(full, readOnly)
	if err != nil {
		return nil, err
	}
	var version string
	if err = db.QueryRow("SELECT value FROM meta WHERE key='schema_version'").Scan(&version); err != nil {
		db.Close()
		return nil, fmt.Errorf("invalid workspace: %w", err)
	}
	if version != "1" {
		db.Close()
		return nil, fmt.Errorf("unsupported workspace schema %q", version)
	}
	return &Store{DB: db, Path: full, ReadOnly: readOnly}, nil
}
func openDB(path string, readOnly bool) (*sql.DB, error) {
	u := databaseURL(path)
	q := u.Query()
	q.Add("_pragma", "busy_timeout(10000)")
	q.Add("_pragma", "foreign_keys(1)")
	if readOnly {
		q.Set("mode", "ro")
		q.Add("_pragma", "query_only(1)")
	} else {
		q.Add("_pragma", "journal_mode(WAL)")
		q.Add("_pragma", "synchronous(FULL)")
	}
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err = db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// SQLite file URIs require forward slashes and /C:/ for Windows drive paths.
// net/url alone escapes backslashes but does not convert a filesystem path.
// https://www.sqlite.org/uri.html#the_uri_path
func databaseURL(workspace string) url.URL {
	filename := filepath.ToSlash(filepath.Join(workspace, "archive.sqlite"))
	if len(filename) >= 2 && filename[1] == ':' {
		filename = "/" + filename
	}
	return url.URL{Scheme: "file", Path: filename}
}

func (s *Store) Close() error { return s.DB.Close() }
func (s *Store) writable() error {
	if s.ReadOnly {
		return ErrReadOnly
	}
	return nil
}
func now() string          { return time.Now().UTC().Format(time.RFC3339Nano) }
func encoded(v any) string { b, _ := json.Marshal(v); return string(b) }

// Import keeps every original and revision. Missing nodes in later exports are retained.
func (s *Store) Import(ctx context.Context, b model.ImportBundle, opts model.ImportOptions) (model.ImportReport, error) {
	hash := model.Hash(b.Raw)
	id := model.StableID("imp", b.Source, hash)
	r := model.ImportReport{SchemaVersion: model.SchemaVersion, ImportID: id, Source: b.Source, Conversations: len(b.Conversations), DryRun: opts.DryRun, Warnings: append([]string{}, b.Warnings...)}
	if !opts.DryRun {
		if err := s.writable(); err != nil {
			return r, err
		}
	}
	for _, c := range b.Conversations {
		r.Messages += len(c.Messages)
	}
	var exists int
	err := s.DB.QueryRowContext(ctx, "SELECT count(*) FROM imports WHERE id=?", id).Scan(&exists)
	if err != nil {
		return r, err
	}
	if exists > 0 {
		r.Unchanged = r.Messages
		return r, nil
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: opts.DryRun})
	if err != nil {
		return r, err
	}
	defer tx.Rollback()
	stamp := now()
	if !opts.DryRun {
		// Store the exact input, never execute or unpack it. An orphan on rollback is harmless.
		if err = writeOriginal(s.Path, hash, b.Raw); err != nil {
			return r, err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO imports VALUES(?,?,?,?,?)", id, b.Source, b.Name, hash, stamp); err != nil {
			return r, err
		}
	}
	seen := map[string]bool{}
	for _, c := range b.Conversations {
		if c.ID == "" || c.Source == "" {
			return r, errors.New("import contains conversation without ID or source")
		}
		if seen[c.ID] {
			return r, fmt.Errorf("duplicate conversation ID in import: %s", c.ID)
		}
		seen[c.ID] = true
		var oldUpdated, oldProject, oldTags, oldJSON string
		e := tx.QueryRowContext(ctx, "SELECT updated_at,project,tags,json FROM conversations WHERE id=?", c.ID).Scan(&oldUpdated, &oldProject, &oldTags, &oldJSON)
		if e != nil && !errors.Is(e, sql.ErrNoRows) {
			return r, e
		}
		// An older snapshot must not silently restore superseded text/active branches.
		oldT, eo := time.Parse(time.RFC3339Nano, oldUpdated)
		newT, en := time.Parse(time.RFC3339Nano, c.UpdatedAt)
		older := e == nil && eo == nil && en == nil && newT.Before(oldT)
		if opts.Project != "" {
			c.Project = opts.Project
		} else if c.Project == "" {
			c.Project = oldProject
		}
		if len(c.Tags) == 0 && oldTags != "" {
			_ = json.Unmarshal([]byte(oldTags), &c.Tags)
		}
		if c.Tags == nil {
			c.Tags = []string{}
		}
		messages := c.Messages
		c.Messages = nil
		snapshotJSON := encoded(c)
		if older {
			// Preserve the current head, but recover previously unseen historical nodes.
			// Revisions from older exports remain available without rolling back current text.
			r.Warnings = append(r.Warnings, "Kept newer conversation snapshot; recovered unseen historical nodes as inactive: "+c.ID)
			if err = json.Unmarshal([]byte(oldJSON), &c); err != nil {
				return r, err
			}
			c.Project = oldProject
			if err = json.Unmarshal([]byte(oldTags), &c.Tags); err != nil {
				return r, err
			}
		}
		if !opts.DryRun {
			if c.Project != "" {
				if _, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO projects VALUES(?,?,?)", c.Project, "", stamp); err != nil {
					return r, err
				}
			}
			cj := encoded(c)
			if _, err = tx.ExecContext(ctx, `INSERT INTO conversations VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET source=excluded.source,title=excluded.title,created_at=excluded.created_at,updated_at=excluded.updated_at,archived=excluded.archived,project=excluded.project,tags=excluded.tags,json=excluded.json`, c.ID, c.Source, c.Title, c.CreatedAt, c.UpdatedAt, c.Archived, c.Project, encoded(c.Tags), cj); err != nil {
				return r, err
			}
			if _, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO conversation_revisions VALUES(?,?,?,?,?)", c.ID, model.Hash([]byte(snapshotJSON)), snapshotJSON, id, stamp); err != nil {
				return r, err
			}
			if !older {
				if _, err = tx.ExecContext(ctx, "UPDATE messages SET active=0 WHERE conversation_id=?", c.ID); err != nil {
					return r, err
				}
			}
			if _, err = tx.ExecContext(ctx, "UPDATE chunks SET title=? WHERE conversation_id=? AND title<>?", c.Title, c.ID, c.Title); err != nil {
				return r, err
			}
		}
		msgSeen := map[string]bool{}
		for _, m := range messages {
			if m.ID == "" || m.ConversationID != c.ID {
				return r, errors.New("invalid message identity or conversation reference")
			}
			if msgSeen[m.ID] {
				return r, fmt.Errorf("duplicate message ID %s", m.ID)
			}
			msgSeen[m.ID] = true
			if m.ContentHash == "" {
				m.ContentHash = model.Hash([]byte(encoded([]any{m.Role, m.Text, m.Blocks, m.Model})))
			}
			var oldHash, oldConv string
			e = tx.QueryRowContext(ctx, "SELECT content_hash,conversation_id FROM messages WHERE id=?", m.ID).Scan(&oldHash, &oldConv)
			if e != nil && !errors.Is(e, sql.ErrNoRows) {
				return r, e
			}
			if e == nil && oldConv != c.ID {
				return r, fmt.Errorf("message ID belongs to another conversation: %s", m.ID)
			}
			if older {
				m.Active = false
				if e == nil {
					r.Unchanged++
					if !opts.DryRun {
						if _, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO message_revisions VALUES(?,?,?,?,?)", m.ID, m.ContentHash, encoded(m), id, stamp); err != nil {
							return r, err
						}
					}
					continue
				}
			}
			changed := oldHash != m.ContentHash
			if errors.Is(e, sql.ErrNoRows) {
				r.Added++
			} else if changed {
				r.Updated++
			} else {
				r.Unchanged++
			}
			if opts.DryRun {
				continue
			}
			mj := encoded(m)
			if _, err = tx.ExecContext(ctx, `INSERT INTO messages VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET parent_id=excluded.parent_id,role=excluded.role,text=excluded.text,created_at=excluded.created_at,model=excluded.model,active=excluded.active,ordinal=excluded.ordinal,content_hash=excluded.content_hash,json=excluded.json`, m.ID, m.ConversationID, m.ParentID, m.Role, m.Text, m.CreatedAt, m.Model, m.Active, m.Ordinal, m.ContentHash, mj); err != nil {
				return r, err
			}
			if _, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO message_revisions VALUES(?,?,?,?,?)", m.ID, m.ContentHash, mj, id, stamp); err != nil {
				return r, err
			}
			if changed {
				if _, err = tx.ExecContext(ctx, "DELETE FROM chunks WHERE message_id=?", m.ID); err != nil {
					return r, err
				}
				for _, ch := range SplitMessage(m) {
					if _, err = tx.ExecContext(ctx, "INSERT INTO chunks(id,message_id,conversation_id,start,end,title,text,content_hash) VALUES(?,?,?,?,?,?,?,?)", ch.ID, m.ID, c.ID, ch.Start, ch.End, c.Title, ch.Text, ch.ContentHash); err != nil {
						return r, err
					}
				}
			}
		}
	}
	if opts.DryRun {
		return r, nil
	}
	return r, tx.Commit()
}

func writeOriginal(root, hash string, data []byte) error {
	dir := filepath.Join(root, "originals")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	dest := filepath.Join(dir, hash)
	if old, err := os.ReadFile(dest); err == nil {
		if model.Hash(old) != hash {
			return errors.New("original content hash mismatch")
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.CreateTemp(dir, ".import-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), dest)
}

// SplitMessage uses rune offsets into the original message. Overlap preserves local context.
// Deterministic chunks and content hashes allow independent index rebuilds and stale-vector checks.
func SplitMessage(m model.Message) []model.Chunk {
	text := []rune(m.Text)
	out := []model.Chunk{}
	const size = 1800
	const overlap = 200
	for start := 0; start < len(text); {
		end := start + size
		if end > len(text) {
			end = len(text)
		}
		if end < len(text) {
			for i := end; i > start+size/2; i-- {
				if text[i-1] == '\n' {
					end = i
					break
				}
			}
		}
		chunk := string(text[start:end])
		if strings.TrimSpace(chunk) != "" {
			out = append(out, model.Chunk{ID: model.StableID("chk", m.ID, fmt.Sprint(start), model.Hash([]byte(chunk))), MessageID: m.ID, ConversationID: m.ConversationID, Text: chunk, ContentHash: model.Hash([]byte(chunk)), Start: start, End: end})
		}
		if end == len(text) {
			break
		}
		start = end - overlap
	}
	return out
}

func (s *Store) GetMessage(ctx context.Context, id string) (model.Message, error) {
	var raw string
	var active bool
	var m model.Message
	err := s.DB.QueryRowContext(ctx, "SELECT json,active FROM messages WHERE id=?", id).Scan(&raw, &active)
	if errors.Is(err, sql.ErrNoRows) {
		return m, ErrNotFound
	}
	if err != nil {
		return m, err
	}
	err = json.Unmarshal([]byte(raw), &m)
	m.Active = active
	return m, err
}
func (s *Store) GetConversation(ctx context.Context, id string) (model.Conversation, error) {
	var raw, project, tags string
	var c model.Conversation
	err := s.DB.QueryRowContext(ctx, "SELECT json,project,tags FROM conversations WHERE id=?", id).Scan(&raw, &project, &tags)
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	}
	if err != nil {
		return c, err
	}
	if err = json.Unmarshal([]byte(raw), &c); err != nil {
		return c, err
	}
	c.Project = project
	_ = json.Unmarshal([]byte(tags), &c.Tags)
	rows, err := s.DB.QueryContext(ctx, "SELECT json,active FROM messages WHERE conversation_id=? ORDER BY ordinal,id", id)
	if err != nil {
		return c, err
	}
	defer rows.Close()
	c.Messages = []model.Message{}
	for rows.Next() {
		var m model.Message
		var active bool
		if err = rows.Scan(&raw, &active); err != nil {
			return c, err
		}
		if err = json.Unmarshal([]byte(raw), &m); err != nil {
			return c, err
		}
		m.Active = active
		c.Messages = append(c.Messages, m)
	}
	return c, rows.Err()
}
func (s *Store) Show(ctx context.Context, id string) (any, error) {
	id = strings.TrimPrefix(id, "cav://")
	parts := strings.Split(strings.Trim(id, "/"), "/")
	id = parts[len(parts)-1]
	if strings.HasPrefix(id, "conv_") {
		return s.GetConversation(ctx, id)
	}
	if strings.HasPrefix(id, "msg_") {
		return s.GetMessage(ctx, id)
	}
	if strings.HasPrefix(id, "mem_") {
		return s.GetMemory(ctx, id)
	}
	if strings.HasPrefix(id, "chk_") {
		var mid string
		if err := s.DB.QueryRowContext(ctx, "SELECT message_id FROM chunks WHERE id=?", id).Scan(&mid); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, ErrNotFound
			}
			return nil, err
		}
		return s.GetMessage(ctx, mid)
	}
	return nil, ErrNotFound
}
func (s *Store) Conversations(ctx context.Context) ([]model.Conversation, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT id FROM conversations ORDER BY created_at,id")
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	out := []model.Conversation{}
	for _, id := range ids {
		c, e := s.GetConversation(ctx, id)
		if e != nil {
			return nil, e
		}
		out = append(out, c)
	}
	return out, nil
}
func (s *Store) Stats(ctx context.Context) (model.Stats, error) {
	r := model.Stats{SchemaVersion: model.SchemaVersion}
	fields := []struct {
		table string
		out   *int
	}{{"conversations", &r.Conversations}, {"messages", &r.Messages}, {"chunks", &r.Chunks}, {"imports", &r.Imports}, {"message_revisions", &r.Revisions}, {"embeddings", &r.Embeddings}, {"memories", &r.Memories}}
	for _, f := range fields {
		if err := s.DB.QueryRowContext(ctx, "SELECT count(*) FROM "+f.table).Scan(f.out); err != nil {
			return r, err
		}
	}
	return r, nil
}

// Neighbors follows ancestors and only an unambiguous continuation. Sibling branches never leak.
func (s *Store) Neighbors(ctx context.Context, id string, count int) ([]model.Message, error) {
	if count < 0 || count > 10 {
		return nil, errors.New("neighbors must be between 0 and 10")
	}
	m, err := s.GetMessage(ctx, id)
	if err != nil {
		return nil, err
	}
	before := []model.Message{}
	p := m.ParentID
	seen := map[string]bool{id: true}
	for i := 0; i < count && p != "" && !seen[p]; i++ {
		seen[p] = true
		n, e := s.GetMessage(ctx, p)
		if e != nil {
			if errors.Is(e, ErrNotFound) {
				break
			}
			return nil, e
		}
		before = append(before, n)
		p = n.ParentID
	}
	out := []model.Message{}
	for i := len(before) - 1; i >= 0; i-- {
		out = append(out, before[i])
	}
	out = append(out, m)
	p = id
	for i := 0; i < count; i++ {
		rows, e := s.DB.QueryContext(ctx, "SELECT id FROM messages WHERE parent_id=? AND conversation_id=? ORDER BY id LIMIT 2", p, m.ConversationID)
		if e != nil {
			return nil, e
		}
		ids := []string{}
		for rows.Next() {
			var child string
			if e = rows.Scan(&child); e != nil {
				rows.Close()
				return nil, e
			}
			ids = append(ids, child)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return nil, e
		}
		if len(ids) != 1 || seen[ids[0]] {
			break
		}
		seen[ids[0]] = true
		n, e := s.GetMessage(ctx, ids[0])
		if e != nil {
			return nil, e
		}
		out = append(out, n)
		p = n.ID
	}
	return out, nil
}

func (s *Store) Chunks(ctx context.Context) ([]model.Chunk, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT id,message_id,conversation_id,text,content_hash,start,end FROM chunks ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Chunk{}
	for rows.Next() {
		var c model.Chunk
		if err = rows.Scan(&c.ID, &c.MessageID, &c.ConversationID, &c.Text, &c.ContentHash, &c.Start, &c.End); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
func (s *Store) Embeddings(ctx context.Context, key string) ([]model.Embedding, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT e.chunk_id,e.model,e.content_hash,e.vector FROM embeddings e JOIN chunks c ON c.id=e.chunk_id AND c.content_hash=e.content_hash WHERE e.model=? ORDER BY e.chunk_id", key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Embedding{}
	for rows.Next() {
		var e model.Embedding
		var raw string
		if err = rows.Scan(&e.ChunkID, &e.Model, &e.ContentHash, &raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(raw), &e.Vector); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
func (s *Store) PutEmbeddings(ctx context.Context, entries []model.Embedding) error {
	if err := s.writable(); err != nil {
		return err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, e := range entries {
		if len(e.Vector) == 0 || e.Model == "" {
			return errors.New("embedding has no dimensions or model")
		}
		raw, err := json.Marshal(e.Vector)
		if err != nil {
			return err
		}
		var hash string
		if err = tx.QueryRowContext(ctx, "SELECT content_hash FROM chunks WHERE id=?", e.ChunkID).Scan(&hash); err != nil {
			return err
		}
		if hash != e.ContentHash {
			return errors.New("chunk changed while embedding; retry build")
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO embeddings VALUES(?,?,?,?,?) ON CONFLICT(chunk_id,model) DO UPDATE SET content_hash=excluded.content_hash,dimensions=excluded.dimensions,vector=excluded.vector", e.ChunkID, e.Model, e.ContentHash, len(e.Vector), string(raw)); err != nil {
			return err
		}
	}
	return tx.Commit()
}
func (s *Store) RebuildIndex(ctx context.Context) error {
	if err := s.writable(); err != nil {
		return err
	}
	_, err := s.DB.ExecContext(ctx, "INSERT INTO chunk_fts(chunk_fts) VALUES('rebuild')")
	return err
}

func (s *Store) Revisions(ctx context.Context, id string) ([]json.RawMessage, error) {
	id = strings.TrimPrefix(strings.TrimPrefix(id, "cav://messages/"), "cav://conversations/")
	statement := "SELECT json FROM message_revisions WHERE message_id=? ORDER BY seen_at,content_hash"
	if strings.HasPrefix(id, "conv_") {
		statement = "SELECT json FROM conversation_revisions WHERE conversation_id=? ORDER BY seen_at,content_hash"
	} else if !strings.HasPrefix(id, "msg_") {
		return nil, ErrNotFound
	}
	rows, err := s.DB.QueryContext(ctx, statement, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []json.RawMessage{}
	for rows.Next() {
		var raw string
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		out = append(out, json.RawMessage(raw))
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, ErrNotFound
	}
	return out, nil
}
