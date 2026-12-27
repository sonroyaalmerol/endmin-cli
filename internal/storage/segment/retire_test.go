package segment_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/segment"
)

func threeSegments(t *testing.T) (*segment.Log, []segment.Location) {
	t.Helper()
	log := open(t, t.TempDir(), segment.Options{SegmentBytes: 1})
	var written []segment.Location
	for _, text := range []string{"a", "b", "c"} {
		at, _ := appendText(t, log, text)
		written = append(written, at)
	}
	return log, written
}

func retire(t *testing.T, log *segment.Log, ids ...uint64) {
	t.Helper()
	if err := log.Retire(ids); err != nil {
		t.Fatalf("retire %v: %v", ids, err)
	}
}

func ignore(segment.Record) error { return nil }

func TestSealedListsEverySegmentButTheTail(t *testing.T) {
	log, _ := threeSegments(t)

	sealed, err := log.Sealed(time.Now().Add(time.Hour))

	if err != nil || !slices.Equal(sealed, []uint64{1, 2}) {
		t.Fatalf("sealed %v, %v; expected 1 and 2, as 3 is still written to", sealed, err)
	}
}

func TestSealedLeavesOutSegmentsWrittenAfterTheCutoff(t *testing.T) {
	log, _ := threeSegments(t)

	sealed, err := log.Sealed(time.Now().Add(-time.Hour))

	if err != nil || len(sealed) != 0 {
		t.Fatalf("sealed %v, %v; expected none written before the cutoff", sealed, err)
	}
}

func TestScanSegmentVisitsOnlyThatSegment(t *testing.T) {
	log, _ := threeSegments(t)
	var texts []string

	err := log.ScanSegment(2, func(_ segment.Location, record segment.Record) error {
		texts = append(texts, string(record.Payload))
		return nil
	})

	if err != nil {
		t.Fatal(err)
	}
	wantTexts(t, texts, "b")
}

func TestScanSegmentOfARetiredSegmentReportsIt(t *testing.T) {
	log, _ := threeSegments(t)
	retire(t, log, 1)

	err := log.ScanSegment(1, func(segment.Location, segment.Record) error { return nil })

	if !errors.Is(err, segment.ErrRetired) {
		t.Fatalf("got %v, expected ErrRetired", err)
	}
}

func TestReadingARecordOfARetiredSegmentReportsIt(t *testing.T) {
	log, written := threeSegments(t)
	if err := log.Read(written[0], ignore); err != nil {
		t.Fatalf("read before retiring: %v", err)
	}
	retire(t, log, 1)

	err := log.Read(written[0], ignore)

	if !errors.Is(err, segment.ErrRetired) {
		t.Fatalf("got %v, expected ErrRetired", err)
	}
}

func TestRetiringTheTailKeepsIt(t *testing.T) {
	log, _ := threeSegments(t)

	retire(t, log, 2, 3)

	wantTexts(t, scanned(t, log), "a", "c")
}
