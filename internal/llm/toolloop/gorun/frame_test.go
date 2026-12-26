package gorun

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
)

func wireFrame(t *testing.T, kind frameKind, payload []byte) []byte {
	t.Helper()
	var wire bytes.Buffer
	if err := (&frameWriter{w: &wire}).send(kind, "", payload); err != nil {
		t.Fatal(err)
	}
	return wire.Bytes()
}

func writeInPieces(t *testing.T, sink *frameSink, wire []byte, size int) {
	t.Helper()
	for len(wire) > 0 {
		n := min(size, len(wire))
		if _, err := sink.Write(wire[:n]); err != nil {
			t.Fatal(err)
		}
		wire = wire[n:]
	}
}

func TestFrameSinkReadsAHeaderSplitAcrossWrites(t *testing.T) {
	var out bytes.Buffer
	writeInPieces(t, &frameSink{stdout: &out}, wireFrame(t, frameStdout, []byte("hello")), 1)
	if out.String() != "hello" {
		t.Fatalf("stdout = %q, want hello from a frame written one byte at a time", out.String())
	}
}

func TestFrameSinkJoinsACallPayloadSplitAcrossWrites(t *testing.T) {
	calls := make(chan []byte, 1)
	wire := wireFrame(t, frameCall, []byte("0123456789"))
	sink := &frameSink{calls: calls}
	writeInPieces(t, sink, wire[:frameHead], frameHead)
	writeInPieces(t, sink, wire[frameHead:], 3)
	if got := string(<-calls); got != "0123456789" {
		t.Fatalf("call = %q, want the whole payload written three bytes at a time", got)
	}
}

func TestFrameSinkKeepsATempDirSplitAcrossWrites(t *testing.T) {
	sink := &frameSink{}
	writeInPieces(t, sink, wireFrame(t, frameTemp, []byte("/tmp/script-1")), 3)
	if sink.temp != "/tmp/script-1" {
		t.Fatalf("temp = %q, want the whole path written three bytes at a time", sink.temp)
	}
}

func TestFrameSinkRefusesASecondTempDir(t *testing.T) {
	sink := &frameSink{}
	writeInPieces(t, sink, wireFrame(t, frameTemp, []byte("first")), frameHead)
	_, err := sink.Write(wireFrame(t, frameTemp, []byte("second")))
	if !errors.Is(err, errFrame) || sink.temp != "first" {
		t.Fatalf("temp = %q, err = %v, want the first path kept and %v", sink.temp, err, errFrame)
	}
}

func TestFrameSinkRefusesAnUnknownFrameKind(t *testing.T) {
	_, err := (&frameSink{}).Write(wireFrame(t, frameTemp+1, []byte("x")))
	if !errors.Is(err, errFrame) {
		t.Fatalf("err = %v, want %v for an unknown frame kind", err, errFrame)
	}
}

func TestFrameSinkRefusesACallOverTheLimit(t *testing.T) {
	head := binary.BigEndian.AppendUint32([]byte{byte(frameCall)}, maxCallBytes+1)
	_, err := (&frameSink{}).Write(head)
	if !errors.Is(err, errFrame) {
		t.Fatalf("err = %v, want %v for a call one byte over the limit", err, errFrame)
	}
}

func TestFrameSinkAcceptsACallAtTheLimit(t *testing.T) {
	calls := make(chan []byte, 1)
	writeInPieces(t, &frameSink{calls: calls}, wireFrame(t, frameCall, make([]byte, maxCallBytes)), maxCallBytes)
	if got := len(<-calls); got != maxCallBytes {
		t.Fatalf("call length = %d, want %d", got, maxCallBytes)
	}
}

func appended(t *testing.T, limit int, first, more string) *process.CapWriter {
	t.Helper()
	stderr := &process.CapWriter{Limit: limit}
	if _, err := io.WriteString(stderr, first); err != nil {
		t.Fatal(err)
	}
	if err := appendStderr(stderr, more); err != nil {
		t.Fatal(err)
	}
	return stderr
}

func TestAppendedStderrStartsOnItsOwnLine(t *testing.T) {
	if got := appended(t, 64, "warned", "killed").String(); got != "warned\nkilled" {
		t.Fatalf("stderr = %q, want a newline between the parts", got)
	}
}

func TestAppendedStderrAfterANewlineAddsNoBlankLine(t *testing.T) {
	if got := appended(t, 64, "warned\n", "killed").String(); got != "warned\nkilled" {
		t.Fatalf("stderr = %q, want no second newline", got)
	}
}

func TestAppendingNothingLeavesStderrAsItIs(t *testing.T) {
	if got := appended(t, 64, "warned", "").String(); got != "warned" {
		t.Fatalf("stderr = %q, want it unchanged", got)
	}
}

func TestAppendedStderrIsCappedAndMarkedDropped(t *testing.T) {
	stderr := appended(t, 8, "warned", "killed")
	if stderr.String() != "warned\nk" || !stderr.Dropped {
		t.Fatalf("stderr = %q dropped %v, want 8 bytes marked dropped", stderr.String(), stderr.Dropped)
	}
}

func BenchmarkFrameRoundTrip(b *testing.B) {
	payload := bytes.Repeat([]byte("x"), pumpChunkBytes)
	var wire bytes.Buffer
	writer := &frameWriter{w: &wire}
	reader := &frameReader{r: &wire}
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	for b.Loop() {
		if err := writer.send(frameReply, "", payload); err != nil {
			b.Fatal(err)
		}
		if _, err := reader.next(frameReply); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkFrameSink(b *testing.B) {
	var wire bytes.Buffer
	writer := &frameWriter{w: &wire}
	if err := writer.send(frameStdout, "", bytes.Repeat([]byte("x"), pumpChunkBytes)); err != nil {
		b.Fatal(err)
	}
	sink := &frameSink{stdout: io.Discard}
	b.SetBytes(int64(wire.Len()))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := sink.Write(wire.Bytes()); err != nil {
			b.Fatal(err)
		}
	}
}
