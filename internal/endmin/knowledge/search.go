package knowledge

import (
	"context"
	"encoding/json"
	"sort"
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflowdb"
)

const (
	searchDefault = 5
	searchMax     = 50
)

type Scope string

const (
	ScopeRun     Scope = "run"
	ScopeProject Scope = "project"
)

type Hit struct {
	Run     string
	Stage   string
	File    string
	Heading string
	Ordinal int
	Text    string
	Score   float64
}

func Search(ctx context.Context, db *workflowdb.DB, query string, scope Scope, runID, cwd string, k int) ([]Hit, error) {
	if db == nil {
		return nil, ErrNoStore
	}
	if k <= 0 {
		k = searchDefault
	}
	if k > searchMax {
		k = searchMax
	}
	project := newCorpus()
	if err := db.View(func(tx *workflowdb.Tx) error {
		project = loadCorpus(tx, cwd)
		return nil
	}); err != nil {
		return nil, err
	}
	vectors, err := HashedTFIDF{Corpus: project}.Embed(ctx, []string{query})
	if err != nil {
		return nil, err
	}
	runs := []string{runID}
	if scope == ScopeProject {
		runs, err = projectRuns(db, cwd)
		if err != nil {
			return nil, err
		}
	}
	var hits []Hit
	for _, run := range runs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		found, err := runHits(db, run, vectors[0])
		if err != nil {
			return nil, err
		}
		hits = append(hits, found...)
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		if hits[i].Run != hits[j].Run {
			return hits[i].Run < hits[j].Run
		}
		return hits[i].Ordinal < hits[j].Ordinal
	})
	if len(hits) > k {
		hits = hits[:k]
	}
	return hits, nil
}

func runHits(db *workflowdb.DB, runID string, query []float32) ([]Hit, error) {
	var hits []Hit
	err := db.View(func(tx *workflowdb.Tx) error {
		return tx.Scan(VectorBucket, runID+"/vec/", func(key string, value []byte) error {
			id, vector, err := decodeVector(value)
			if err != nil || id != embedderID {
				return nil
			}
			ordinal, err := strconv.Atoi(strings.TrimPrefix(key, runID+"/vec/"))
			if err != nil {
				return nil
			}
			raw, ok := tx.Get(ChunkBucket, chunkKey(runID, ordinal))
			if !ok {
				return nil
			}
			var chunk Chunk
			if err := json.Unmarshal(raw, &chunk); err != nil {
				return nil
			}
			score := cosine(query, vector)
			if score <= 0 {
				return nil
			}
			hits = append(hits, Hit{
				Run:     runID,
				Stage:   chunk.Stage,
				File:    chunk.File,
				Heading: chunk.Heading,
				Ordinal: chunk.Ordinal,
				Text:    chunk.Text,
				Score:   score,
			})
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return hits, nil
}

func projectRuns(db *workflowdb.DB, cwd string) ([]string, error) {
	var runs []string
	err := db.View(func(tx *workflowdb.Tx) error {
		return tx.Scan(VectorBucket, "run/", func(key string, value []byte) error {
			var meta runMeta
			if err := json.Unmarshal(value, &meta); err != nil {
				return nil
			}
			if cwd == "" || meta.Cwd != cwd {
				return nil
			}
			runs = append(runs, strings.TrimPrefix(key, "run/"))
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(runs)
	return runs, nil
}

func Snippet(text string, limit int) string {
	trimmed := strings.TrimSpace(text)
	if len(trimmed) <= limit {
		return trimmed
	}
	cut := limit
	for cut > 0 && trimmed[cut]&0xc0 == 0x80 {
		cut--
	}
	return trimmed[:cut] + "…"
}
