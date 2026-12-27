package cold_test

import (
	"database/sql"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/cold"
)

func cosine(t *testing.T, stored, query []float32) float64 {
	t.Helper()
	dir := t.TempDir()
	name, err := cold.WriteVectorShard(dir, [][]float32{stored})
	if err != nil {
		t.Fatal(err)
	}
	shard, err := cold.LoadVectorShard(dir, name)
	if err != nil {
		t.Fatal(err)
	}
	got, err := shard.Cosine(query, 0)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestAConstantVectorKeepsItsDirection(t *testing.T) {
	got := cosine(t, []float32{3, 3}, []float32{1, 1})

	if math.Abs(got-1) > 1e-9 {
		t.Fatalf("cosine %v, expected 1 for a shard whose values are all equal", got)
	}
}

func TestAZeroVectorIsSimilarToNothing(t *testing.T) {
	got := cosine(t, []float32{0, 0}, []float32{1, 1})

	if got != 0 {
		t.Fatalf("cosine %v, expected 0 as a zero vector has no direction", got)
	}
}

func TestRecallRanksAcrossShardsUpToTheLimit(t *testing.T) {
	f := recallFixture(t)
	vectors := embedder{"near": {1, 0}, "far": {0, 1}, "unmatched": {1, 0}}
	recall := cold.NewRecall(f.db, f.dir, vectors)
	if err := recall.Index(t.Context(), []string{document("words").String()}, []string{"far"}); err != nil {
		t.Fatal(err)
	}
	if err := recall.Index(t.Context(), []string{document("vector").String()}, []string{"near"}); err != nil {
		t.Fatal(err)
	}

	hits, err := recall.Search(t.Context(), "unmatched", 1)

	if err != nil || len(hits) != 1 || hits[0].Title != "vector" {
		t.Fatalf("recalled %v, %v; expected only the nearest document, from the second shard", hits, err)
	}
}

func TestAShardThatCannotBeRecordedIsRemoved(t *testing.T) {
	f := open(t)
	if err := f.db.Update(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `DROP TABLE vector_entries`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	err := cold.NewRecall(f.db, f.dir, embedder{"a": {1}}).Index(t.Context(), []string{"a"}, []string{"a"})

	left, readErr := os.ReadDir(filepath.Join(f.dir, "vectors"))
	if err == nil || readErr != nil || len(left) != 0 {
		t.Fatalf("index error %v, shards %v, %v; expected a failure that leaves no shard", err, left, readErr)
	}
}
