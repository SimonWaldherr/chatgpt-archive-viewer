package archive

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/SimonWaldherr/chatgpt-archive-viewer/internal/model"
)

type query struct {
	groups  [][]string
	exclude []string
	fields  map[string][]string
}

var fields = map[string]bool{"title": true, "from": true, "role": true, "source": true, "project": true, "tag": true, "model": true, "has": true, "lang": true, "is": true, "messages": true, "created": true, "updated": true, "after": true, "before": true, "branch": true}

type queryToken struct {
	text    string
	quoted  bool
	literal bool // A leading quote makes even a filter-like token ordinary text.
}

// Tokens retain quoted spaces and distinguish quoted data from operators.
// Quotes never reach SQL as syntax.
func tokens(input string) ([]queryToken, error) {
	out := []queryToken{}
	var b strings.Builder
	quote := false
	escape := false
	quoted, literal := false, false
	flush := func() {
		if b.Len() > 0 {
			out = append(out, queryToken{text: b.String(), quoted: quoted, literal: literal})
			b.Reset()
		}
		quoted, literal = false, false
	}
	for _, r := range input {
		if escape {
			b.WriteRune(r)
			escape = false
			continue
		}
		if quote && r == '\\' {
			escape = true
			continue
		}
		if r == '"' {
			if !quote && b.Len() == 0 {
				literal = true
			}
			quoted = true
			quote = !quote
			continue
		}
		if !quote && unicode.IsSpace(r) {
			flush()
			continue
		}
		b.WriteRune(r)
	}
	if quote || escape {
		return nil, errors.New("unterminated quoted phrase")
	}
	flush()
	return out, nil
}
func parseQuery(input string) (query, error) {
	q := query{fields: map[string][]string{}}
	ts, err := tokens(input)
	if err != nil {
		return q, err
	}
	orPending := false
	for _, token := range ts {
		t := token.text
		if !token.quoted && strings.EqualFold(t, "AND") {
			continue
		}
		if !token.quoted && strings.EqualFold(t, "OR") {
			if len(q.groups) == 0 || orPending {
				return q, errors.New("OR needs a free-text term on both sides")
			}
			orPending = true
			continue
		}
		field, v, has := strings.Cut(t, ":")
		field = strings.ToLower(field)
		if !token.literal && has && fields[field] {
			if orPending {
				return q, errors.New("OR is supported between free-text terms, not filters")
			}
			if v == "" {
				return q, fmt.Errorf("empty %s filter", field)
			}
			q.fields[field] = append(q.fields[field], v)
			continue
		}
		if !token.literal && strings.HasPrefix(t, "-") && len(t) > 1 {
			if orPending {
				return q, errors.New("OR cannot be followed by an exclusion")
			}
			q.exclude = append(q.exclude, t[1:])
			continue
		}
		group := []string{t}
		// Retain slash-OR for unquoted terms; quoted paths remain token phrases.
		if !token.quoted && strings.Contains(t, "/") && !strings.Contains(t, ":") {
			group = nil
			for _, s := range strings.Split(t, "/") {
				if s != "" {
					group = append(group, s)
				}
			}
		}
		if len(group) == 0 {
			return q, errors.New("empty OR group")
		}
		if orPending {
			q.groups[len(q.groups)-1] = append(q.groups[len(q.groups)-1], group...)
			orPending = false
		} else {
			q.groups = append(q.groups, group)
		}
	}
	if orPending {
		return q, errors.New("OR needs a following term")
	}
	return q, nil
}
func SemanticQuery(input string) (string, error) {
	q, e := parseQuery(input)
	if e != nil {
		return "", e
	}
	out := []string{}
	for _, g := range q.groups {
		out = append(out, g...)
	}
	return strings.Join(out, " "), nil
}
func ftsQuote(s string) string {
	// Prefix queries remain opt-in with a final star; everything else is literal.
	prefix := strings.HasSuffix(s, "*") && len(s) > 1
	if prefix {
		s = strings.TrimSuffix(s, "*")
	}
	out := "\"" + strings.ReplaceAll(s, "\"", "\"\"") + "\""
	if prefix {
		out += "*"
	}
	return out
}
func (q query) expression() string {
	groups := []string{}
	for _, g := range q.groups {
		v := []string{}
		for _, t := range g {
			v = append(v, ftsQuote(t))
		}
		groups = append(groups, "("+strings.Join(v, " OR ")+")")
	}
	return strings.Join(groups, " AND ")
}
func period(value string) (string, string, error) {
	var layout string
	switch len(value) {
	case 4:
		layout = "2006"
	case 7:
		layout = "2006-01"
	case 10:
		layout = "2006-01-02"
	default:
		return "", "", errors.New("dates must be YYYY, YYYY-MM or YYYY-MM-DD")
	}
	t, e := time.Parse(layout, value)
	if e != nil {
		return "", "", e
	}
	var end time.Time
	switch len(value) {
	case 4:
		end = t.AddDate(1, 0, 0)
	case 7:
		end = t.AddDate(0, 1, 0)
	default:
		end = t.AddDate(0, 0, 1)
	}
	return t.Format(time.RFC3339), end.Format(time.RFC3339), nil
}

