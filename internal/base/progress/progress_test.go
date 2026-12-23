package progress_test

import (
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/progress"
)

func TestKeySeparatesPartBoundaries(t *testing.T) {
	if progress.Key("ab", "c") == progress.Key("a", "bc") {
		t.Fatal("Key(\"ab\", \"c\") equals Key(\"a\", \"bc\"); parts need length prefixes so one string cannot move a boundary")
	}
	if progress.Key("ab", "c") != progress.Key("ab", "c") {
		t.Fatal("Key changed for equal parts; it must be exact")
	}
}

func TestNormalizeCollapsesDigitsAndWhitespace(t *testing.T) {
	got := progress.Normalize("  cache.go:12  missing key\n\tretry after 30s ")
	if got != "cache.go:# missing key retry after #s" {
		t.Fatalf("Normalize = %q, want %q; line numbers and durations must compare equal", got, "cache.go:# missing key retry after #s")
	}
}

func TestNormalizeIgnoresReportUUIDs(t *testing.T) {
	first := progress.Normalize("Saved as: /runs/review.md\ncache.go:3 missing key")
	second := progress.Normalize("Saved as: /runs/review-746d3c26-eac2-e9ad-d776-930155015d8c.md\ncache.go:7 missing key")
	if first != second {
		t.Fatalf("Normalize = %q and %q; a per-review report UUID must not make the same finding look new", first, second)
	}
}

func TestTrailAddReportsFreshOnce(t *testing.T) {
	var trail progress.Trail
	if !trail.Add("first") {
		t.Fatal("first Add returned false; a new key is fresh")
	}
	if trail.Add("first") {
		t.Fatal("second Add returned true; a key already in the trail is a repeat")
	}
	if !trail.Add("second") {
		t.Fatal("Add of a new key returned false")
	}
}

func BenchmarkStall(b *testing.B) {
	for _, tc := range []struct {
		name   string
		result string
	}{
		{name: "small", result: "ok"},
		{name: "32KiB", result: strings.Repeat("x", 32<<10)},
	} {
		b.Run(tc.name+"/none", func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = len(tc.result)
			}
		})
		b.Run(tc.name+"/detect", func(b *testing.B) {
			stall := progress.NewStall()
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				stall.Clear()
				if !stall.Add("read_file", `{"path":"a.txt"}`, tc.result) {
					b.Fatal("the first call must be fresh")
				}
			}
		})
	}
}
