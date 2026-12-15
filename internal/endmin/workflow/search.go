package workflow

import (
	"context"
	"encoding/json"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"sort"
	"strconv"
	"strings"
)

const (
	searchDefault = 5
	searchMax     = 50
)

type KnowledgeScope string

const (
	KnowledgeScopeRun     KnowledgeScope = "run"
	KnowledgeScopeProject KnowledgeScope = "project"
)

type KnowledgeHit struct {
	Run     string
	Stage   string
	File    string
	Heading string
	Ordinal int
	Text    string
	Score   float64
}

func KnowledgeSearch(ctx context.Context, db *base.DB, query string, scope KnowledgeScope, runID, cwd string, k int) ([]KnowledgeHit, error) {
	if db == nil {
		return nil, ErrKnowledgeNoStore
	}
	if k <= 0 {
		k = searchDefault
	}
	if k > searchMax {
		k = searchMax
	}
	project := newCorpus()
	if err := db.View(func(tx *base.Tx) error {
		project = loadCorpus(tx, cwd)
		return nil
	}); err != nil {
		return nil, err
	}
	vectors, err := KnowledgeHashedTFIDF{Corpus: project}.Embed(ctx, []string{query})
	if err != nil {
		return nil, err
	}
	runs := []string{runID}
	if scope == KnowledgeScopeProject {
		runs, err = projectRuns(db, cwd)
		if err != nil {
			return nil, err
		}
	}
	var hits []KnowledgeHit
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

func runHits(db *base.DB, runID string, query []float32) ([]KnowledgeHit, error) {
	var hits []KnowledgeHit
	err := db.View(func(tx *base.Tx) error {
		return tx.Scan(KnowledgeVectorBucket, runID+"/vec/", func(key string, value []byte) error {
			id, vector, err := decodeVector(value)
			if err != nil || id != embedderID {
				return nil
			}
			ordinal, err := strconv.Atoi(strings.TrimPrefix(key, runID+"/vec/"))
			if err != nil {
				return nil
			}
			raw, ok := tx.Get(KnowledgeChunkBucket, chunkKey(runID, ordinal))
			if !ok {
				return nil
			}
			var chunk KnowledgeChunk
			if err := json.Unmarshal(raw, &chunk); err != nil {
				return nil
			}
			score := cosine(query, vector)
			if score <= 0 {
				return nil
			}
			hits = append(hits, KnowledgeHit{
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

func projectRuns(db *base.DB, cwd string) ([]string, error) {
	var runs []string
	err := db.View(func(tx *base.Tx) error {
		return tx.Scan(KnowledgeVectorBucket, "run/", func(key string, value []byte) error {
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

func KnowledgeSnippet(text string, limit int) string {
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
