package cold_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/artifact"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/cold"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/segment"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
)

type fixture struct {
	dir   string
	db    *tier1.DB
	store *artifact.Store
}

func open(t testing.TB) fixture {
	t.Helper()
	dir := t.TempDir()
	db, err := tier1.OpenSQLite(t.Context(), filepath.Join(dir, "state.db"), 0)
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	log, err := segment.Open(dir, segment.Options{})
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	t.Cleanup(func() {
		if err := errors.Join(log.Close(), db.Close()); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	return fixture{dir: dir, db: db, store: artifact.New(db, log)}
}

func document(name string) artifact.URI {
	return artifact.URI{Scope: "repo", RunID: "run1", Stage: "plan", Name: name}
}

func (f fixture) commit(t testing.TB, name, content string, expected int64) {
	t.Helper()
	change := artifact.Change{URI: document(name), Content: []byte(content), ExpectedRev: expected}
	if _, err := f.store.Commit(t.Context(), change); err != nil {
		t.Fatalf("commit %s: %v", name, err)
	}
}

func TestAVectorShardKeepsDirectionsWithinTheQuantizationError(t *testing.T) {
	dir := t.TempDir()
	vectors := [][]float32{{1, 0, -1}, {0, 1, 0}}
	name, err := cold.WriteVectorShard(dir, vectors)
	if err != nil {
		t.Fatal(err)
	}

	shard, err := cold.LoadVectorShard(dir, name)
	if err != nil {
		t.Fatal(err)
	}

	for row, vector := range vectors {
		got, err := shard.Cosine(vector, row)
		if err != nil || got < 0.999 {
			t.Errorf("row %d has cosine %v with its source, %v; expected nearly 1", row, got, err)
		}
	}
	if got, err := shard.Cosine(vectors[0], 1); err != nil || got > 0.01 || got < -0.01 {
		t.Errorf("orthogonal vectors have cosine %v, %v; expected nearly 0", got, err)
	}
	if _, err := shard.Cosine([]float32{1}, 0); !errors.Is(err, cold.ErrDimensions) {
		t.Errorf("a query of another size gave %v, expected ErrDimensions", err)
	}
	if _, err := shard.Cosine(vectors[0], len(vectors)); !errors.Is(err, cold.ErrBadShard) {
		t.Errorf("a row past the end gave %v, expected ErrBadShard", err)
	}
}

func TestADamagedVectorShardIsRefused(t *testing.T) {
	dir := t.TempDir()
	name, err := cold.WriteVectorShard(dir, [][]float32{{1, 2}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "vectors", name)
	encoded, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	encoded[len(encoded)-5]++
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		t.Fatal(err)
	}

	_, err = cold.LoadVectorShard(dir, name)

	if !errors.Is(err, cold.ErrBadShard) {
		t.Fatalf("a changed value loaded with %v, expected ErrBadShard from the checksum", err)
	}
}

func TestVectorsOfDifferentSizesAreNotStored(t *testing.T) {
	_, err := cold.WriteVectorShard(t.TempDir(), [][]float32{{1, 2}, {1}})

	if !errors.Is(err, cold.ErrDimensions) {
		t.Fatalf("got %v, expected ErrDimensions", err)
	}
}

func TestVectorsThatAreNotFiniteAreNotStored(t *testing.T) {
	_, err := cold.WriteVectorShard(t.TempDir(), [][]float32{{1, float32(math.NaN())}})

	if !errors.Is(err, cold.ErrNotFinite) {
		t.Fatalf("got %v, expected ErrNotFinite", err)
	}
}

type short struct{}

func (short) Embed(context.Context, []string) ([][]float32, error) {
	return [][]float32{{1}}, nil
}

func TestAnEmbedderThatDropsATextIsRefused(t *testing.T) {
	f := open(t)

	err := cold.NewRecall(f.db, f.dir, short{}).Index(t.Context(), []string{"a", "b"}, []string{"a", "b"})

	if err == nil {
		t.Fatal("one vector for two texts was indexed, expected an error")
	}
}

type embedder map[string][]float32

func (e embedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	vectors := make([][]float32, len(texts))
	for i, text := range texts {
		vectors[i] = e[text]
	}
	return vectors, nil
}

func search(t *testing.T, f fixture, with cold.Embedder, query string) []string {
	t.Helper()
	hits, err := cold.NewRecall(f.db, f.dir, with).Search(t.Context(), query, 10)
	if err != nil {
		t.Fatalf("search %q: %v", query, err)
	}
	var names []string
	for _, hit := range hits {
		names = append(names, hit.Title)
	}
	return names
}

func recallFixture(t *testing.T) fixture {
	t.Helper()
	f := open(t)
	f.commit(t, "words", "# words\n\nzebra zebra zebra\n", 0)
	f.commit(t, "both", "# both\n\nzebra among many other animals of the plain\n", 0)
	f.commit(t, "vector", "# vector\n\nstriped horse\n", 0)
	return f
}

func TestRecallWithoutAnEmbedderRanksByWords(t *testing.T) {
	f := recallFixture(t)
	indexed := embedder{"v": {1, 0}}
	if err := cold.NewRecall(f.db, f.dir, indexed).Index(t.Context(), []string{document("vector").String()}, []string{"v"}); err != nil {
		t.Fatal(err)
	}

	got := search(t, f, nil, "zebra")

	if !slices.Equal(got, []string{"words", "both"}) {
		t.Fatalf("recalled %v, expected the BM25 order", got)
	}
}

type unreachable struct{}

func (unreachable) Embed(context.Context, []string) ([][]float32, error) {
	return nil, errors.New("the embedder is unreachable")
}

func TestRecallWithoutShardsNeverAsksTheEmbedder(t *testing.T) {
	f := recallFixture(t)

	got := search(t, f, unreachable{}, "zebra")

	if !slices.Equal(got, []string{"words", "both"}) {
		t.Fatalf("recalled %v, expected the BM25 order", got)
	}
}

func TestRecallFusesTheWordAndVectorRanks(t *testing.T) {
	f := recallFixture(t)
	vectors := embedder{"b": {1, 0}, "v": {0.9, 0.1}, "w": {0, 1}, "zebra": {1, 0}}
	uris := []string{document("both").String(), document("vector").String(), document("words").String()}
	if err := cold.NewRecall(f.db, f.dir, vectors).Index(t.Context(), uris, []string{"b", "v", "w"}); err != nil {
		t.Fatal(err)
	}

	got := search(t, f, vectors, "zebra")

	if !slices.Equal(got, []string{"both", "words", "vector"}) {
		t.Fatalf("recalled %v, expected the document ranked in both lists first and the vector only one last", got)
	}
}

func TestRecallTakesQuerySyntaxAsWords(t *testing.T) {
	f := recallFixture(t)

	got := search(t, f, nil, `"striped AND (`)

	if !slices.Equal(got, []string{"vector"}) {
		t.Fatalf("recalled %v, expected the document holding the word", got)
	}
}

func BenchmarkRecallSearch(b *testing.B) {
	f := open(b)
	for i := range 500 {
		f.commit(b, fmt.Sprintf("doc%d", i), "# title\n\nzebra "+strings.Repeat("filler words of the plain ", 40)+"\n", 0)
	}
	recall := cold.NewRecall(f.db, f.dir, nil)
	b.ReportAllocs()
	for b.Loop() {
		hits, err := recall.Search(b.Context(), "zebra", 50)
		if err != nil || len(hits) != 50 {
			b.Fatalf("recalled %d hits, %v; expected 50", len(hits), err)
		}
	}
}

func BenchmarkVectorCosine(b *testing.B) {
	dir := b.TempDir()
	query := make([]float32, 768)
	for i := range query {
		query[i] = float32(i%7) - 3
	}
	name, err := cold.WriteVectorShard(dir, [][]float32{query})
	if err != nil {
		b.Fatal(err)
	}
	shard, err := cold.LoadVectorShard(dir, name)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := shard.Cosine(query, 0); err != nil {
			b.Fatal(err)
		}
	}
}
