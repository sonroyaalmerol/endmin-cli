package segment

import (
	"errors"
	"maps"
	"os"
	"runtime"
	"sync"
	"testing"
	"time"
)

func openSmall(t *testing.T) *Log {
	t.Helper()
	log, err := Open(t.TempDir(), Options{SegmentBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := log.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	return log
}

func appendRecord(t *testing.T, log *Log) Location {
	t.Helper()
	at, _, err := log.Append(1, 0, []byte("text"))
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func TestReadsRacingARetirementLeaveNoReaderBehind(t *testing.T) {
	const segments, readersPerSegment = 100, 4
	log := openSmall(t)
	var written []Location
	var ids []uint64
	for range segments + 1 {
		at := appendRecord(t, log)
		written = append(written, at)
		ids = append(ids, at.Segment)
	}
	sealed := ids[:segments]
	stop := make(chan struct{})
	var readers, started sync.WaitGroup
	for range readersPerSegment {
		started.Add(1)
		readers.Go(func() {
			started.Done()
			for {
				for _, at := range written[:segments] {
					select {
					case <-stop:
						return
					default:
					}
					err := log.Read(at, func(Record) error { return nil })
					if err != nil && !errors.Is(err, ErrRetired) {
						t.Errorf("read segment %d: %v, expected the record or ErrRetired", at.Segment, err)
						return
					}
				}
			}
		})
	}
	started.Wait()

	err := log.Retire(sealed)
	close(stop)
	readers.Wait()

	if err != nil {
		t.Fatalf("retire: %v", err)
	}
	log.readersMu.Lock()
	defer log.readersMu.Unlock()
	held := maps.Clone(log.readers)
	delete(held, ids[segments])
	if len(held) != 0 {
		t.Fatalf("%d retired segments are still held open, expected none besides the tail", len(held))
	}
}

type stalledFile struct {
	segmentFile
	stall           sync.Once
	entered, resume chan struct{}
	closed          bool
}

func (f *stalledFile) ReadAt(into []byte, offset int64) (int, error) {
	f.stall.Do(func() {
		close(f.entered)
		<-f.resume
	})
	return f.segmentFile.ReadAt(into, offset)
}

func (f *stalledFile) Close() error {
	f.closed = true
	return f.segmentFile.Close()
}

func removalWaitsOrEnded(t *testing.T, log *Log, ended <-chan struct{}) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-ended:
			return
		default:
		}
		if !log.removalMu.TryRLock() {
			return
		}
		log.removalMu.RUnlock()
		runtime.Gosched()
	}
	t.Fatal("the retirement neither ended nor waited for the read")
}

func retireDuringRead(t *testing.T, log *Log, reading, retiring uint64, read func() error) error {
	t.Helper()
	file, err := log.reader(reading)
	if err != nil {
		t.Fatal(err)
	}
	stalled := &stalledFile{segmentFile: file, entered: make(chan struct{}), resume: make(chan struct{})}
	log.readers[reading] = stalled

	var readErr, retireErr error
	var inFlight sync.WaitGroup
	inFlight.Go(func() { readErr = read() })
	<-stalled.entered
	if log.removalMu.TryLock() {
		t.Fatal("a removal could start during a read, expected the read to hold it off")
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		retireErr = log.Retire([]uint64{retiring})
	}()
	removalWaitsOrEnded(t, log, ended)
	_, statErr := os.Stat(log.segmentPath(retiring))
	close(stalled.resume)
	inFlight.Wait()
	<-ended

	if statErr != nil {
		t.Fatalf("stat during the read: %v, expected the segment to stay until the read returns", statErr)
	}
	if retireErr != nil {
		t.Fatalf("retire: %v", retireErr)
	}
	if reading == retiring && !stalled.closed {
		t.Fatal("the retired segment was never closed, expected the retirement to close it")
	}
	return readErr
}

func TestASegmentStaysOpenUntilItsReadInFlightReturns(t *testing.T) {
	log := openSmall(t)
	at := appendRecord(t, log)
	appendRecord(t, log)

	err := retireDuringRead(t, log, at.Segment, at.Segment, func() error {
		return log.Read(at, func(Record) error { return nil })
	})

	if err != nil {
		t.Fatalf("read: %v, expected the record", err)
	}
}

func TestASegmentStaysOpenUntilItsScanInFlightReturns(t *testing.T) {
	log := openSmall(t)
	at := appendRecord(t, log)
	appendRecord(t, log)

	err := retireDuringRead(t, log, at.Segment, at.Segment, func() error {
		return log.ScanSegment(at.Segment, func(Location, Record) error { return nil })
	})

	if err != nil {
		t.Fatalf("scan: %v, expected the record", err)
	}
}

func TestASegmentStaysOpenUntilItsVerificationInFlightReturns(t *testing.T) {
	log := openSmall(t)
	at := appendRecord(t, log)
	appendRecord(t, log)

	err := retireDuringRead(t, log, at.Segment, at.Segment, log.Verify)

	if err != nil {
		t.Fatalf("verify: %v, expected the segment to verify", err)
	}
}

func TestVerifyReportsASegmentRetiredBeforeItWasHashed(t *testing.T) {
	log := openSmall(t)
	first := appendRecord(t, log)
	second := appendRecord(t, log)
	appendRecord(t, log)

	err := retireDuringRead(t, log, first.Segment, second.Segment, log.Verify)

	if !errors.Is(err, ErrRetired) {
		t.Fatalf("verify: %v, expected ErrRetired", err)
	}
}

func TestAScanVisitorCanRetireTheSegmentBeingScanned(t *testing.T) {
	log := openSmall(t)
	var at Location
	if _, err := log.Write(func(batch *Batch) (err error) {
		if at, err = batch.Append(1, 0, []byte("first")); err != nil {
			return err
		}
		_, err = batch.Append(1, 0, []byte("second"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	appendRecord(t, log)

	err := log.ScanSegment(at.Segment, func(Location, Record) error {
		return log.Retire([]uint64{at.Segment})
	})

	if !errors.Is(err, ErrRetired) {
		t.Fatalf("scan: %v, expected ErrRetired for the records left behind", err)
	}
}
