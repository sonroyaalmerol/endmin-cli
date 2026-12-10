package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"unsafe"

	"github.com/sonroyaalmerol/snry-agy/internal/raceflag"
)

func aliasedBytes(line, part []byte) bool {
	if len(line) == 0 || len(part) == 0 {
		return false
	}
	start := uintptr(unsafe.Pointer(unsafe.SliceData(line)))
	end := start + uintptr(len(line))
	pos := uintptr(unsafe.Pointer(unsafe.SliceData(part)))
	return pos >= start && pos+uintptr(len(part)) <= end
}

func skipUnderRace(t *testing.T) {
	t.Helper()
	if raceflag.Enabled {
		t.Skip("sync.Pool is unreliable under -race")
	}
}

func TestZeroCopyInboundNotification(t *testing.T) {
	skipUnderRace(t)
	line := benchNotificationLine(1 << 20)
	var delivered SessionUpdateEnvelope
	agent := &Agent{handler: ClientHandlers{Update: func(_ context.Context, envelope SessionUpdateEnvelope) {
		delivered = envelope
	}}}
	c := &Conn{ctx: context.Background(), pending: map[int64]chan callResult{}, notifies: agent.handleNotification}
	c.handleLine(line)
	if len(delivered.Update.Raw) == 0 {
		t.Fatal("update not delivered")
	}
	if !aliasedBytes(line, delivered.Update.Raw) {
		t.Fatal("session update raw does not alias the inbound line")
	}
	result := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			c.handleLine(line)
		}
	})
	if got := result.AllocedBytesPerOp(); got >= 64<<10 {
		t.Fatalf("notification handleLine allocated %d bytes per op, want < %d", got, 64<<10)
	}
}

func TestZeroCopyInboundResponse(t *testing.T) {
	skipUnderRace(t)
	line := benchResponseLine(1 << 20)
	ch := make(chan callResult, 1)
	c := &Conn{ctx: context.Background(), pending: map[int64]chan callResult{1: ch}}
	c.handleLine(line)
	delivered := <-ch
	if delivered.err != nil {
		t.Fatal(delivered.err)
	}
	if !aliasedBytes(line, delivered.result) {
		t.Fatal("response result does not alias the inbound line")
	}
	result := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			c.mu.Lock()
			c.pending[1] = ch
			c.mu.Unlock()
			c.handleLine(line)
			<-ch
		}
	})
	if got := result.AllocedBytesPerOp(); got >= 64<<10 {
		t.Fatalf("response handleLine allocated %d bytes per op, want < %d", got, 64<<10)
	}
}

func TestZeroCopyInboundRequest(t *testing.T) {
	skipUnderRace(t)
	line := benchRequestLine(1 << 20)
	var delivered json.RawMessage
	c := &Conn{
		ctx:     context.Background(),
		writeCh: make(chan *bytes.Buffer, 1),
		requests: func(_ context.Context, _ string, params json.RawMessage) (any, *RPCError) {
			delivered = params
			return struct{}{}, nil
		},
	}
	t.Cleanup(func() {
		for {
			select {
			case buf := <-c.writeCh:
				releaseBuffer(buf)
			default:
				return
			}
		}
	})
	c.handleLine(line)
	c.wg.Wait()
	releaseBuffer(<-c.writeCh)
	if !aliasedBytes(line, delivered) {
		t.Fatal("request params do not alias the inbound line")
	}
	result := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			c.handleLine(line)
			c.wg.Wait()
			releaseBuffer(<-c.writeCh)
		}
	})
	if got := result.AllocedBytesPerOp(); got >= 64<<10 {
		t.Fatalf("request handleLine allocated %d bytes per op, want < %d", got, 64<<10)
	}
}

func TestZeroCopyEncodeEnvelope(t *testing.T) {
	skipUnderRace(t)
	env := outbound{JSONRPC: "2.0", Method: MethodWriteTextFile, Params: benchRawParams(1 << 20)}
	buf, err := encodeEnvelope(env)
	if err != nil {
		t.Fatal(err)
	}
	encoded := buf.Len()
	releaseBuffer(buf)
	result := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(encoded))
		for b.Loop() {
			buf, err := encodeEnvelope(env)
			if err != nil {
				b.Fatal(err)
			}
			releaseBuffer(buf)
		}
	})
	if got := result.AllocedBytesPerOp(); got >= 1<<10 {
		t.Fatalf("encodeEnvelope allocated %d bytes per op, want < %d", got, 1<<10)
	}
	if got := result.AllocsPerOp(); got != 0 {
		t.Fatalf("encodeEnvelope allocations = %d per op, want 0", got)
	}
}

func TestRingBufferWriteZeroAllocs(t *testing.T) {
	skipUnderRace(t)
	ring := newRingBuffer(stderrLimit)
	payload := textPayload(1 << 10)
	allocs := testing.AllocsPerRun(100, func() {
		if _, err := ring.Write(payload); err != nil {
			t.Fatal(err)
		}
	})
	if allocs != 0 {
		t.Fatalf("ringBuffer.Write allocations = %v, want 0", allocs)
	}
}

func TestUpdateKindZeroAllocs(t *testing.T) {
	skipUnderRace(t)
	updates := [][]byte{
		[]byte(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hi"}}`),
		[]byte(`{"sessionUpdate":"tool_call_update","title":"a\"b","status":"completed"}`),
		[]byte(`{"sessionUpdate":"plan","entries":[{"content":"x","priority":"high"}]}`),
	}
	for _, update := range updates {
		allocs := testing.AllocsPerRun(100, func() {
			if _, err := updateKind(update); err != nil {
				t.Fatal(err)
			}
		})
		if allocs != 0 {
			t.Fatalf("updateKind(%q) allocations = %v, want 0", update, allocs)
		}
	}
}

func TestMethodDecodeZeroAllocs(t *testing.T) {
	skipUnderRace(t)
	line := []byte(`{"method":"session/update"}`)
	var env inbound
	allocs := testing.AllocsPerRun(100, func() {
		if err := json.Unmarshal(line, &env); err != nil {
			t.Fatal(err)
		}
		if string(env.Method) != MethodSessionUpdate {
			t.Fatalf("method = %q", env.Method)
		}
	})
	if allocs != 0 {
		t.Fatalf("known method decode allocations = %v, want 0", allocs)
	}
}

func TestMethodDecodeFallback(t *testing.T) {
	line := []byte(`{"method":"s\u0065ssion/update"}`)
	var env inbound
	if err := json.Unmarshal(line, &env); err != nil {
		t.Fatal(err)
	}
	if string(env.Method) != MethodSessionUpdate {
		t.Fatalf("method = %q", env.Method)
	}
	var unknown inbound
	if err := json.Unmarshal([]byte(`{"method":"custom/method"}`), &unknown); err != nil {
		t.Fatal(err)
	}
	if string(unknown.Method) != "custom/method" {
		t.Fatalf("method = %q", unknown.Method)
	}
	if !bytes.Equal(unknown.Params, nil) {
		t.Fatalf("params = %q", unknown.Params)
	}
}
