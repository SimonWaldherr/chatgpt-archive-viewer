// Package model defines the versioned interchange contract shared by all clients.
package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
)

const SchemaVersion = "1.0"
const Version = "4.0.0-alpha.1"

// StableID namespaces provider identifiers without exposing them as file paths.
func StableID(kind string, parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return kind + "_" + hex.EncodeToString(sum[:16])
}
func Hash(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }

type ContentBlock struct {
	Type      string `json:"type"`
	Text      string `json:"text,omitempty"`
	Name      string `json:"name,omitempty"`
	Reference string `json:"reference,omitempty"`
	MIME      string `json:"mime,omitempty"`
}
type Conversation struct {
	ID           string          `json:"id"`
	ExternalID   string          `json:"external_id"`
	Source       string          `json:"source"`
	Title        string          `json:"title"`
	CreatedAt    string          `json:"created_at,omitempty"`
	UpdatedAt    string          `json:"updated_at,omitempty"`
	ActiveNodeID string          `json:"active_node_id,omitempty"`
	Archived     bool            `json:"archived"`
	Project      string          `json:"project,omitempty"`
	Tags         []string        `json:"tags"`
	Metadata     json.RawMessage `json:"metadata,omitempty"`
	Messages     []Message       `json:"messages,omitempty"`
}
type Message struct {
	ID             string          `json:"id"`
	ConversationID string          `json:"conversation_id"`
	ExternalID     string          `json:"external_id,omitempty"`
	ParentID       string          `json:"parent_id,omitempty"`
	Role           string          `json:"role"`
	Text           string          `json:"text"`
	Blocks         []ContentBlock  `json:"blocks,omitempty"`
	CreatedAt      string          `json:"created_at,omitempty"`
	Model          string          `json:"model,omitempty"`
	Active         bool            `json:"active"`
	Ordinal        int             `json:"ordinal"`
	ContentHash    string          `json:"content_hash"`
	Metadata       json.RawMessage `json:"metadata,omitempty"`
}
type ImportBundle struct {
	Source        string
	Name          string
	Raw           []byte
	Conversations []Conversation
	Warnings      []string
}
type ImportOptions struct {
	DryRun  bool
	Project string
}
type ImportReport struct {
	SchemaVersion string   `json:"schema_version"`
	ImportID      string   `json:"import_id"`
	Source        string   `json:"source"`
	Conversations int      `json:"conversations"`
	Messages      int      `json:"messages"`
	Added         int      `json:"added"`
	Updated       int      `json:"updated"`
	Unchanged     int      `json:"unchanged"`
	DryRun        bool     `json:"dry_run"`
	Warnings      []string `json:"warnings"`
}
type SearchOptions struct {
	Query   string `json:"query"`
	Mode    string `json:"mode,omitempty"`
	Limit   int    `json:"limit,omitempty"`
	Offset  int    `json:"offset,omitempty"`
	Branch  string `json:"branch,omitempty"`
	Project string `json:"project,omitempty"`
	Role    string `json:"role,omitempty"`
	Source  string `json:"source,omitempty"`
}
type SourceReference struct {
	URI            string `json:"uri"`
	ConversationID string `json:"conversation_id"`
	MessageID      string `json:"message_id"`
	ContentHash    string `json:"content_hash"`
	Provider       string `json:"provider"`
	OriginalURL    string `json:"original_url,omitempty"`
	Start          int    `json:"start"`
	End            int    `json:"end"`
}
type Scores struct {
	BM25         float64 `json:"bm25,omitempty"`
	Cosine       float64 `json:"cosine,omitempty"`
	LexicalRank  int     `json:"lexical_rank,omitempty"`
	SemanticRank int     `json:"semantic_rank,omitempty"`
	Fusion       float64 `json:"fusion,omitempty"`
}
type SearchResult struct {
	ID             string          `json:"id"`
	ConversationID string          `json:"conversation_id"`
	MessageID      string          `json:"message_id"`
	Title          string          `json:"title"`
	Role           string          `json:"role"`
	Text           string          `json:"text"`
	Snippet        string          `json:"snippet"`
	CreatedAt      string          `json:"created_at,omitempty"`
	Active         bool            `json:"active"`
	Rank           int             `json:"rank"`
	Scores         Scores          `json:"scores"`
	Source         SourceReference `json:"source"`
}
type SearchResponse struct {
	SchemaVersion string         `json:"schema_version"`
	Query         string         `json:"query"`
	Mode          string         `json:"mode"`
	Total         int            `json:"total"`
	Offset        int            `json:"offset"`
	NextOffset    *int           `json:"next_offset,omitempty"`
	Results       []SearchResult `json:"results"`
	Warnings      []string       `json:"warnings"`
}
type Embedding struct {
	ChunkID     string    `json:"chunk_id"`
	ContentHash string    `json:"content_hash"`
	Model       string    `json:"model"`
	Vector      []float32 `json:"vector"`
}
type Chunk struct {
	ID             string `json:"id"`
	MessageID      string `json:"message_id"`
	ConversationID string `json:"conversation_id"`
	Text           string `json:"text"`
	ContentHash    string `json:"content_hash"`
	Start          int    `json:"start"`
	End            int    `json:"end"`
}
type Stats struct {
	SchemaVersion string `json:"schema_version"`
	Conversations int    `json:"conversations"`
	Messages      int    `json:"messages"`
	Chunks        int    `json:"chunks"`
	Imports       int    `json:"imports"`
	Revisions     int    `json:"revisions"`
	Embeddings    int    `json:"embeddings"`
	Memories      int    `json:"memories"`
}
type Memory struct {
	ID        string            `json:"id"`
	Kind      string            `json:"kind"`
	Title     string            `json:"title"`
	Text      string            `json:"text"`
	Status    string            `json:"status"`
	Project   string            `json:"project,omitempty"`
	Sources   []SourceReference `json:"sources"`
	CreatedAt string            `json:"created_at"`
	UpdatedAt string            `json:"updated_at"`
}
type GraphEdge struct {
	ID              string `json:"id"`
	From            string `json:"from"`
	To              string `json:"to"`
	Relation        string `json:"relation"`
	SourceMessageID string `json:"source_message_id"`
}
type ContextOptions struct {
	Search    SearchOptions `json:"search"`
	MaxTokens int           `json:"max_tokens"`
	Neighbors int           `json:"neighbors"`
}
type ContextItem struct {
	Label  string          `json:"label"`
	Title  string          `json:"title"`
	Role   string          `json:"role"`
	Text   string          `json:"text"`
	Source SourceReference `json:"source"`
}
type ContextPack struct {
	SchemaVersion   string        `json:"schema_version"`
	Query           string        `json:"query"`
	EstimatedTokens int           `json:"estimated_tokens"`
	MaxTokens       int           `json:"max_tokens"`
	Tokenizer       string        `json:"tokenizer"`
	Items           []ContextItem `json:"items"`
	Markdown        string        `json:"markdown"`
	Warnings        []string      `json:"warnings"`
}
