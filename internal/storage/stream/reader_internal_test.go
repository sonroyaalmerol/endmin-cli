package stream

import (
	"io"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

func twoRecordReader(t *testing.T, size int64) *reader {
	t.Helper()
	log, err := Open(t.TempDir())
	must.OK(t, err)
	t.Cleanup(func() {
		if err := log.Close(); err != nil {
			t.Error(err)
		}
	})
	id := ID{Family: "test", Key: "a"}
	if err := log.Update(func(w Writer) error {
		_, err := w.Append(id, make([]byte, 2*chunkBytes), time.Unix(1, 0))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	content, err := log.Reader(id, size)
	must.OK(t, err)
	out, ok := content.(*reader)
	if !ok || len(out.chunks) != 2 {
		t.Fatalf("reader = %#v, want one over two chunks", content)
	}
	return out
}

func TestAReadOfExactlyItsSizeGivesItsBufferBack(t *testing.T) {
	content := twoRecordReader(t, chunkBytes/2)
	if _, err := io.ReadFull(content, make([]byte, chunkBytes/2)); err != nil {
		t.Fatal(err)
	}
	if content.buffer != nil {
		t.Fatal("the buffer is still held, want it pooled once the size is read")
	}
}

func TestAFailedReadGivesItsBufferBack(t *testing.T) {
	content := twoRecordReader(t, 2*chunkBytes)
	content.chunks[1].seq += 100
	if _, err := io.Copy(io.Discard, content); err == nil {
		t.Fatal("read succeeded, want the missing chunk reported")
	}
	if content.buffer != nil {
		t.Fatal("the buffer is still held, want it pooled after the failure")
	}
}