var messageComparison = regexp.MustCompile(`^(<=|>=|<|>|=)?([0-9]+)$`)
var messageRange = regexp.MustCompile(`^([0-9]+)\.\.([0-9]+)$`)

func conditions(opts model.SearchOptions, q query) (string, []any, error) {
	clauses := []string{"1=1"}
	args := []any{}
	add := func(s string, v ...any) { clauses = append(clauses, s); args = append(args, v...) }
	branch := opts.Branch
	if branch == "" {
		branch = "active"
	}
	for _, v := range q.fields["branch"] {
		branch = v
	}
	if branch != "all" && branch != "active" {
		return "", nil, errors.New("branch must be active or all")
	}
	if branch == "active" {
		add("m.active=1")
	}
	for key, val := range map[string]string{"project": opts.Project, "from": opts.Role, "source": opts.Source} {
		if val != "" {
			q.fields[key] = append(q.fields[key], val)
		}
	}
	// Iterate a fixed list to keep query plans and output reproducible.
	for _, field := range []string{"title", "from", "role", "source", "project", "tag", "model", "has", "lang", "is", "messages", "created", "updated", "after", "before"} {
		for _, v := range q.fields[field] {
			switch field {
			case "title":
				add("instr(lower(c.title),lower(?))>0", v)
			case "from", "role":
				if strings.EqualFold(v, "chatgpt") {
					v = "assistant"
				}
				add("m.role=?", strings.ToLower(v))
			case "source":
				add("c.source=?", strings.ToLower(v))
			case "project":
				add("c.project=?", v)
			case "tag":
				add("EXISTS(SELECT 1 FROM json_each(c.tags) WHERE value=?)", v)
			case "model":
				add("instr(lower(m.model),lower(?))>0", v)
			case "lang":
				add("instr(lower(m.text),lower(?))>0", "```"+v)
			case "has":
				switch v {
				case "code":
					add("(instr(m.text,'```')>0 OR EXISTS(SELECT 1 FROM json_each(m.json,'$.blocks') WHERE json_extract(value,'$.type')='code'))")
				case "image", "audio", "attachment":
					if v == "attachment" {
						add("EXISTS(SELECT 1 FROM json_each(m.json,'$.blocks') WHERE json_extract(value,'$.type') IN ('attachment','image','audio','image_asset_pointer','audio_asset_pointer','file'))")
					} else {
						add("EXISTS(SELECT 1 FROM json_each(m.json,'$.blocks') WHERE json_extract(value,'$.type') IN (?,?))", v, v+"_asset_pointer")
					}
				case "formula":
					add("(instr(m.text,'$$')>0 OR instr(m.text,'\\[')>0)")
				case "mermaid":
					add("instr(m.text,'```mermaid')>0")
				default:
					return "", nil, fmt.Errorf("unsupported has: value %q", v)
				}
			case "is":
				switch v {
				case "archived":
					add("c.archived=1")
				case "active", "unarchived":
					add("c.archived=0")
				default:
					return "", nil, fmt.Errorf("unsupported is: value %q", v)
				}
			case "messages":
				if r := messageRange.FindStringSubmatch(v); r != nil {
					lo, _ := strconv.Atoi(r[1])
					hi, _ := strconv.Atoi(r[2])
					if hi < lo {
						return "", nil, errors.New("message count range is reversed")
					}
					add("(SELECT count(*) FROM messages x WHERE x.conversation_id=c.id AND x.text<>'') BETWEEN ? AND ?", lo, hi)
				} else if r := messageComparison.FindStringSubmatch(v); r != nil {
					op := r[1]
					if op == "" {
						op = "="
					}
					n, e := strconv.Atoi(r[2])
					if e != nil {
						return "", nil, e
					}
					add("(SELECT count(*) FROM messages x WHERE x.conversation_id=c.id AND x.text<>'') "+op+" ?", n)
				} else {
					return "", nil, errors.New("invalid messages: comparison")
				}
			case "created", "updated", "after", "before":
				start, end, e := period(v)
				if e != nil {
					return "", nil, fmt.Errorf("invalid %s filter: %w", field, e)
				}
				switch field {
				case "created":
					add("julianday(c.created_at)>=julianday(?) AND julianday(c.created_at)<julianday(?)", start, end)
				case "updated":
					add("julianday(c.updated_at)>=julianday(?) AND julianday(c.updated_at)<julianday(?)", start, end)
				case "after":
					add("julianday(m.created_at)>=julianday(?)", start)
				case "before":
					add("julianday(m.created_at)<julianday(?)", start)
				}
			}
		}
	}
	for _, term := range q.exclude {
		add("m.id NOT IN (SELECT xc.message_id FROM chunk_fts JOIN chunks xc ON xc.rowid=chunk_fts.rowid WHERE chunk_fts MATCH ?)", ftsQuote(term))
	}
	return strings.Join(clauses, " AND "), args, nil
}

