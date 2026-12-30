package execrun

import (
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

func TestPumpLinesChunksLongLineWithoutLosingBytes(t *testing.T) {
	long := strings.Repeat("abcde", (400<<10)/5)
	var lines []string
	pumpLines(strings.NewReader("head\n"+long+"\n"+"tail"), &streamState{}, func(line string) {
		lines = append(lines, line)
	})
	if len(lines) < 3 || lines[0] != "head" || lines[len(lines)-1] != "tail" {
		t.Fatalf("lines = %q, want head first, chunks of the long line, and tail last", lines)
	}
	chunks := lines[1 : len(lines)-1]
	reassembled := strings.Join(chunks, "")
	if reassembled != long {
		t.Fatalf("reassembled %d bytes, want %d bytes without loss", len(reassembled), len(long))
	}
	for _, chunk := range chunks[:len(chunks)-1] {
		if len(chunk) != maxPendingLine {
			t.Fatalf("chunk = %d bytes, want %d", len(chunk), maxPendingLine)
		}
	}
	if last := chunks[len(chunks)-1]; len(last) == 0 || len(last) > maxPendingLine {
		t.Fatalf("last chunk = %d bytes, want between 1 and %d", len(last), maxPendingLine)
	}
}

func TestActivityReaderResetsIdleTimerWhileBytesArrive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const idle = time.Second
		var expired atomic.Bool
		act := newActivity(idle, func() { expired.Store(true) })
		defer act.stop()
		pr, pw := io.Pipe()
		tailDone := make(chan struct{})
		go func() {
			pumpTail(act.reader(pr), &streamState{})
			close(tailDone)
		}()
		writeErr := make(chan error, 1)
		go func() {
			for range 6 {
				time.Sleep(idle / 2)
				if _, err := pw.Write([]byte("tick\n")); err != nil {
					writeErr <- err
					return
				}
			}
			writeErr <- nil
		}()
		must.OK(t, <-writeErr)
		_ = pw.Close()
		<-tailDone
		if expired.Load() {
			t.Fatal("activity expired although periodic writes kept arriving")
		}
		time.Sleep(idle - time.Nanosecond)
		synctest.Wait()
		if expired.Load() {
			t.Fatal("activity expired before the idle window passed after the last write")
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		if !expired.Load() {
			t.Fatal("activity did not expire after the idle window passed with no writes")
		}
	})
}
