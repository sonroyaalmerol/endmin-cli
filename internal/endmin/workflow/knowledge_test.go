package workflow

import (
	"context"
	"encoding/json"
	"io/fs"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

const (
	testRun      = "run-abc123"
	testCwd      = "/repo/project"
	uniquePhrase = "quantum flux capacitor"
)

func openDB(t *testing.T) *base.DB {
	t.Helper()
	db, err := base.OpenDB(filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close db: %v", err)
		}
	})
	return db
}

func fixtureDocs() []KnowledgeDoc {
	return []KnowledgeDoc{{
		Stage: "research",
		File:  "01_research/output/research.md",
		Markdown: "# Findings\n\n" +
			"## Evidence\n\n" +
			"- retry.go:4 runs the retry loop in Scheduler.Run.\n" +
			"- retry.go:40 caps backoff; the " + uniquePhrase + " gates retries during cold start.\n\n" +
			"## Open questions\n\n" +
			"- Does `RetryPolicy` cover the cold start path?\n",
	}}
}

func TestIndexBuildsChunksEntitiesAndVectors(t *testing.T) {
	db := openDB(t)
	stats, err := NewKnowledgeIndexer(db).Index(context.Background(), testRun, testCwd, fixtureDocs())
	if err != nil {
		t.Fatalf("index: %v", err)
	}
	if stats.Chunks == 0 || stats.Entities == 0 {
		t.Fatalf("stats = %+v, want chunks and entities", stats)
	}
	counts := map[string]int{}
	err = db.View(func(tx *base.Tx) error {
		for _, bucket := range []string{KnowledgeChunkBucket, KnowledgeEntityBucket, KnowledgeVectorBucket} {
			if err := tx.Scan(bucket, testRun+"/", func(string, []byte) error {
				counts[bucket]++
				return nil
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if counts[KnowledgeChunkBucket] != stats.Chunks || counts[KnowledgeVectorBucket] != stats.Chunks {
		t.Fatalf("counts = %+v, chunks with vectors = %d", counts, stats.Chunks)
	}
	if counts[KnowledgeEntityBucket] != stats.Entities {
		t.Fatalf("entity count = %d, want %d", counts[KnowledgeEntityBucket], stats.Entities)
	}
	entities, err := NewKnowledgeOverlay(db).entities(testRun)
	if err != nil {
		t.Fatalf("entities: %v", err)
	}
	for _, key := range []string{"file:retry.go", "sym:Scheduler.Run", "sym:RetryPolicy"} {
		if _, ok := entities[key]; !ok {
			t.Fatalf("missing entity %q in %v", key, entities)
		}
	}
	if entities["file:retry.go"].Count != 2 {
		t.Fatalf("file:retry.go count = %d, want 2", entities["file:retry.go"].Count)
	}
}

func TestIndexReplacesPriorKeys(t *testing.T) {
	db := openDB(t)
	indexer := NewKnowledgeIndexer(db)
	first, err := indexer.Index(context.Background(), testRun, testCwd, fixtureDocs())
	if err != nil {
		t.Fatalf("first index: %v", err)
	}
	second, err := indexer.Index(context.Background(), testRun, testCwd, fixtureDocs())
	if err != nil {
		t.Fatalf("second index: %v", err)
	}
	if first != second {
		t.Fatalf("reindex stats = %+v, want %+v", second, first)
	}
	var chunks int
	err = db.View(func(tx *base.Tx) error {
		return tx.Scan(KnowledgeChunkBucket, testRun+"/", func(string, []byte) error {
			chunks++
			return nil
		})
	})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if chunks != first.Chunks {
		t.Fatalf("chunks after reindex = %d, want %d", chunks, first.Chunks)
	}
}

func TestSearchUniquePhraseTopOne(t *testing.T) {
	db := openDB(t)
	if _, err := NewKnowledgeIndexer(db).Index(context.Background(), testRun, testCwd, fixtureDocs()); err != nil {
		t.Fatalf("index: %v", err)
	}
	hits, err := KnowledgeSearch(context.Background(), db, uniquePhrase, KnowledgeScopeRun, testRun, testCwd, 3)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(hits) == 0 {
		t.Fatal("no hits")
	}
	top := hits[0]
	if top.Heading != "Findings > Evidence" || !strings.Contains(top.Text, uniquePhrase) {
		t.Fatalf("top hit = %+v, want the chunk containing %q", top, uniquePhrase)
	}
	if top.File != "01_research/output/research.md" || top.Stage != "research" {
		t.Fatalf("top hit source = %+v", top)
	}
}

func TestProjectScopeFiltersByCwd(t *testing.T) {
	db := openDB(t)
	indexer := NewKnowledgeIndexer(db)
	ctx := context.Background()
	other := []KnowledgeDoc{{Stage: "research", File: "01_research/output/research.md", Markdown: "## Evidence\n\n- alpha beta gamma delta.\n"}}
	foreign := []KnowledgeDoc{{Stage: "research", File: "01_research/output/research.md", Markdown: "## Evidence\n\n- the " + uniquePhrase + " lives elsewhere.\n"}}
	if _, err := indexer.Index(ctx, "run-aaa111", testCwd, fixtureDocs()); err != nil {
		t.Fatalf("index a: %v", err)
	}
	if _, err := indexer.Index(ctx, "run-bbb222", testCwd, other); err != nil {
		t.Fatalf("index b: %v", err)
	}
	if _, err := indexer.Index(ctx, "run-ccc333", "/elsewhere", foreign); err != nil {
		t.Fatalf("index c: %v", err)
	}
	project, err := KnowledgeSearch(ctx, db, uniquePhrase, KnowledgeScopeProject, "run-bbb222", testCwd, 10)
	if err != nil {
		t.Fatalf("project search: %v", err)
	}
	if len(project) != 1 || project[0].Run != "run-aaa111" {
		t.Fatalf("project hits = %+v, want only run-aaa111", project)
	}
	run, err := KnowledgeSearch(ctx, db, uniquePhrase, KnowledgeScopeRun, "run-bbb222", testCwd, 10)
	if err != nil {
		t.Fatalf("run search: %v", err)
	}
	if len(run) != 0 {
		t.Fatalf("run hits = %+v, want none", run)
	}
	if _, err := KnowledgeSearch(ctx, db, uniquePhrase, KnowledgeScopeProject, "run-bbb222", "/other-cwd", 10); err != nil {
		t.Fatalf("empty project search: %v", err)
	}
}

func TestOverlayRendersKnowledge(t *testing.T) {
	db := openDB(t)
	if _, err := NewKnowledgeIndexer(db).Index(context.Background(), testRun, testCwd, fixtureDocs()); err != nil {
		t.Fatalf("index: %v", err)
	}
	overlay := NewKnowledgeOverlay(db)
	index, ok := overlay.Synthesize("runs/" + testRun + "/knowledge/index.md")
	if !ok {
		t.Fatal("missing knowledge index")
	}
	if !strings.Contains(string(index), "file:retry.go") {
		t.Fatalf("index = %q, want the Evidence file entity", index)
	}
	entity, ok := overlay.Synthesize("runs/" + testRun + "/knowledge/entities/" + slug("file:retry.go") + ".md")
	if !ok || !strings.Contains(string(entity), "retry.go") {
		t.Fatalf("entity page = %q, %v", entity, ok)
	}
	chunk, ok := overlay.Synthesize("runs/" + testRun + "/knowledge/chunks/1.md")
	if !ok || !strings.Contains(string(chunk), uniquePhrase) {
		t.Fatalf("chunk page = %q, %v", chunk, ok)
	}
	entries := overlay.List("runs/" + testRun)
	if names := dirNames(entries); names != "knowledge" {
		t.Fatalf("run listing = %v, want knowledge", names)
	}
	entries = overlay.List("runs/" + testRun + "/knowledge")
	if names := dirNames(entries); names != "index.md,entities,chunks" {
		t.Fatalf("knowledge listing = %v", names)
	}
	if _, ok := overlay.Synthesize("runs/run-missing/knowledge/index.md"); ok {
		t.Fatal("synthesized an index for a run without one")
	}
}

func TestReindexKeepsProjectStatsAndScores(t *testing.T) {
	db := openDB(t)
	indexer := NewKnowledgeIndexer(db)
	ctx := context.Background()
	if _, err := indexer.Index(ctx, testRun, testCwd, fixtureDocs()); err != nil {
		t.Fatalf("index once: %v", err)
	}
	onceStats := projectCorpusOf(t, db, testCwd)
	onceHits, err := KnowledgeSearch(ctx, db, uniquePhrase, KnowledgeScopeRun, testRun, testCwd, 3)
	if err != nil {
		t.Fatalf("search once: %v", err)
	}
	for i := range 2 {
		if _, err := indexer.Index(ctx, testRun, testCwd, fixtureDocs()); err != nil {
			t.Fatalf("reindex %d: %v", i, err)
		}
	}
	againStats := projectCorpusOf(t, db, testCwd)
	if !reflect.DeepEqual(onceStats, againStats) {
		t.Fatalf("project stats after reindex = %+v, want %+v", againStats, onceStats)
	}
	againHits, err := KnowledgeSearch(ctx, db, uniquePhrase, KnowledgeScopeRun, testRun, testCwd, 3)
	if err != nil {
		t.Fatalf("search after reindex: %v", err)
	}
	if len(againHits) != len(onceHits) {
		t.Fatalf("hits after reindex = %+v, want %+v", againHits, onceHits)
	}
	for i := range onceHits {
		if onceHits[i] != againHits[i] {
			t.Fatalf("hits after reindex = %+v, want %+v", againHits, onceHits)
		}
	}
}

func TestReindexKeepsOtherRunContribution(t *testing.T) {
	db := openDB(t)
	indexer := NewKnowledgeIndexer(db)
	ctx := context.Background()
	other := []KnowledgeDoc{{Stage: "research", File: "01_research/output/research.md", Markdown: "## Evidence\n\n- the holographic lattice guards the parser.\n"}}
	if _, err := indexer.Index(ctx, "run-aaa111", testCwd, fixtureDocs()); err != nil {
		t.Fatalf("index a: %v", err)
	}
	if _, err := indexer.Index(ctx, "run-bbb222", testCwd, other); err != nil {
		t.Fatalf("index b: %v", err)
	}
	before := projectCorpusOf(t, db, testCwd)
	if _, err := indexer.Index(ctx, "run-aaa111", testCwd, fixtureDocs()); err != nil {
		t.Fatalf("reindex a: %v", err)
	}
	after := projectCorpusOf(t, db, testCwd)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("project stats after reindex = %+v, want %+v", after, before)
	}
	hits, err := KnowledgeSearch(ctx, db, "holographic lattice", KnowledgeScopeProject, "run-aaa111", testCwd, 5)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(hits) == 0 || hits[0].Run != "run-bbb222" {
		t.Fatalf("hits = %+v, want run-bbb222 from the other contribution", hits)
	}
}

func projectCorpusOf(t *testing.T, db *base.DB, cwd string) corpus {
	t.Helper()
	var got corpus
	var found bool
	err := db.View(func(tx *base.Tx) error {
		raw, ok := tx.Get(KnowledgeVectorBucket, corpusKey(cwd))
		found = ok
		if !ok {
			return nil
		}
		return json.Unmarshal(raw, &got)
	})
	if err != nil {
		t.Fatalf("load project corpus: %v", err)
	}
	if !found {
		t.Fatalf("missing project corpus for %s", cwd)
	}
	return got
}

func TestIndexerWithoutStore(t *testing.T) {
	if _, err := NewKnowledgeIndexer(nil).Index(context.Background(), testRun, testCwd, nil); err == nil {
		t.Fatal("index without a store must fail")
	}
	if _, err := KnowledgeSearch(context.Background(), nil, "q", KnowledgeScopeRun, testRun, testCwd, 1); err == nil {
		t.Fatal("search without a store must fail")
	}
}

func dirNames(entries []fs.DirEntry) string {
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}
	return strings.Join(names, ",")
}

func TestVectorRoundTrip(t *testing.T) {
	value := encodeVector(embedderID, []float32{0.5, -0.25, 1})
	id, vector, err := decodeVector(value)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if id != embedderID || len(vector) != 3 || vector[0] != 0.5 || vector[1] != -0.25 || vector[2] != 1 {
		t.Fatalf("round trip = %q %v", id, vector)
	}
	if _, _, err := decodeVector([]byte("no-terminator")); err == nil {
		t.Fatal("decode of a corrupt vector must fail")
	}
	if got := len(terms("One two three")); got != 5 {
		t.Fatalf("terms = %d, want 5 unigrams and bigrams", got)
	}
	if raw, err := json.Marshal(corpus{Docs: 1, DF: []int{1}}); err != nil || len(raw) == 0 {
		t.Fatalf("corpus marshal = %q, %v", raw, err)
	}
}
