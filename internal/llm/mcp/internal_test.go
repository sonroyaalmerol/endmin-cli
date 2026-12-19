package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

var (
	idKeySink string
	writeSink error
)

func TestEnqueueRefusesCallsOnceStopped(t *testing.T) {
	s := &server{calls: map[string]*pendingCall{}, stopped: true}
	var cancel context.CancelFunc
	s.ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	call := &pendingCall{id: json.RawMessage(`1`), name: "late", args: json.RawMessage(`{}`)}
	s.enqueue(call)
	if call.ctx == nil || call.ctx.Err() == nil {
		t.Fatal("a call enqueued after Serve stopped must be cancelled")
	}
	if len(s.calls) != 0 || len(s.queue) != 0 || s.running != 0 {
		t.Fatalf("calls = %d queue = %d running = %d, want nothing scheduled", len(s.calls), len(s.queue), s.running)
	}
}

func TestIDKeyMatchesEscapedStrings(t *testing.T) {
	plain := idKey(json.RawMessage(`"a"`))
	escaped := idKey(json.RawMessage(`"\u0061"`))
	if plain != escaped {
		t.Fatalf("idKey(%q) = %q, idKey(%q) = %q, want the same key for one string", `"a"`, plain, `"\u0061"`, escaped)
	}
}

func TestIDKeyIgnoresWhitespaceAroundNumbers(t *testing.T) {
	if padded, plain := idKey(json.RawMessage(`  12 `)), idKey(json.RawMessage(`12`)); padded != plain {
		t.Fatalf("idKey(%q) = %q, idKey(%q) = %q, want the same key for one number", `  12 `, padded, `12`, plain)
	}
	if padded, plain := idKey(json.RawMessage(` -3.5 `)), idKey(json.RawMessage(`-3.5`)); padded != plain {
		t.Fatalf("idKey(%q) = %q, idKey(%q) = %q, want the same key for one number", ` -3.5 `, padded, `-3.5`, plain)
	}
}

func TestIDKeyKeepsNullApartFromStringNullAndZero(t *testing.T) {
	null := idKey(json.RawMessage(`null`))
	if text := idKey(json.RawMessage(`"null"`)); null == text {
		t.Fatalf("idKey(null) = %q and idKey(%q) = %q, want distinct keys", null, `"null"`, text)
	}
	if zero := idKey(json.RawMessage(`0`)); null == zero {
		t.Fatalf("idKey(null) = %q and idKey(0) = %q, want distinct keys", null, zero)
	}
}

func TestIDKeyKeepsBooleansApartFromStringsAndNumbers(t *testing.T) {
	yes := idKey(json.RawMessage(`true`))
	if text := idKey(json.RawMessage(`"true"`)); yes == text {
		t.Fatalf("idKey(true) = %q and idKey(%q) = %q, want distinct keys", yes, `"true"`, text)
	}
	if one := idKey(json.RawMessage(`1`)); yes == one {
		t.Fatalf("idKey(true) = %q and idKey(1) = %q, want distinct keys", yes, one)
	}
	no := idKey(json.RawMessage(`false`))
	if text := idKey(json.RawMessage(`"false"`)); no == text {
		t.Fatalf("idKey(false) = %q and idKey(%q) = %q, want distinct keys", no, `"false"`, text)
	}
}

func TestIDKeyCanonicalizesObjectKeys(t *testing.T) {
	first := idKey(json.RawMessage(`{"a":1,"b":2}`))
	second := idKey(json.RawMessage(`{"b":2, "a":1}`))
	if first != second {
		t.Fatalf("idKey(%q) = %q, idKey(%q) = %q, want the same key for one object", `{"a":1,"b":2}`, first, `{"b":2, "a":1}`, second)
	}
}

func TestIDKeyKeepsStringNumberApartFromNumber(t *testing.T) {
	text := idKey(json.RawMessage(`"123"`))
	number := idKey(json.RawMessage(`123`))
	if text == number {
		t.Fatalf("idKey(%q) = %q and idKey(%q) = %q, want distinct keys", `"123"`, text, `123`, number)
	}
}

func BenchmarkIDKeyString(b *testing.B) {
	raw := json.RawMessage(`"cli-12345"`)
	b.ReportAllocs()
	for b.Loop() {
		idKeySink = idKey(raw)
	}
}

func BenchmarkIDKeyNumber(b *testing.B) {
	raw := json.RawMessage(`12345`)
	b.ReportAllocs()
	for b.Loop() {
		idKeySink = idKey(raw)
	}
}

func BenchmarkServerWrite(b *testing.B) {
	s := &server{w: io.Discard}
	frame := response{JSONRPC: "2.0", ID: json.RawMessage(`1`), Result: callResult{Content: []contentBlock{{Type: "text", Text: strings.Repeat("x", 2048)}}}}
	b.ReportAllocs()
	for b.Loop() {
		writeSink = s.write(frame)
	}
}

type brokenPipe int

func (p brokenPipe) Write([]byte) (int, error) { return int(p), io.ErrClosedPipe }
func (brokenPipe) Close() error                { return nil }

func TestOnlyUnsentFramesCanBeRetried(t *testing.T) {
	for _, n := range []int{0, 1} {
		c := &Conn{done: make(chan struct{}), w: brokenPipe(n)}
		err := c.write("request")
		if !errors.Is(err, io.ErrClosedPipe) || errors.Is(err, ErrUnsent) != (n == 0) {
			t.Fatalf("wrote %d bytes: %v", n, err)
		}
		if err := c.write("next"); !errors.Is(err, ErrUnsent) {
			t.Fatalf("closed connection: %v", err)
		}
	}
}
