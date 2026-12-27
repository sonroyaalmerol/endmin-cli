package segment_test

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/segment"
)

func open(t testing.TB, dir string, options segment.Options) *segment.Log {
	t.Helper()
	log, err := segment.Open(dir, options)
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	t.Cleanup(func() {
		if err := log.Close(); err != nil {
			t.Errorf("close the log: %v", err)
		}
	})
	return log
}

func appendText(t testing.TB, log *segment.Log, text string) (segment.Location, uint64) {
	t.Helper()
	at, number, err := log.Append(1, 0, []byte(text))
	if err != nil {
		t.Fatalf("append %q: %v", text, err)
	}
	return at, number
}

func scanned(t *testing.T, log *segment.Log) []string {
	t.Helper()
	var texts []string
	err := log.Scan(segment.Location{}, func(_ segment.Location, record segment.Record) error {
		texts = append(texts, string(record.Payload))
		return nil
	})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	return texts
}

func reopenReplaying(dir string, options segment.Options) (*segment.Log, []string, error) {
	var texts []string
	options.Replay = func(_ segment.Location, record segment.Record) error {
		texts = append(texts, string(record.Payload))
		return nil
	}
	log, err := segment.Open(dir, options)
	return log, texts, err
}

func segmentFile(dir string, id uint64) string {
	return filepath.Join(dir, "segments", fmt.Sprintf("seg-%06d.zst", id))
}

func flipByte(t *testing.T, path string, offset int64) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[offset] ^= 0xff
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func wantTexts(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("records = %q, want %q", got, want)
	}
}