const resultColumns = `ch.id,m.conversation_id,m.id,c.title,m.role,ch.text,m.created_at,m.active,c.source,m.content_hash,ch.start,ch.end,c.json`
const resultFrom = ` FROM chunks ch JOIN messages m ON m.id=ch.message_id JOIN conversations c ON c.id=m.conversation_id `

func scanResult(rows *sql.Rows, withRank bool) (model.SearchResult, error) {
	var r model.SearchResult
	var provider, hash, cjson string
	var start, end int
	vals := []any{&r.ID, &r.ConversationID, &r.MessageID, &r.Title, &r.Role, &r.Text, &r.CreatedAt, &r.Active, &provider, &hash, &start, &end, &cjson}
	if withRank {
		vals = append(vals, &r.Scores.BM25, &r.Snippet)
	}
	if err := rows.Scan(vals...); err != nil {
		return r, err
	}
	r.Source = model.SourceReference{URI: "cav://messages/" + r.MessageID, ConversationID: r.ConversationID, MessageID: r.MessageID, ContentHash: hash, Provider: provider, Start: start, End: end}
	if provider == "chatgpt" {
		var c model.Conversation
		_ = json.Unmarshal([]byte(cjson), &c)
		if c.ExternalID != "" {
			r.Source.OriginalURL = "https://chatgpt.com/c/" + url.PathEscape(c.ExternalID)
		}
	}
	if !withRank {
		r.Snippet = short(r.Text, 260)
	}
	return r, nil
}
func short(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

func (s *Store) LexicalSearch(ctx context.Context, opts model.SearchOptions) (model.SearchResponse, error) {
	r := model.SearchResponse{SchemaVersion: model.SchemaVersion, Query: opts.Query, Mode: "lexical", Offset: opts.Offset, Results: []model.SearchResult{}, Warnings: []string{}}
	if opts.Limit == 0 {
		opts.Limit = 20
	}
	if opts.Limit < 1 || opts.Limit > 1000 || opts.Offset < 0 {
		return r, errors.New("limit must be 1..1000 and offset must be nonnegative")
	}
	q, e := parseQuery(opts.Query)
	if e != nil {
		return r, e
	}
	where, args, e := conditions(opts, q)
	if e != nil {
		return r, e
	}
	from := resultFrom
	expr := q.expression()
	rank := ""
	order := "m.created_at DESC,ch.id"
	if expr != "" {
		from += " JOIN chunk_fts ON chunk_fts.rowid=ch.rowid "
		where = "chunk_fts MATCH ? AND " + where
		args = append([]any{expr}, args...)
		rank = ",bm25(chunk_fts,3.0,1.0),snippet(chunk_fts,1,'[',']',' … ',48)"
		order = "bm25(chunk_fts,3.0,1.0),ch.id"
	}
	if e = s.DB.QueryRowContext(ctx, "SELECT count(*)"+from+" WHERE "+where, args...).Scan(&r.Total); e != nil {
		return r, fmt.Errorf("search: %w", e)
	}
	queryArgs := append(append([]any{}, args...), opts.Limit, opts.Offset)
	rows, e := s.DB.QueryContext(ctx, "SELECT "+resultColumns+rank+from+" WHERE "+where+" ORDER BY "+order+" LIMIT ? OFFSET ?", queryArgs...)
	if e != nil {
		return r, e
	}
	defer rows.Close()
	for rows.Next() {
		item, e := scanResult(rows, expr != "")
		if e != nil {
			return r, e
		}
		item.Rank = opts.Offset + len(r.Results) + 1
		item.Scores.LexicalRank = item.Rank
		r.Results = append(r.Results, item)
	}
	if next := opts.Offset + len(r.Results); next < r.Total {
		r.NextOffset = &next
	}
	return r, rows.Err()
}
func (s *Store) SearchCandidates(ctx context.Context, opts model.SearchOptions) ([]model.SearchResult, error) {
	q, e := parseQuery(opts.Query)
	if e != nil {
		return nil, e
	}
	where, args, e := conditions(opts, q)
	if e != nil {
		return nil, e
	}
	rows, e := s.DB.QueryContext(ctx, "SELECT "+resultColumns+resultFrom+" WHERE "+where+" ORDER BY ch.id", args...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []model.SearchResult{}
	for rows.Next() {
		r, e := scanResult(rows, false)
		if e != nil {
			return nil, e
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
