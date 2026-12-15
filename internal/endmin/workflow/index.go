package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"slices"
	"strings"
)

const (
	KnowledgeChunkBucket  = "kchunk"
	KnowledgeEntityBucket = "kentity"
	KnowledgeEdgeBucket   = "kedge"
	KnowledgeVectorBucket = "kvec"

	KnowledgeKindMention = "mention"
	KnowledgeKindRelated = "related"
	KnowledgeKindSymbol  = "symbol"
)

type KnowledgeDoc struct {
	Stage    string
	File     string
	Markdown string
}

type KnowledgeStats struct {
	Chunks   int `json:"chunks"`
	Entities int `json:"entities"`
}

type KnowledgeEdge struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Kind   string `json:"kind"`
	Weight int    `json:"weight"`
}

type runMeta struct {
	Cwd      string `json:"cwd"`
	Embedder string `json:"embedder"`
}

type KnowledgeIndexer struct {
	db *base.DB
}

func NewKnowledgeIndexer(db *base.DB) *KnowledgeIndexer {
	return &KnowledgeIndexer{db: db}
}

func (x *KnowledgeIndexer) Index(ctx context.Context, runID, cwd string, docs []KnowledgeDoc) (KnowledgeStats, error) {
	if x == nil || x.db == nil {
		return KnowledgeStats{}, ErrKnowledgeNoStore
	}
	var chunks []KnowledgeChunk
	for _, doc := range docs {
		for _, chunk := range chunkMarkdown(doc.File, doc.Stage, doc.Markdown) {
			chunk.Run = runID
			chunk.Ordinal = len(chunks) + 1
			chunks = append(chunks, chunk)
		}
	}
	entities := make(map[string]*KnowledgeEntity)
	edges := make(map[string]*KnowledgeEdge)
	texts := make([]string, len(chunks))
	for i, chunk := range chunks {
		text := strings.TrimSpace(chunk.Heading + "\n" + chunk.Text)
		texts[i] = text
		found := extractEntities(text)
		keys := make([]string, 0, len(found))
		for key, count := range found {
			kind, name, ok := strings.Cut(key, ":")
			if !ok {
				continue
			}
			entity, seen := entities[key]
			if !seen {
				entity = &KnowledgeEntity{Kind: kind, Name: name}
				entities[key] = entity
			}
			entity.Count += count
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range keys {
			addEdge(edges, KnowledgeEdge{From: chunkRef(chunk.Ordinal), To: key, Kind: KnowledgeKindMention, Weight: found[key]})
		}
		for i := 0; i < len(keys); i++ {
			for j := i + 1; j < len(keys); j++ {
				addEdge(edges, KnowledgeEdge{From: keys[i], To: keys[j], Kind: KnowledgeKindRelated, Weight: 1})
			}
		}
		var files, syms []string
		for _, key := range keys {
			switch {
			case strings.HasPrefix(key, KnowledgeKindFile+":"):
				files = append(files, key)
			case strings.HasPrefix(key, KnowledgeKindSym+":"):
				syms = append(syms, key)
			}
		}
		for _, file := range files {
			for _, sym := range syms {
				addEdge(edges, KnowledgeEdge{From: file, To: sym, Kind: KnowledgeKindSymbol, Weight: 1})
			}
		}
	}
	stats := KnowledgeStats{Chunks: len(chunks), Entities: len(entities)}
	err := x.db.Update(func(tx *base.Tx) error {
		prior, hadPrior := runMetaOf(tx, runID)
		for _, bucket := range []string{KnowledgeChunkBucket, KnowledgeEntityBucket, KnowledgeEdgeBucket, KnowledgeVectorBucket} {
			if err := clearRun(tx, bucket, runID); err != nil {
				return err
			}
		}
		contribution := newCorpus()
		contribution.add(texts)
		if err := putJSON(tx, KnowledgeVectorBucket, contributionKey(runID), contribution); err != nil {
			return err
		}
		if err := putJSON(tx, KnowledgeVectorBucket, metaKey(runID), runMeta{Cwd: cwd, Embedder: embedderID}); err != nil {
			return err
		}
		if hadPrior && prior.Cwd != "" && prior.Cwd != cwd {
			if err := writeCorpus(tx, prior.Cwd); err != nil {
				return err
			}
		}
		project := newCorpus()
		if cwd != "" {
			var err error
			project, err = recomputeCorpus(tx, cwd)
			if err != nil {
				return err
			}
			if err := putJSON(tx, KnowledgeVectorBucket, corpusKey(cwd), project); err != nil {
				return err
			}
		}
		embedder := KnowledgeHashedTFIDF{Corpus: project}
		vectors, err := embedder.Embed(ctx, texts)
		if err != nil {
			return err
		}
		for i, chunk := range chunks {
			if err := putJSON(tx, KnowledgeChunkBucket, chunkKey(runID, chunk.Ordinal), chunk); err != nil {
				return err
			}
			if err := tx.Put(KnowledgeVectorBucket, vectorKey(runID, chunk.Ordinal), encodeVector(embedder.ID(), vectors[i])); err != nil {
				return err
			}
		}
		for key, entity := range entities {
			if err := putJSON(tx, KnowledgeEntityBucket, runID+"/"+key, entity); err != nil {
				return err
			}
		}
		edgeKeys := make([]string, 0, len(edges))
		for key := range edges {
			edgeKeys = append(edgeKeys, key)
		}
		slices.Sort(edgeKeys)
		for _, key := range edgeKeys {
			if err := putJSON(tx, KnowledgeEdgeBucket, runID+"/"+key, edges[key]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return KnowledgeStats{}, err
	}
	return stats, nil
}

func addEdge(edges map[string]*KnowledgeEdge, next KnowledgeEdge) {
	key := next.Kind + "/" + next.From + "\x00" + next.To
	if existing, ok := edges[key]; ok {
		existing.Weight += next.Weight
		return
	}
	edges[key] = &next
}

func clearRun(tx *base.Tx, bucket, runID string) error {
	var stale []string
	if err := tx.Scan(bucket, runID+"/", func(key string, _ []byte) error {
		stale = append(stale, key)
		return nil
	}); err != nil {
		return err
	}
	for _, key := range stale {
		if err := tx.Delete(bucket, key); err != nil {
			return err
		}
	}
	return nil
}

func putJSON(tx *base.Tx, bucket, key string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return tx.Put(bucket, key, data)
}

func chunkRef(ordinal int) string {
	return fmt.Sprintf("chunk:%d", ordinal)
}

func chunkKey(runID string, ordinal int) string {
	return fmt.Sprintf("%s/%06d", runID, ordinal)
}

func vectorKey(runID string, ordinal int) string {
	return fmt.Sprintf("%s/vec/%06d", runID, ordinal)
}

func metaKey(runID string) string {
	return "run/" + runID
}

func contributionKey(runID string) string {
	return "df/" + runID
}

func runMetaOf(tx *base.Tx, runID string) (runMeta, bool) {
	raw, ok := tx.Get(KnowledgeVectorBucket, metaKey(runID))
	if !ok {
		return runMeta{}, false
	}
	var meta runMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return runMeta{}, false
	}
	return meta, true
}

func recomputeCorpus(tx *base.Tx, cwd string) (corpus, error) {
	project := newCorpus()
	err := tx.Scan(KnowledgeVectorBucket, "run/", func(key string, value []byte) error {
		var meta runMeta
		if err := json.Unmarshal(value, &meta); err != nil {
			return nil
		}
		if meta.Cwd != cwd {
			return nil
		}
		raw, ok := tx.Get(KnowledgeVectorBucket, contributionKey(strings.TrimPrefix(key, "run/")))
		if !ok {
			return nil
		}
		var contribution corpus
		if err := json.Unmarshal(raw, &contribution); err != nil {
			return nil
		}
		project.merge(contribution)
		return nil
	})
	if err != nil {
		return corpus{}, err
	}
	return project, nil
}

func writeCorpus(tx *base.Tx, cwd string) error {
	project, err := recomputeCorpus(tx, cwd)
	if err != nil {
		return err
	}
	return putJSON(tx, KnowledgeVectorBucket, corpusKey(cwd), project)
}

func corpusKey(cwd string) string {
	sum := sha256.Sum256([]byte(cwd))
	return "idf/" + hex.EncodeToString(sum[:8])
}

func loadCorpus(tx *base.Tx, cwd string) corpus {
	project := newCorpus()
	if cwd == "" {
		return project
	}
	raw, ok := tx.Get(KnowledgeVectorBucket, corpusKey(cwd))
	if !ok {
		return project
	}
	var stored corpus
	if err := json.Unmarshal(raw, &stored); err != nil {
		return project
	}
	if len(stored.DF) == embedDims {
		project = stored
	}
	return project
}
