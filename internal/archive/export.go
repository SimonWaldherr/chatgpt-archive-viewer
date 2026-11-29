package archive

import (
	"archive/zip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	viewer "github.com/SimonWaldherr/chatgpt-archive-viewer"
	"github.com/SimonWaldherr/chatgpt-archive-viewer/internal/model"
)

// Export writes canonical open formats, or the original single-file HTML reader.
func (s *Store) Export(ctx context.Context, w io.Writer, format string, ids []string) error {
	cs, err := s.Conversations(ctx)
	if err != nil {
		return err
	}
	if len(ids) > 0 {
		want := map[string]bool{}
		for _, id := range ids {
			want[id] = true
		}
		selected := []model.Conversation{}
		for _, c := range cs {
			if want[c.ID] {
				selected = append(selected, c)
				delete(want, c.ID)
			}
		}
		if len(want) > 0 {
			return errors.New("one or more export conversation IDs do not exist")
		}
		cs = selected
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	switch format {
	case "json":
		return enc.Encode(map[string]any{"schema_version": model.SchemaVersion, "conversations": cs})
	case "jsonl":
		enc.SetIndent("", "")
		for _, c := range cs {
			if err = enc.Encode(c); err != nil {
				return err
			}
		}
		return nil
	case "markdown":
		for _, c := range cs {
			if _, err = fmt.Fprintf(w, "# %s\n\nSource: %s · Conversation: %s\n\n", c.Title, c.Source, c.ID); err != nil {
				return err
			}
			for _, m := range c.Messages {
				if m.Text == "" {
					continue
				}
				branch := "active"
				if !m.Active {
					branch = "alternative"
				}
				if _, err = fmt.Fprintf(w, "## %s · %s · %s\n\nSource: cav://messages/%s\nRevision: %s\nParent: %s\n\n%s\n\n", m.Role, m.CreatedAt, branch, m.ID, m.ContentHash, m.ParentID, m.Text); err != nil {
					return err
				}
			}
		}
		return nil
	case "html":
		data := []map[string]any{}
		for _, c := range cs {
			mapping := map[string]any{}
			for _, m := range c.Messages {
				var parent any
				if m.ParentID != "" {
					parent = m.ParentID
				}
				mapping[m.ID] = map[string]any{"id": m.ID, "parent": parent, "message": map[string]any{"id": m.ID, "author": map[string]any{"role": m.Role}, "create_time": unixTime(m.CreatedAt), "content": map[string]any{"content_type": "text", "parts": []string{m.Text}}, "metadata": map[string]any{"model_slug": m.Model}}}
			}
			id := c.ExternalID
			if c.Source != "chatgpt" {
				id = "conversation-" + c.ID
			}
			data = append(data, map[string]any{"id": id, "title": c.Title, "mapping": mapping, "current_node": c.ActiveNodeID, "is_archived": c.Archived, "create_time": unixTime(c.CreatedAt), "update_time": unixTime(c.UpdatedAt)})
		}
		pre, _ := viewer.Templates.ReadFile("templates/pre.html")
		post, _ := viewer.Templates.ReadFile("templates/post.html")
		raw, err := json.Marshal(data)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(w, "%s\nwindow.__archiveViewerOptions = {\"markdown\":true};\nconst jsonData = %s;\n%s", pre, raw, post)
		return err
	default:
		return fmt.Errorf("unsupported export format %q (json, jsonl, markdown, html)", format)
	}
}

func unixTime(value string) any {
	t, e := time.Parse(time.RFC3339Nano, value)
	if e != nil {
		return nil
	}
	return float64(t.UnixNano()) / 1e9
}

func (s *Store) Doctor(ctx context.Context) (Health, error) {
	h := Health{OK: true, MissingOriginals: []string{}, CorruptOriginals: []string{}}
	if err := s.DB.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&h.Database); err != nil {
		return h, err
	}
	if h.Database != "ok" {
		h.OK = false
	}
	rows, err := s.DB.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return h, err
	}
	for rows.Next() {
		h.ForeignKeyErrors++
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return h, err
	}
	if h.ForeignKeyErrors > 0 {
		h.OK = false
	}
	rows, err = s.DB.QueryContext(ctx, "SELECT DISTINCT hash FROM imports ORDER BY hash")
	if err != nil {
		return h, err
	}
	defer rows.Close()
	for rows.Next() {
		var hash string
		if err = rows.Scan(&hash); err != nil {
			return h, err
		}
		data, e := os.ReadFile(filepath.Join(s.Path, "originals", hash))
		if e != nil {
			h.MissingOriginals = append(h.MissingOriginals, hash)
			h.OK = false
		} else if model.Hash(data) != hash {
			h.CorruptOriginals = append(h.CorruptOriginals, hash)
			h.OK = false
		}
	}
	return h, rows.Err()
}

