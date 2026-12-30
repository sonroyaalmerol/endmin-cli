package packed_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/packed"
)

func TestUnpackAppendsWhatWasPacked(t *testing.T) {
	for _, payload := range []string{"", "text", string(bytes.Repeat([]byte("line\n"), 100_000))} {
		held, err := packed.Pack([]byte(payload))
		must.OK(t, err)
		got, err := packed.Unpack([]byte("before "), held)
		if err != nil || string(got) != "before "+payload {
			t.Fatalf("unpacked %d bytes, %v; want the %d packed", len(got), err, len(payload))
		}
	}
}

func TestADamagedPayloadIsReported(t *testing.T) {
	held, err := packed.Pack([]byte("some text"))
	must.OK(t, err)
	held[len(held)-1] ^= 1
	for name, bad := range map[string][]byte{"changed": held, "missing": nil} {
		if _, err := packed.Unpack(nil, bad); !errors.Is(err, packed.ErrCorrupt) {
			t.Errorf("%s: %v, want ErrCorrupt", name, err)
		}
	}
}

func TestAPayloadPastTheLimitIsRefused(t *testing.T) {
	if _, err := packed.Pack(make([]byte, packed.MaxBytes+1)); !errors.Is(err, packed.ErrTooLarge) {
		t.Fatalf("pack = %v, want ErrTooLarge", err)
	}
}

func BenchmarkUnpack(b *testing.B) {
	held, err := packed.Pack(bytes.Repeat([]byte(`{"type":"message","text":"hello"}`), 1<<15))
	must.OK(b, err)
	var into []byte
	b.ReportAllocs()
	b.SetBytes(1 << 20)
	for b.Loop() {
		if into, err = packed.Unpack(into[:0], held); err != nil {
			b.Fatal(err)
		}
	}
}
