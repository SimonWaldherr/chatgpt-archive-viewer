package ai

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"

	"github.com/SimonWaldherr/chatgpt-archive-viewer/internal/archive"
	"github.com/SimonWaldherr/chatgpt-archive-viewer/internal/model"
)

type Engine struct {
	Store  *archive.Store
	Config Config
}

type BuildReport struct {
	SchemaVersion string   `json:"schema_version"`
	ModelKey      string   `json:"model_key"`
	TotalChunks   int      `json:"total_chunks"`
	Generated     int      `json:"generated"`
	Skipped       int      `json:"skipped"`
	Dimension     int      `json:"dimension"`
	Warnings      []string `json:"warnings"`
}

// BuildEmbeddings commits incremental builds in small batches, allowing a
// cancelled job to resume by comparing original chunk hashes. Forced rebuilds
// commit atomically only after every vector is generated, so a retagged model
// cannot leave an index mixing different weights, even at equal dimensions.
// It never downloads a model: the model must exist on the configured server.
func (e *Engine) BuildEmbeddings(ctx context.Context, force bool) (BuildReport, error) {
	key, err := e.Config.ModelKey()
	report := BuildReport{SchemaVersion: model.SchemaVersion, ModelKey: key, Warnings: []string{}}
	if err != nil {
		return report, err
	}
	if e.Store.ReadOnly {
		return report, archive.ErrReadOnly
	}
	if e.Config.Offline {
		return report, errors.New("offline mode prohibits embedding generation")
	}
	chunks, err := e.Store.Chunks(ctx)
	if err != nil {
		return report, err
	}
	report.TotalChunks = len(chunks)
	cache := make(map[string]model.Embedding)
	if !force {
		existing, err := e.Store.Embeddings(ctx, key)
		if err != nil {
			return report, err
		}
		for _, item := range existing {
			cache[item.ChunkID] = item
		}
	} else {
		report.Warnings = append(report.Warnings, "Forced rebuilds commit atomically after all vectors are generated; cancellation or failure leaves the existing embedding index unchanged.")
	}
	pending := make([]model.Chunk, 0)
	for _, chunk := range chunks {
		if cached, ok := cache[chunk.ID]; ok && cached.ContentHash == chunk.ContentHash {
			if err := validateVector(cached.Vector); err != nil {
				return report, fmt.Errorf("invalid cached embedding for %s; rebuild with --force: %w", chunk.ID, err)
			}
			if report.Dimension != 0 && len(cached.Vector) != report.Dimension {
				return report, errors.New("mixed cached embedding dimensions; rebuild with --force")
			}
			report.Dimension = len(cached.Vector)
			report.Skipped++
		} else {
			pending = append(pending, chunk)
		}
	}
	const batchSize = 16
	var replacement []model.Embedding
	for start := 0; start < len(pending); start += batchSize {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		end := min(start+batchSize, len(pending))
		batch := pending[start:end]
		texts := make([]string, len(batch))
		for i, chunk := range batch {
			texts[i] = chunk.Text
		}
		vectors, err := e.Config.embed(ctx, texts)
		if err != nil {
			return report, fmt.Errorf("embedding batch after %d completed chunks: %w", report.Generated, err)
		}
		dimension := len(vectors[0])
		if report.Dimension != 0 && report.Dimension != dimension {
			return report, errors.New("model dimension changed; run cav embed build --force to rebuild the entire index")
		}
		report.Dimension = dimension
		embeddings := make([]model.Embedding, len(batch))
		for i, chunk := range batch {
			embeddings[i] = model.Embedding{ChunkID: chunk.ID, ContentHash: chunk.ContentHash, Model: key, Vector: vectors[i]}
		}
		if force {
			replacement = append(replacement, embeddings...)
		} else {
			if err := e.Store.PutEmbeddings(ctx, embeddings); err != nil {
				return report, err
			}
			report.Generated += len(batch)
		}
	}
	if force && len(replacement) > 0 {
		if err := e.Store.PutEmbeddings(ctx, replacement); err != nil {
			return report, err
		}
		report.Generated = len(replacement)
	}
	return report, nil
}

func cosine(a, b []float32) float64 {
	var dot, aa, bb float64
	for i, value := range a {
		x, y := float64(value), float64(b[i])
		dot += x * y
		aa += x * x
		bb += y * y
	}
	return max(-1, min(1, dot/math.Sqrt(aa*bb)))
}