// Backup uses a consistent SQLite snapshot, then copies precisely its immutable originals.
func (s *Store) Backup(ctx context.Context, destination string) error {
	if _, e := os.Stat(destination); e == nil {
		return errors.New("backup destination already exists")
	}
	temp, err := os.MkdirTemp("", "cav-backup-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	snapshot := filepath.Join(temp, "archive.sqlite")
	// VACUUM INTO writes only the new snapshot, but query_only also forbids that
	// destination write. Use a separate source connection whose file is opened
	// mode=ro, retaining the filesystem-level protection of the source archive.
	u := url.URL{Scheme: "file", Path: filepath.Join(s.Path, "archive.sqlite")}
	q := u.Query()
	q.Set("mode", "ro")
	q.Add("_pragma", "busy_timeout(10000)")
	u.RawQuery = q.Encode()
	sourceDB, err := sql.Open("sqlite", u.String())
	if err != nil {
		return err
	}
	defer sourceDB.Close()
	if _, err = sourceDB.ExecContext(ctx, "VACUUM INTO ?", snapshot); err != nil {
		return fmt.Errorf("snapshot: %w", err)
	}
	snap, err := Open(temp, true)
	if err != nil {
		return err
	}
	defer snap.Close()
	rows, err := snap.DB.QueryContext(ctx, "SELECT DISTINCT hash FROM imports ORDER BY hash")
	if err != nil {
		return err
	}
	hashes := []string{}
	for rows.Next() {
		var hash string
		if err = rows.Scan(&hash); err != nil {
			rows.Close()
			return err
		}
		hashes = append(hashes, hash)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	file, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	success := false
	defer func() {
		file.Close()
		if !success {
			os.Remove(destination)
		}
	}()
	z := zip.NewWriter(file)
	add := func(name, path string) error {
		if e := ctx.Err(); e != nil {
			return e
		}
		source, e := os.Open(path)
		if e != nil {
			return e
		}
		defer source.Close()
		out, e := z.Create(name)
		if e != nil {
			return e
		}
		_, e = io.Copy(out, source)
		return e
	}
	if err = add("archive.sqlite", snapshot); err != nil {
		return err
	}
	if err = add("manifest.json", filepath.Join(s.Path, "manifest.json")); err != nil {
		return err
	}
	if _, e := os.Stat(filepath.Join(s.Path, "config.json")); e == nil {
		if err = add("config.json", filepath.Join(s.Path, "config.json")); err != nil {
			return err
		}
	}
	for _, hash := range hashes {
		data, e := os.ReadFile(filepath.Join(s.Path, "originals", hash))
		if e != nil {
			return e
		}
		if model.Hash(data) != hash {
			return errors.New("backup refused: original hash mismatch")
		}
		w, e := z.Create("originals/" + hash)
		if e != nil {
			return e
		}
		if _, e = w.Write(data); e != nil {
			return e
		}
	}
	if err = z.Close(); err != nil {
		return err
	}
	if err = file.Sync(); err != nil {
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	success = true
	return nil
}

var originalName = regexp.MustCompile(`^originals/[0-9a-f]{64}$`)

func Restore(ctx context.Context, backup, destination string) error {
	if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) {
		return errors.New("restore requires a destination that does not exist")
	}
	zr, err := zip.OpenReader(backup)
	if err != nil {
		return err
	}
	defer zr.Close()
	seen := map[string]bool{}
	var total uint64
	for _, f := range zr.File {
		if f.Name != "archive.sqlite" && f.Name != "manifest.json" && f.Name != "config.json" && !originalName.MatchString(f.Name) {
			return fmt.Errorf("unexpected backup entry %q", f.Name)
		}
		if f.Mode()&os.ModeSymlink != 0 || seen[f.Name] {
			return errors.New("duplicate or symlink backup entry")
		}
		seen[f.Name] = true
		if f.UncompressedSize64 > 4<<30 {
			return errors.New("backup entry exceeds 4 GiB restore limit")
		}
		total += f.UncompressedSize64
		if total > 8<<30 {
			return errors.New("backup exceeds 8 GiB restore limit")
		}
	}
	if !seen["archive.sqlite"] || !seen["manifest.json"] {
		return errors.New("incomplete backup")
	}
	if err = os.Mkdir(destination, 0700); err != nil {
		return err
	}
	success := false
	defer func() {
		if !success {
			os.RemoveAll(destination)
		}
	}()
	for _, f := range zr.File {
		if err = ctx.Err(); err != nil {
			return err
		}
		path := filepath.Join(destination, filepath.FromSlash(f.Name))
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		in, e := f.Open()
		if e != nil {
			return e
		}
		out, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			in.Close()
			return e
		}
		n, e := io.Copy(out, io.LimitReader(in, int64(f.UncompressedSize64)+1))
		in.Close()
		ce := out.Close()
		if e != nil {
			return e
		}
		if ce != nil {
			return ce
		}
		if uint64(n) != f.UncompressedSize64 {
			return errors.New("backup entry size mismatch")
		}
	}
	store, err := Open(destination, true)
	if err != nil {
		return err
	}
	health, err := store.Doctor(ctx)
	store.Close()
	if err != nil {
		return err
	}
	if !health.OK {
		return errors.New("restored backup failed integrity checks")
	}
	success = true
	return nil
}

func GraphMermaid(edges []model.GraphEdge) string {
	out := "flowchart TD\n"
	nodes := map[string]string{}
	for _, e := range edges {
		for _, name := range []string{e.From, e.To} {
			if _, ok := nodes[name]; !ok {
				id := fmt.Sprintf("n%d", len(nodes))
				nodes[name] = id
				label := strings.NewReplacer("\"", "'", "[", "(", "]", ")", "\n", " ", "\r", " ", "<", "", ">", "").Replace(name)
				out += fmt.Sprintf("    %s[\"%s\"]\n", id, label)
			}
		}
	}
	for _, e := range edges {
		label := strings.NewReplacer("\"", "'", "|", "/", "\n", " ", "\r", " ", "<", "", ">", "").Replace(e.Relation)
		out += fmt.Sprintf("    %s -->|\"%s\"| %s\n", nodes[e.From], label, nodes[e.To])
	}
	return out
}
