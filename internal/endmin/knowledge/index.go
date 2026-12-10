package knowledge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflowdb"
)

const (
	ChunkBucket  = "kchunk"
	EntityBucket = "kentity"
	EdgeBucket   = "kedge"
	VectorBucket = "kvec"

	KindMention = "mention"
	KindRelated = "related"
	KindSymbol  = "symbol"
)

type Doc struct {
	Stage    string
	File     string
	Markdown string
}

type Stats struct {
	Chunks   int `json:"chunks"`
	Entities int `json:"entities"`
}

type Edge struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Kind   string `json:"kind"`
	Weight int    `json:"weight"`
}

type runMeta struct {
	Cwd      string `json:"cwd"`
	Embedder string `json:"embedder"`
}

type Indexer struct {
	db *workflowdb.DB
}

func NewIndexer(db *workflowdb.DB) *Indexer {
	return &Indexer{db: db}
}

func (x *Indexer) Index(ctx context.Context, runID, cwd string, docs []Doc) (Stats, error) {
	if x == nil || x.db == nil {
		return Stats{}, ErrNoStore
	}
	var chunks []Chunk
	for _, doc := range docs {
		for _, chunk := range chunkMarkdown(doc.File, doc.Stage, doc.Markdown) {
			chunk.Run = runID
			chunk.Ordinal = len(chunks) + 1
			chunks = append(chunks, chunk)
		}
	}
	entities := make(map[string]*Entity)
	edges := make(map[string]*Edge)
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
				entity = &Entity{Kind: kind, Name: name}
				entities[key] = entity
			}
			entity.Count += count
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range keys {
			addEdge(edges, Edge{From: chunkRef(chunk.Ordinal), To: key, Kind: KindMention, Weight: found[key]})
		}
		for i := 0; i < len(keys); i++ {
			for j := i + 1; j < len(keys); j++ {
				addEdge(edges, Edge{From: keys[i], To: keys[j], Kind: KindRelated, Weight: 1})
			}
		}
		var files, syms []string
		for _, key := range keys {
			switch {
			case strings.HasPrefix(key, KindFile+":"):
				files = append(files, key)
			case strings.HasPrefix(key, KindSym+":"):
				syms = append(syms, key)
			}
		}
		for _, file := range files {
			for _, sym := range syms {
				addEdge(edges, Edge{From: file, To: sym, Kind: KindSymbol, Weight: 1})
			}
		}
	}
	stats := Stats{Chunks: len(chunks), Entities: len(entities)}
	err := x.db.Update(func(tx *workflowdb.Tx) error {
		prior, hadPrior := runMetaOf(tx, runID)
		for _, bucket := range []string{ChunkBucket, EntityBucket, EdgeBucket, VectorBucket} {
			if err := clearRun(tx, bucket, runID); err != nil {
				return err
			}
		}
		contribution := newCorpus()
		contribution.add(texts)
		if err := putJSON(tx, VectorBucket, contributionKey(runID), contribution); err != nil {
			return err
		}
		if err := putJSON(tx, VectorBucket, metaKey(runID), runMeta{Cwd: cwd, Embedder: embedderID}); err != nil {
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
			if err := putJSON(tx, VectorBucket, corpusKey(cwd), project); err != nil {
				return err
			}
		}
		embedder := HashedTFIDF{Corpus: project}
		vectors, err := embedder.Embed(ctx, texts)
		if err != nil {
			return err
		}
		for i, chunk := range chunks {
			if err := putJSON(tx, ChunkBucket, chunkKey(runID, chunk.Ordinal), chunk); err != nil {
				return err
			}
			if err := tx.Put(VectorBucket, vectorKey(runID, chunk.Ordinal), encodeVector(embedder.ID(), vectors[i])); err != nil {
				return err
			}
		}
		for key, entity := range entities {
			if err := putJSON(tx, EntityBucket, runID+"/"+key, entity); err != nil {
				return err
			}
		}
		edgeKeys := make([]string, 0, len(edges))
		for key := range edges {
			edgeKeys = append(edgeKeys, key)
		}
		slices.Sort(edgeKeys)
		for _, key := range edgeKeys {
			if err := putJSON(tx, EdgeBucket, runID+"/"+key, edges[key]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Stats{}, err
	}
	return stats, nil
}

func addEdge(edges map[string]*Edge, next Edge) {
	key := next.Kind + "/" + next.From + "\x00" + next.To
	if existing, ok := edges[key]; ok {
		existing.Weight += next.Weight
		return
	}
	edges[key] = &next
}

func clearRun(tx *workflowdb.Tx, bucket, runID string) error {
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

func putJSON(tx *workflowdb.Tx, bucket, key string, value any) error {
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

func runMetaOf(tx *workflowdb.Tx, runID string) (runMeta, bool) {
	raw, ok := tx.Get(VectorBucket, metaKey(runID))
	if !ok {
		return runMeta{}, false
	}
	var meta runMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return runMeta{}, false
	}
	return meta, true
}

func recomputeCorpus(tx *workflowdb.Tx, cwd string) (corpus, error) {
	project := newCorpus()
	err := tx.Scan(VectorBucket, "run/", func(key string, value []byte) error {
		var meta runMeta
		if err := json.Unmarshal(value, &meta); err != nil {
			return nil
		}
		if meta.Cwd != cwd {
			return nil
		}
		raw, ok := tx.Get(VectorBucket, contributionKey(strings.TrimPrefix(key, "run/")))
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

func writeCorpus(tx *workflowdb.Tx, cwd string) error {
	project, err := recomputeCorpus(tx, cwd)
	if err != nil {
		return err
	}
	return putJSON(tx, VectorBucket, corpusKey(cwd), project)
}

func corpusKey(cwd string) string {
	sum := sha256.Sum256([]byte(cwd))
	return "idf/" + hex.EncodeToString(sum[:8])
}

func loadCorpus(tx *workflowdb.Tx, cwd string) corpus {
	project := newCorpus()
	if cwd == "" {
		return project
	}
	raw, ok := tx.Get(VectorBucket, corpusKey(cwd))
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