func normalizedOptions(opts model.SearchOptions) (model.SearchOptions, error) {
	if opts.Mode == "" {
		opts.Mode = "lexical"
	}
	if opts.Mode != "lexical" && opts.Mode != "semantic" && opts.Mode != "hybrid" {
		return opts, errors.New("search mode must be lexical, semantic, or hybrid")
	}
	if opts.Limit == 0 {
		opts.Limit = 20
	}
	if opts.Limit < 1 || opts.Limit > 1000 || opts.Offset < 0 {
		return opts, errors.New("search limit must be 1..1000 and offset must be non-negative")
	}
	return opts, nil
}

func page(query, mode string, opts model.SearchOptions, results []model.SearchResult, warnings []string) model.SearchResponse {
	response := model.SearchResponse{SchemaVersion: model.SchemaVersion, Query: query, Mode: mode, Total: len(results), Offset: opts.Offset, Results: []model.SearchResult{}, Warnings: warnings}
	if response.Warnings == nil {
		response.Warnings = []string{}
	}
	start := min(opts.Offset, len(results))
	end := min(start+opts.Limit, len(results))
	for i := range results {
		results[i].Rank = i + 1
	}
	if start < end {
		response.Results = results[start:end]
	}
	if end < len(results) {
		next := end
		response.NextOffset = &next
	}
	return response
}

func (e *Engine) lexicalFallback(ctx context.Context, opts model.SearchOptions, reason string) (model.SearchResponse, error) {
	opts.Mode = "lexical"
	result, err := e.Store.LexicalSearch(ctx, opts)
	if err != nil {
		return result, err
	}
	result.Mode = "lexical"
	result.Warnings = append(result.Warnings, "Hybrid search used lexical retrieval only: "+reason)
	return result, nil
}