func TestReadReturnsTheRecordABatchWrote(t *testing.T) {
	log := open(t, t.TempDir(), segment.Options{})
	var second segment.Location
	_, err := log.Write(func(batch *segment.Batch) error {
		if _, err := batch.Append(1, 0, []byte("first")); err != nil {
			return err
		}
		at, err := batch.Append(7, 3, []byte("second"))
		second = at
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var got segment.Record
	var payload string
	if err := log.Read(second, func(record segment.Record) error {
		got, payload = record, string(record.Payload)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got.Kind != 7 || got.Flags != 3 || payload != "second" {
		t.Errorf("read kind %d, flags %d, payload %q, want 7, 3, \"second\"", got.Kind, got.Flags, payload)
	}
}

func TestPayloadLargerThanTheDecoderWindowRoundTrips(t *testing.T) {
	log := open(t, t.TempDir(), segment.Options{})
	want := bytes.Repeat([]byte("0123456789abcdef"), 6<<20/16)
	at, _, err := log.Append(1, 0, want)
	if err != nil {
		t.Fatal(err)
	}
	if err := log.Read(at, func(record segment.Record) error {
		if !bytes.Equal(record.Payload, want) {
			t.Errorf("payload of %d bytes came back changed", len(want))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAppendRejectsAPayloadOverTheLimit(t *testing.T) {
	log := open(t, t.TempDir(), segment.Options{})
	_, number, err := log.Append(1, 0, make([]byte, 64<<20+1))
	if !errors.Is(err, segment.ErrPayloadTooLarge) || number != 0 {
		t.Errorf("append = manifest %d, %v, want no commit and ErrPayloadTooLarge", number, err)
	}
}

func TestFailedBatchCommitsNothing(t *testing.T) {
	log := open(t, t.TempDir(), segment.Options{})
	_, before := appendText(t, log, "kept")
	failure := errors.New("stop")
	number, err := log.Write(func(batch *segment.Batch) error {
		if _, err := batch.Append(1, 0, []byte("dropped")); err != nil {
			return err
		}
		return failure
	})
	if !errors.Is(err, failure) || number != before {
		t.Errorf("write = manifest %d, %v, want manifest %d and the batch's error", number, err, before)
	}
	wantTexts(t, scanned(t, log), "kept")
}

func TestUncommittedBytesAreOverwrittenByTheNextWrite(t *testing.T) {
	dir := t.TempDir()
	log := open(t, dir, segment.Options{})
	appendText(t, log, "first")
	file, err := os.OpenFile(segmentFile(dir, 1), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = file.Write(bytes.Repeat([]byte("junk"), 100))
	if err := errors.Join(err, file.Close()); err != nil {
		t.Fatal(err)
	}
	log = open(t, dir, segment.Options{})
	at, _ := appendText(t, log, "second")
	wantTexts(t, scanned(t, log), "first", "second")
	info, err := os.Stat(segmentFile(dir, 1))
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != at.Offset+at.Length {
		t.Errorf("segment is %d bytes, want %d with the uncommitted tail gone", info.Size(), at.Offset+at.Length)
	}
}

func TestReplayVisitsOnlyRecordsAfterTheCheckpoint(t *testing.T) {
	dir := t.TempDir()
	log := open(t, dir, segment.Options{})
	_, checkpoint := appendText(t, log, "indexed")
	appendText(t, log, "second")
	appendText(t, log, "third")
	replayed, texts, err := reopenReplaying(dir, segment.Options{Checkpoint: checkpoint})
	if err != nil {
		t.Fatal(err)
	}
	wantTexts(t, texts, "second", "third")
	if err := replayed.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestReplayStartsOverWhenTheCheckpointManifestIsPruned(t *testing.T) {
	dir := t.TempDir()
	log := open(t, dir, segment.Options{})
	_, checkpoint := appendText(t, log, "0")
	want := []string{"0"}
	for i := 1; i < 12; i++ {
		appendText(t, log, fmt.Sprint(i))
		want = append(want, fmt.Sprint(i))
	}
	replayed, texts, err := reopenReplaying(dir, segment.Options{Checkpoint: checkpoint})
	if err != nil {
		t.Fatal(err)
	}
	wantTexts(t, texts, want...)
	manifests, err := filepath.Glob(filepath.Join(dir, "manifests", "MANIFEST-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(manifests) != 8 {
		t.Errorf("%d manifests are kept, want 8", len(manifests))
	}
	if err := replayed.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestOpenRejectsACheckpointNewerThanCurrent(t *testing.T) {
	dir := t.TempDir()
	log := open(t, dir, segment.Options{})
	_, number := appendText(t, log, "only")
	_, err := segment.Open(dir, segment.Options{Checkpoint: number + 1})
	if !errors.Is(err, segment.ErrCheckpointAhead) {
		t.Errorf("open = %v, want ErrCheckpointAhead", err)
	}
}

func TestReplayDiscardsATruncatedTrailingRecord(t *testing.T) {
	dir := t.TempDir()
	log := open(t, dir, segment.Options{})
	_, checkpoint := appendText(t, log, "indexed")
	appendText(t, log, "whole")
	torn, _ := appendText(t, log, "torn")
	if err := os.Truncate(segmentFile(dir, 1), torn.Offset+torn.Length-1); err != nil {
		t.Fatal(err)
	}
	recovered, texts, err := reopenReplaying(dir, segment.Options{Checkpoint: checkpoint})
	if err != nil {
		t.Fatal(err)
	}
	wantTexts(t, texts, "whole")
	appendText(t, recovered, "after")
	wantTexts(t, scanned(t, recovered), "indexed", "whole", "after")
	if err := errors.Join(recovered.Verify(), recovered.Close()); err != nil {
		t.Fatal(err)
	}
}

func TestOpenRepairsATornTailThatWasAlreadyIndexed(t *testing.T) {
	dir := t.TempDir()
	log := open(t, dir, segment.Options{})
	appendText(t, log, "whole")
	torn, checkpoint := appendText(t, log, "torn")
	if err := os.Truncate(segmentFile(dir, 1), torn.Offset+3); err != nil {
		t.Fatal(err)
	}
	repaired := open(t, dir, segment.Options{Checkpoint: checkpoint})
	appendText(t, repaired, "after")
	wantTexts(t, scanned(t, repaired), "whole", "after")
}

func TestReplayDiscardsATrailingRecordWithABadChecksum(t *testing.T) {
	dir := t.TempDir()
	log := open(t, dir, segment.Options{})
	appendText(t, log, "whole")
	bad, _ := appendText(t, log, "bad")
	flipByte(t, segmentFile(dir, 1), bad.Offset+bad.Length-1)
	recovered, texts, err := reopenReplaying(dir, segment.Options{})
	if err != nil {
		t.Fatal(err)
	}
	wantTexts(t, texts, "whole")
	wantTexts(t, scanned(t, recovered), "whole")
	if err := recovered.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestReplayRefusesABadChecksumThatRecordsFollow(t *testing.T) {
	dir := t.TempDir()
	log := open(t, dir, segment.Options{})
	bad, _ := appendText(t, log, "bad")
	appendText(t, log, "later")
	flipByte(t, segmentFile(dir, 1), bad.Offset+bad.Length-1)
	_, _, err := reopenReplaying(dir, segment.Options{})
	if !errors.Is(err, segment.ErrCorrupt) {
		t.Errorf("open = %v, want ErrCorrupt so that the later record is not dropped", err)
	}
}

func TestReplayRefusesACorruptLengthThatRecordsFollow(t *testing.T) {
	const compressedLengthThirdByte = 16
	dir := t.TempDir()
	log := open(t, dir, segment.Options{})
	bad, _ := appendText(t, log, "bad")
	appendText(t, log, "later")
	flipByte(t, segmentFile(dir, 1), bad.Offset+compressedLengthThirdByte)
	_, _, err := reopenReplaying(dir, segment.Options{})
	if !errors.Is(err, segment.ErrTorn) {
		t.Errorf("open = %v, want ErrTorn and no discard, because the file holds every committed byte", err)
	}
}

func TestReadRejectsACorruptRecord(t *testing.T) {
	dir := t.TempDir()
	log := open(t, dir, segment.Options{})
	at, _ := appendText(t, log, "text")
	flipByte(t, segmentFile(dir, 1), at.Offset+at.Length-1)
	err := log.Read(at, func(segment.Record) error {
		t.Error("a corrupt record reached the caller")
		return nil
	})
	if !errors.Is(err, segment.ErrCorrupt) {
		t.Errorf("read = %v, want ErrCorrupt", err)
	}
}

func TestVerifyFindsAChangedSegment(t *testing.T) {
	dir := t.TempDir()
	log := open(t, dir, segment.Options{})
	at, _ := appendText(t, log, "text")
	if err := log.Verify(); err != nil {
		t.Fatalf("verify of an untouched log: %v", err)
	}
	flipByte(t, segmentFile(dir, 1), at.Offset)
	if err := log.Verify(); !errors.Is(err, segment.ErrCorrupt) {
		t.Errorf("verify = %v, want ErrCorrupt", err)
	}
}

func TestOpenRejectsACorruptManifest(t *testing.T) {
	dir := t.TempDir()
	log := open(t, dir, segment.Options{})
	appendText(t, log, "text")
	flipByte(t, filepath.Join(dir, "manifests", "MANIFEST-000001"), 2)
	if _, err := segment.Open(dir, segment.Options{}); !errors.Is(err, segment.ErrCorrupt) {
		t.Errorf("open = %v, want ErrCorrupt", err)
	}
}

func TestOpenRejectsACurrentThatNamesManifestZero(t *testing.T) {
	dir := t.TempDir()
	log := open(t, dir, segment.Options{})
	appendText(t, log, "text")
	if err := os.WriteFile(filepath.Join(dir, "manifests", "CURRENT"), []byte("MANIFEST-000000"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := segment.Open(dir, segment.Options{}); !errors.Is(err, segment.ErrCorrupt) {
		t.Errorf("open = %v, want ErrCorrupt and no empty log over committed records", err)
	}
}

func TestFullSegmentsRollOverAndReplayInOrder(t *testing.T) {
	dir := t.TempDir()
	options := segment.Options{SegmentBytes: 1}
	log := open(t, dir, options)
	_, checkpoint := appendText(t, log, "a")
	second, _ := appendText(t, log, "b")
	third, _ := appendText(t, log, "c")
	if second.Segment != 2 || third.Segment != 3 {
		t.Fatalf("segments = %d, %d, want 2, 3", second.Segment, third.Segment)
	}
	wantTexts(t, scanned(t, log), "a", "b", "c")
	options.Checkpoint = checkpoint
	replayed, texts, err := reopenReplaying(dir, options)
	if err != nil {
		t.Fatal(err)
	}
	wantTexts(t, texts, "b", "c")
	if err := errors.Join(replayed.Verify(), replayed.Close()); err != nil {
		t.Fatal(err)
	}
}

func TestLogsSharingADirectoryKeepEveryRecord(t *testing.T) {
	dir := t.TempDir()
	logs := []*segment.Log{open(t, dir, segment.Options{}), open(t, dir, segment.Options{})}
	var want []string
	var writers sync.WaitGroup
	for writer, log := range logs {
		for i := range 10 {
			text := fmt.Sprintf("%d-%d", writer, i)
			want = append(want, text)
			writers.Go(func() {
				if _, _, err := log.Append(1, 0, []byte(text)); err != nil {
					t.Errorf("append %s: %v", text, err)
				}
			})
		}
	}
	writers.Wait()
	got := scanned(t, logs[0])
	slices.Sort(got)
	slices.Sort(want)
	wantTexts(t, got, want...)
	if err := logs[0].Verify(); err != nil {
		t.Errorf("verify after shared writes: %v", err)
	}
}

func TestReplayKeepsTheOldestRetainedCheckpointWhenItRepairsTheTail(t *testing.T) {
	const appends, oldestRetained = 12, 5
	dir := t.TempDir()
	log := open(t, dir, segment.Options{})
	var last segment.Location
	for i := range appends {
		last, _ = appendText(t, log, fmt.Sprint(i))
	}
	if _, err := os.Stat(filepath.Join(dir, "manifests", fmt.Sprintf("MANIFEST-%06d", oldestRetained-1))); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stat = %v, want the manifest before the checkpoint pruned already", err)
	}
	if err := os.Truncate(segmentFile(dir, 1), last.Offset+last.Length-1); err != nil {
		t.Fatal(err)
	}
	recovered, texts, err := reopenReplaying(dir, segment.Options{Checkpoint: oldestRetained})
	if err != nil {
		t.Fatal(err)
	}
	wantTexts(t, texts, "5", "6", "7", "8", "9", "10")
	if err := recovered.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestManifestReportsTheLastCommittedWrite(t *testing.T) {
	log := open(t, t.TempDir(), segment.Options{SegmentBytes: 1})
	appendText(t, log, "first")
	at, number := appendText(t, log, "second")
	manifest, err := log.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Number != number || len(manifest.Segments) != 2 {
		t.Fatalf("manifest %d with %d segments, want %d with 2", manifest.Number, len(manifest.Segments), number)
	}
	if tail := manifest.Segments[1]; tail.ID != at.Segment || tail.Watermark != at.Offset+at.Length {
		t.Errorf("tail = segment %d to %d, want segment %d to %d", tail.ID, tail.Watermark, at.Segment, at.Offset+at.Length)
	}
}

func TestReadersSucceedWhileWritersPublishManifests(t *testing.T) {
	const writerCount, appendsEach = 4, 25
	log := open(t, t.TempDir(), segment.Options{SegmentBytes: 256})
	first, _ := appendText(t, log, "first")
	readers := map[string]func() error{
		"Read": func() error { return log.Read(first, func(segment.Record) error { return nil }) },
		"Scan": func() error {
			return log.Scan(segment.Location{}, func(segment.Location, segment.Record) error { return nil })
		},
		"Manifest": func() error {
			_, err := log.Manifest()
			return err
		},
		"Verify": log.Verify,
	}
	var writers, reading sync.WaitGroup
	written := make(chan struct{})
	for name, read := range readers {
		reading.Go(func() {
			for {
				if err := read(); err != nil {
					t.Errorf("%s during writes: %v", name, err)
					return
				}
				select {
				case <-written:
					return
				default:
				}
			}
		})
	}
	for range writerCount {
		writers.Go(func() {
			for range appendsEach {
				if _, _, err := log.Append(1, 0, []byte("more")); err != nil {
					t.Errorf("append: %v", err)
				}
			}
		})
	}
	writers.Wait()
	close(written)
	reading.Wait()
	if got := len(scanned(t, log)); got != 1+writerCount*appendsEach {
		t.Errorf("%d records, want %d", got, 1+writerCount*appendsEach)
	}
}

func TestAReadOnlyLogRefusesWrites(t *testing.T) {
	log, err := segment.Open(t.TempDir(), segment.Options{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := log.Append(1, 0, []byte("x")); !errors.Is(err, segment.ErrReadOnly) {
		t.Fatalf("append = %v, want ErrReadOnly", err)
	}
}

func benchmarkPayload() []byte {
	return bytes.Repeat([]byte("endmin segment record "), 200)
}

func BenchmarkAppend(b *testing.B) {
	log := open(b, b.TempDir(), segment.Options{})
	payload := benchmarkPayload()
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := log.Append(1, 0, payload); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkScan(b *testing.B) {
	log := open(b, b.TempDir(), segment.Options{})
	payload := benchmarkPayload()
	const records = 1000
	if _, err := log.Write(func(batch *segment.Batch) error {
		for range records {
			if _, err := batch.Append(1, 0, payload); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		b.Fatal(err)
	}
	visit := func(segment.Location, segment.Record) error { return nil }
	b.SetBytes(int64(records * len(payload)))
	b.ReportAllocs()
	for b.Loop() {
		if err := log.Scan(segment.Location{}, visit); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkReadAt(b *testing.B) {
	log := open(b, b.TempDir(), segment.Options{})
	payload := benchmarkPayload()
	var at segment.Location
	if _, err := log.Write(func(batch *segment.Batch) error {
		for range 1000 {
			location, err := batch.Append(1, 0, payload)
			if err != nil {
				return err
			}
			at = location
		}
		return nil
	}); err != nil {
		b.Fatal(err)
	}
	visit := func(segment.Record) error { return nil }
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	for b.Loop() {
		if err := log.Read(at, visit); err != nil {
			b.Fatal(err)
		}
	}
}
