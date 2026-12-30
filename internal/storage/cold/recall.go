package cold

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
)

const (
	rankDamping      = 60
	rankedCandidates = 50

	defaultIndexBatch = 32
)

type Embedder interface {
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}

type Hit struct {
	URI   string
	Title string
	Score float64
}

type Recall struct {
	db         *tier1.DB
	storageDir string
	embedder   Embedder
}

func NewRecall(db *tier1.DB, storageDir string, embedder Embedder) *Recall {
	return &Recall{db: db, storageDir: storageDir, embedder: embedder}
}

func (r *Recall) embed(ctx context.Context, texts []string) ([][]float32, error) {
	vectors, err := r.embedder.Embed(ctx, texts)
	if err != nil {
		return nil, fmt.Errorf("cold: embed: %w", err)
	}
	if len(vectors) != len(texts) {
		return nil, fmt.Errorf("cold: embed returned %d vectors for %d texts", len(vectors), len(texts))
	}
	return vectors, nil
}

func (r *Recall) Index(ctx context.Context, uris, texts []string) error {
	if r.embedder == nil || len(uris) == 0 {
		return nil
	}
	if len(uris) != len(texts) {
		return fmt.Errorf("cold: %d uris for %d texts", len(uris), len(texts))
	}
	vectors, err := r.embed(ctx, texts)
	if err != nil {
		return err
	}
	name, err := WriteVectorShard(r.storageDir, vectors)
	if err != nil {
		return err
	}
	err = r.db.Update(ctx, func(tx *sql.Tx) error {
		for row, uri := range uris {
			if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO vector_entries (uri, shard, row) VALUES (?, ?, ?)`, uri, name, row); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return errors.Join(fmt.Errorf("cold: record %s: %w", name, err), os.Remove(shardPath(r.storageDir, name)))
	}
	return nil
}

func (r *Recall) IndexUnindexed(ctx context.Context, batchSize int) (int, error) {
	if r.embedder == nil {
		return 0, nil
	}
	if batchSize <= 0 {
		batchSize = defaultIndexBatch
	}
	indexed := 0
	for {
		uris, texts, err := r.unindexed(ctx, batchSize)
		if err != nil {
			return indexed, fmt.Errorf("cold: read unindexed: %w", err)
		}
		if len(uris) == 0 {
			return indexed, nil
		}
		if err := r.Index(ctx, uris, texts); err != nil {
			return indexed, err
		}
		indexed += len(uris)
	}
}

func (r *Recall) unindexed(ctx context.Context, limit int) (uris, texts []string, err error) {
	err = r.db.View(ctx, func(tx *sql.Tx) error {
		return eachRow(ctx, tx, func(rows *sql.Rows) error {
			var uri, title, body string
			err := rows.Scan(&uri, &title, &body)
			uris = append(uris, uri)
			texts = append(texts, strings.TrimSpace(title+"\n"+body))
			return err
		}, `SELECT f.uri, f.title, f.body FROM artifacts_fts f LEFT JOIN vector_entries v ON v.uri = f.uri WHERE v.uri IS NULL ORDER BY f.uri LIMIT ?`, limit)
	})
	return uris, texts, err
}

func (r *Recall) Search(ctx context.Context, query string, limit int) ([]Hit, error) {
	match := matchAnyWord(query)
	if match == "" || limit <= 0 {
		return nil, nil
	}
	candidates := max(limit, rankedCandidates)
	byWords, err := r.rankByWords(ctx, match, candidates)
	if err != nil {
		return nil, fmt.Errorf("cold: search words: %w", err)
	}
	byVectors, err := r.rankByVectors(ctx, query, candidates)
	if err != nil {
		return nil, fmt.Errorf("cold: search vectors: %w", err)
	}
	hits := fuse(byWords, byVectors)
	hits = hits[:min(limit, len(hits))]
	if err := r.fillTitles(ctx, hits); err != nil {
		return nil, fmt.Errorf("cold: read titles: %w", err)
	}
	return hits, nil
}

func (r *Recall) fillTitles(ctx context.Context, hits []Hit) error {
	untitled := map[string]*Hit{}
	for i := range hits {
		if hits[i].Title == "" {
			untitled[hits[i].URI] = &hits[i]
		}
	}
	if len(untitled) == 0 {
		return nil
	}
	wanted, err := json.Marshal(slices.Collect(maps.Keys(untitled)))
	if err != nil {
		return err
	}
	return r.db.View(ctx, func(tx *sql.Tx) error {
		return eachRow(ctx, tx, func(rows *sql.Rows) error {
			var uri, title string
			if err := rows.Scan(&uri, &title); err != nil {
				return err
			}
			untitled[uri].Title = title
			return nil
		}, `SELECT uri, title FROM artifacts_fts WHERE uri IN (SELECT value FROM json_each(?))`, string(wanted))
	})
}

func eachRow(ctx context.Context, tx *sql.Tx, visit func(*sql.Rows) error, query string, args ...any) (err error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		if err := visit(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func matchAnyWord(query string) string {
	words := strings.Fields(query)
	for i, word := range words {
		words[i] = `"` + strings.ReplaceAll(word, `"`, `""`) + `"`
	}
	return strings.Join(words, " OR ")
}

func (r *Recall) rankByWords(ctx context.Context, match string, limit int) (hits []Hit, err error) {
	err = r.db.View(ctx, func(tx *sql.Tx) error {
		return eachRow(ctx, tx, func(rows *sql.Rows) error {
			var hit Hit
			err := rows.Scan(&hit.URI, &hit.Title)
			hits = append(hits, hit)
			return err
		}, `SELECT uri, title FROM artifacts_fts WHERE artifacts_fts MATCH ? ORDER BY bm25(artifacts_fts), uri LIMIT ?`, match, limit)
	})
	return hits, err
}

type placed struct {
	uri string
	row int
}

func (r *Recall) shards(ctx context.Context) (map[string][]placed, error) {
	shards := map[string][]placed{}
	err := r.db.View(ctx, func(tx *sql.Tx) error {
		return eachRow(ctx, tx, func(rows *sql.Rows) error {
			var shard string
			var entry placed
			if err := rows.Scan(&shard, &entry.uri, &entry.row); err != nil {
				return err
			}
			shards[shard] = append(shards[shard], entry)
			return nil
		}, `SELECT shard, uri, row FROM vector_entries`)
	})
	return shards, err
}

func (r *Recall) rankByVectors(ctx context.Context, query string, limit int) ([]Hit, error) {
	if r.embedder == nil {
		return nil, nil
	}
	shards, err := r.shards(ctx)
	if err != nil || len(shards) == 0 {
		return nil, err
	}
	vectors, err := r.embed(ctx, []string{query})
	if err != nil {
		return nil, err
	}
	var scored []Hit
	for name, entries := range shards {
		shard, err := LoadVectorShard(r.storageDir, name)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			score, err := shard.Cosine(vectors[0], entry.row)
			if err != nil {
				return nil, err
			}
			scored = append(scored, Hit{URI: entry.uri, Score: score})
		}
	}
	slices.SortFunc(scored, byScore)
	return scored[:min(limit, len(scored))], nil
}

func byScore(a, b Hit) int {
	return cmp.Or(cmp.Compare(b.Score, a.Score), strings.Compare(a.URI, b.URI))
}

func fuse(rankings ...[]Hit) []Hit {
	fused := map[string]Hit{}
	for _, ranking := range rankings {
		for rank, ranked := range ranking {
			hit := fused[ranked.URI]
			hit.URI = ranked.URI
			hit.Title = cmp.Or(hit.Title, ranked.Title)
			hit.Score += 1 / float64(rankDamping+rank+1)
			fused[ranked.URI] = hit
		}
	}
	return slices.SortedFunc(maps.Values(fused), byScore)
}