func (e *Engine) Search(ctx context.Context, opts model.SearchOptions) (model.SearchResponse, error) {
	opts, err := normalizedOptions(opts)
	if err != nil {
		return model.SearchResponse{}, err
	}
	if opts.Mode == "lexical" {
		return e.Store.LexicalSearch(ctx, opts)
	}
	text, err := archive.SemanticQuery(opts.Query)
	if err != nil {
		return model.SearchResponse{}, err
	}
	if text == "" {
		if opts.Mode == "hybrid" {
			return e.lexicalFallback(ctx, opts, "the query contains only filters")
		}
		return model.SearchResponse{}, errors.New("semantic search requires text in addition to filters")
	}
	key, err := e.Config.ModelKey()
	if err != nil {
		if opts.Mode == "hybrid" {
			return e.lexicalFallback(ctx, opts, err.Error())
		}
		return model.SearchResponse{}, err
	}
	if e.Config.Offline {
		if opts.Mode == "hybrid" {
			return e.lexicalFallback(ctx, opts, "offline mode disables query embeddings")
		}
		return model.SearchResponse{}, errors.New("offline mode prohibits semantic query embedding; use lexical search")
	}
	embeddings, err := e.Store.Embeddings(ctx, key)
	if err != nil {
		return model.SearchResponse{}, err
	}
	if len(embeddings) == 0 {
		if opts.Mode == "hybrid" {
			return e.lexicalFallback(ctx, opts, "no embedding index exists for this endpoint and model; run cav embed build")
		}
		return model.SearchResponse{}, errors.New("no embedding index exists for this endpoint and model; run cav embed build")
	}
	// The store applies the same branch, project, role, date and exclusion
	// predicates used by lexical retrieval before vector scoring.
	candidates, err := e.Store.SearchCandidates(ctx, opts)
	if err != nil {
		return model.SearchResponse{}, err
	}
	cache := make(map[string]model.Embedding, len(embeddings))
	for _, item := range embeddings {
		cache[item.ChunkID] = item
	}
	eligible := make([]model.SearchResult, 0, len(candidates))
	vectorCache := make(map[string][]float32)
	missing := 0
	dimension := 0
	for _, item := range candidates {
		vector, ok := cache[item.ID]
		// A matching chunk identity is insufficient after content updates.
		// Hash the exact chunk text, not the containing message.
		if !ok || vector.ContentHash != model.Hash([]byte(item.Text)) {
			missing++
			continue
		}
		if err := validateVector(vector.Vector); err != nil {
			return model.SearchResponse{}, fmt.Errorf("invalid vector for %s: %w", item.ID, err)
		}
		if dimension != 0 && dimension != len(vector.Vector) {
			return model.SearchResponse{}, errors.New("mixed embedding dimensions; rebuild using cav embed build --force")
		}
		dimension = len(vector.Vector)
		eligible = append(eligible, item)
		vectorCache[item.ID] = vector.Vector
	}
	warnings := []string{}
	if missing > 0 {
		warnings = append(warnings, fmt.Sprintf("%d eligible chunks have missing or stale embeddings; run cav embed build to include them in semantic retrieval.", missing))
	}
	if len(eligible) == 0 {
		if opts.Mode == "hybrid" {
			return e.lexicalFallback(ctx, opts, "no current embeddings match the selected filters; run cav embed build")
		}
		if len(candidates) > 0 {
			return model.SearchResponse{}, errors.New("all eligible chunks have missing or stale embeddings; run cav embed build")
		}
		return page(opts.Query, opts.Mode, opts, nil, warnings), nil
	}
	queryVectors, err := e.Config.embed(ctx, []string{text})
	if err != nil {
		return model.SearchResponse{}, err
	}
	if len(queryVectors[0]) != dimension {
		return model.SearchResponse{}, errors.New("query embedding dimension differs from the index; rebuild with cav embed build --force")
	}
	for i := range eligible {
		if err := ctx.Err(); err != nil {
			return model.SearchResponse{}, err
		}
		eligible[i].Scores = model.Scores{Cosine: cosine(queryVectors[0], vectorCache[eligible[i].ID])}
	}
	sort.Slice(eligible, func(i, j int) bool {
		if eligible[i].Scores.Cosine == eligible[j].Scores.Cosine {
			return eligible[i].ID < eligible[j].ID
		}
		return eligible[i].Scores.Cosine > eligible[j].Scores.Cosine
	})
	for i := range eligible {
		eligible[i].Scores.SemanticRank = i + 1
	}
	if opts.Mode == "semantic" {
		return page(opts.Query, "semantic", opts, eligible, warnings), nil
	}
	const candidateLimit = 1000
	lexicalOptions := opts
	lexicalOptions.Mode = "lexical"
	lexicalOptions.Offset = 0
	lexicalOptions.Limit = candidateLimit
	lexical, err := e.Store.LexicalSearch(ctx, lexicalOptions)
	if err != nil {
		return model.SearchResponse{}, err
	}
	warnings = append(warnings, lexical.Warnings...)
	if len(eligible) > candidateLimit || lexical.Total > candidateLimit {
		warnings = append(warnings, "Hybrid total counts the union of the top 1000 candidates from each retriever, not every archive match.")
	}
	eligible = eligible[:min(len(eligible), candidateLimit)]
	fused := fuse(lexical.Results, eligible)
	return page(opts.Query, "hybrid", opts, fused, warnings), nil
}

// fuse uses ranks, never adds incomparable BM25 and cosine scores. Ranking is
// deterministic for a fixed index and inference output, with ID as tie breaker.
func fuse(lexical, semantic []model.SearchResult) []model.SearchResult {
	entries := map[string]model.SearchResult{}
	for i, item := range lexical {
		item.Scores.LexicalRank = i + 1
		item.Scores.Fusion = 1 / float64(60+i+1)
		entries[item.ID] = item
	}
	for i, item := range semantic {
		entry, ok := entries[item.ID]
		if !ok {
			entry = item
			entry.Scores.Fusion = 0
		}
		entry.Scores.SemanticRank = i + 1
		entry.Scores.Cosine = item.Scores.Cosine
		entry.Scores.Fusion += 1 / float64(60+i+1)
		entries[item.ID] = entry
	}
	results := make([]model.SearchResult, 0, len(entries))
	for _, item := range entries {
		results = append(results, item)
	}
	sort.Slice(results, func(i, j int) bool {
		if results[i].Scores.Fusion == results[j].Scores.Fusion {
			return results[i].ID < results[j].ID
		}
		return results[i].Scores.Fusion > results[j].Scores.Fusion
	})
	return results
}
