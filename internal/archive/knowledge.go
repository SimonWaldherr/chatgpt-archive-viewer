package archive

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/SimonWaldherr/chatgpt-archive-viewer/internal/model"
)

type Project struct {
	Name          string `json:"name"`
	Description   string `json:"description"`
	CreatedAt     string `json:"created_at"`
	Conversations int    `json:"conversations"`
}

func (s *Store) CreateProject(ctx context.Context, name, description string) error {
	if err := s.writable(); err != nil {
		return err
	}
	if strings.TrimSpace(name) == "" {
		return errors.New("project name is required")
	}
	_, err := s.DB.ExecContext(ctx, "INSERT INTO projects VALUES(?,?,?)", name, description, now())
	return err
}
func (s *Store) Projects(ctx context.Context) ([]Project, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT p.name,p.description,p.created_at,(SELECT count(*) FROM conversations c WHERE c.project=p.name) FROM projects p ORDER BY p.name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Project{}
	for rows.Next() {
		var p Project
		if err = rows.Scan(&p.Name, &p.Description, &p.CreatedAt, &p.Conversations); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
func (s *Store) AssignProject(ctx context.Context, id, project string) error {
	if err := s.writable(); err != nil {
		return err
	}
	var exists int
	if err := s.DB.QueryRowContext(ctx, "SELECT count(*) FROM projects WHERE name=?", project).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return errors.New("project does not exist")
	}
	r, err := s.DB.ExecContext(ctx, "UPDATE conversations SET project=? WHERE id=?", project, id)
	if err != nil {
		return err
	}
	n, _ := r.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
func (s *Store) Tag(ctx context.Context, id, tag string, remove bool) error {
	if err := s.writable(); err != nil {
		return err
	}
	if strings.TrimSpace(tag) == "" {
		return errors.New("tag is required")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var raw string
	if err = tx.QueryRowContext(ctx, "SELECT tags FROM conversations WHERE id=?", id).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	var tags []string
	if err = json.Unmarshal([]byte(raw), &tags); err != nil {
		return err
	}
	set := map[string]bool{}
	for _, t := range tags {
		set[t] = true
	}
	if remove {
		delete(set, tag)
	} else {
		set[tag] = true
	}
	tags = []string{}
	for t := range set {
		tags = append(tags, t)
	}
	sort.Strings(tags)
	if _, err = tx.ExecContext(ctx, "UPDATE conversations SET tags=? WHERE id=?", encoded(tags), id); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) AddMemory(ctx context.Context, m model.Memory) (model.Memory, error) {
	if err := s.writable(); err != nil {
		return m, err
	}
	allowed := map[string]bool{"decision": true, "requirement": true, "idea": true, "procedure": true, "concept": true, "question": true, "note": true}
	if !allowed[m.Kind] {
		return m, errors.New("memory kind must be decision, requirement, idea, procedure, concept, question or note")
	}
	if strings.TrimSpace(m.Title) == "" || strings.TrimSpace(m.Text) == "" {
		return m, errors.New("memory title and text are required")
	}
	if len(m.Sources) == 0 {
		return m, errors.New("at least one source message is required")
	}
	for i, ref := range m.Sources {
		msg, err := s.GetMessage(ctx, ref.MessageID)
		if err != nil {
			return m, fmt.Errorf("memory source: %w", err)
		}
		conv, err := s.GetConversation(ctx, msg.ConversationID)
		if err != nil {
			return m, err
		}
		m.Sources[i] = model.SourceReference{URI: "cav://messages/" + msg.ID, ConversationID: msg.ConversationID, MessageID: msg.ID, ContentHash: msg.ContentHash, Provider: conv.Source, Start: 0, End: len([]rune(msg.Text))}
	}
	m.CreatedAt = now()
	m.UpdatedAt = m.CreatedAt
	m.Status = "proposed"
	m.ID = model.StableID("mem", m.Kind, m.Title, m.Text, encoded(m.Sources), m.Project)
	_, err := s.DB.ExecContext(ctx, "INSERT INTO memories VALUES(?,?,?,?,?,?,?,?,?)", m.ID, m.Kind, m.Title, m.Text, m.Status, m.Project, encoded(m.Sources), m.CreatedAt, m.UpdatedAt)
	return m, err
}
func memoryRow(scan func(...any) error) (model.Memory, error) {
	var m model.Memory
	var sources string
	err := scan(&m.ID, &m.Kind, &m.Title, &m.Text, &m.Status, &m.Project, &sources, &m.CreatedAt, &m.UpdatedAt)
	if err != nil {
		return m, err
	}
	return m, json.Unmarshal([]byte(sources), &m.Sources)
}
func (s *Store) GetMemory(ctx context.Context, id string) (model.Memory, error) {
	m, e := memoryRow(s.DB.QueryRowContext(ctx, "SELECT * FROM memories WHERE id=?", id).Scan)
	if errors.Is(e, sql.ErrNoRows) {
		e = ErrNotFound
	}
	return m, e
}
func (s *Store) Memories(ctx context.Context, kind, project string) ([]model.Memory, error) {
	rows, e := s.DB.QueryContext(ctx, "SELECT * FROM memories WHERE (?='' OR kind=?) AND (?='' OR project=?) ORDER BY created_at,id", kind, kind, project, project)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []model.Memory{}
	for rows.Next() {
		m, e := memoryRow(rows.Scan)
		if e != nil {
			return nil, e
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
func (s *Store) SetMemoryStatus(ctx context.Context, id, status string) error {
	if e := s.writable(); e != nil {
		return e
	}
	if status != "verified" && status != "invalidated" && status != "proposed" {
		return errors.New("invalid memory status")
	}
	r, e := s.DB.ExecContext(ctx, "UPDATE memories SET status=?,updated_at=? WHERE id=?", status, now(), id)
	if e != nil {
		return e
	}
	n, _ := r.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
func (s *Store) AddEdge(ctx context.Context, e model.GraphEdge) (model.GraphEdge, error) {
	if err := s.writable(); err != nil {
		return e, err
	}
	if e.From == "" || e.To == "" || e.Relation == "" {
		return e, errors.New("edge from, to and relation are required")
	}
	if _, err := s.GetMessage(ctx, e.SourceMessageID); err != nil {
		return e, fmt.Errorf("edge source: %w", err)
	}
	e.ID = model.StableID("edge", e.From, e.To, e.Relation, e.SourceMessageID)
	_, err := s.DB.ExecContext(ctx, "INSERT OR IGNORE INTO edges VALUES(?,?,?,?,?)", e.ID, e.From, e.To, e.Relation, e.SourceMessageID)
	return e, err
}
func (s *Store) Edges(ctx context.Context, node string) ([]model.GraphEdge, error) {
	rows, e := s.DB.QueryContext(ctx, "SELECT * FROM edges WHERE (?='' OR from_id=? OR to_id=?) ORDER BY id", node, node, node)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []model.GraphEdge{}
	for rows.Next() {
		var edge model.GraphEdge
		if e = rows.Scan(&edge.ID, &edge.From, &edge.To, &edge.Relation, &edge.SourceMessageID); e != nil {
			return nil, e
		}
		out = append(out, edge)
	}
	return out, rows.Err()
}
func (s *Store) GraphPath(ctx context.Context, from, to string) ([]model.GraphEdge, error) {
	edges, e := s.Edges(ctx, "")
	if e != nil {
		return nil, e
	}
	type visit struct {
		node string
		path []model.GraphEdge
	}
	queue := []visit{{from, []model.GraphEdge{}}}
	seen := map[string]bool{from: true}
	for len(queue) > 0 {
		v := queue[0]
		queue = queue[1:]
		if v.node == to {
			return v.path, nil
		}
		for _, e := range edges {
			next := ""
			if e.From == v.node {
				next = e.To
			} else if e.To == v.node {
				next = e.From
			}
			if next != "" && !seen[next] {
				seen[next] = true
				p := append(append([]model.GraphEdge{}, v.path...), e)
				queue = append(queue, visit{next, p})
			}
		}
	}
	return []model.GraphEdge{}, nil
}

type Health struct {
	OK               bool     `json:"ok"`
	Database         string   `json:"database"`
	MissingOriginals []string `json:"missing_originals"`
	CorruptOriginals []string `json:"corrupt_originals"`
	ForeignKeyErrors int      `json:"foreign_key_errors"`
}
