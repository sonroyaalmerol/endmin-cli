package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"runtime"
	"testing"
	"unsafe"

	"github.com/sonroyaalmerol/endmin-cli/internal/raceflag"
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

func bestAllocsPerRun(runs, attempts int, f func()) float64 {
	procs := runtime.GOMAXPROCS(0)
	defer runtime.GOMAXPROCS(procs)
	best := testing.AllocsPerRun(runs, f)
	for i := 1; i < attempts; i++ {
		if got := testing.AllocsPerRun(runs, f); got < best {
			best = got
		}
	}
	return best
}

func TestZeroCopyInboundNotification(t *testing.T) {
	skipUnderRace(t)
	line := benchNotificationLine(1 << 20)
	var delivered SessionUpdateEnvelope
	agent := &Agent{handler: ClientHandlers{Update: func(_ context.Context, envelope SessionUpdateEnvelope) {
		delivered = envelope
	}}}
	c := &Conn{ctx: context.Background(), pending: map[int64]chan callResult{}, notifies: agent.handleNotification}
	for range 10 {
		delivered = SessionUpdateEnvelope{}
		c.handleLine(line)
		if len(delivered.Update.Raw) == 0 {
			t.Fatal("update not delivered")
		}
		if !aliasedBytes(line, delivered.Update.Raw) {
			t.Fatal("session update raw does not alias the inbound line")
		}
	}
	allocs := bestAllocsPerRun(20, 3, func() {
		c.handleLine(line)
	})
	if allocs > 8 {
		t.Fatalf("notification handleLine allocations = %v per op, want <= 8", allocs)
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
	for range 10 {
		c.mu.Lock()
		c.pending[1] = ch
		c.mu.Unlock()
		c.handleLine(line)
		result := <-ch
		if result.err != nil {
			t.Fatal(result.err)
		}
		if !aliasedBytes(line, result.result) {
			t.Fatal("response result does not alias the inbound line")
		}
	}
	allocs := bestAllocsPerRun(20, 3, func() {
		c.mu.Lock()
		c.pending[1] = ch
		c.mu.Unlock()
		c.handleLine(line)
		<-ch
	})
	if allocs > 4 {
		t.Fatalf("response handleLine allocations = %v per op, want <= 4", allocs)
	}
}

func TestZeroCopyInboundRequest(t *testing.T) {
	skipUnderRace(t)
	drainBufferPool()
	t.Cleanup(drainBufferPool)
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
	for range 10 {
		delivered = nil
		c.handleLine(line)
		c.wg.Wait()
		releaseBuffer(<-c.writeCh)
		if !aliasedBytes(line, delivered) {
			t.Fatal("request params do not alias the inbound line")
		}
	}
	allocs := bestAllocsPerRun(20, 3, func() {
		c.handleLine(line)
		c.wg.Wait()
		releaseBuffer(<-c.writeCh)
	})
	if allocs > 12 {
		t.Fatalf("request handleLine allocations = %v per op, want <= 12", allocs)
	}
}

func TestZeroCopyEncodeEnvelope(t *testing.T) {
	skipUnderRace(t)
	drainBufferPool()
	t.Cleanup(drainBufferPool)
	env := outbound{JSONRPC: "2.0", Method: MethodWriteTextFile, Params: benchRawParams(1 << 20)}
	buf, err := encodeEnvelope(env)
	if err != nil {
		t.Fatal(err)
	}
	encoded := buf.Len()
	pooled := buf
	capacity := buf.Cap()
	releaseBuffer(buf)
	if retained, _ := pooledBytes(); retained == 0 {
		t.Fatal("encode buffer was not retained by the pool")
	}
	for range 10 {
		next, err := encodeEnvelope(env)
		if err != nil {
			t.Fatal(err)
		}
		if next != pooled {
			t.Fatal("encodeEnvelope did not reuse the pooled buffer")
		}
		if next.Cap() != capacity {
			t.Fatalf("encode buffer capacity = %d, want %d", next.Cap(), capacity)
		}
		if next.Len() != encoded {
			t.Fatalf("encoded length = %d, want %d", next.Len(), encoded)
		}
		releaseBuffer(next)
	}
	allocs := bestAllocsPerRun(100, 3, func() {
		buf, err := encodeEnvelope(env)
		if err != nil {
			t.Fatal(err)
		}
		releaseBuffer(buf)
	})
	if allocs != 0 {
		t.Fatalf("encodeEnvelope allocations = %v per op, want 0", allocs)
	}
}

func TestRingBufferWriteZeroAllocs(t *testing.T) {
	skipUnderRace(t)
	ring := newRingBuffer(stderrLimit)
	payload := textPayload(1 << 10)
	if _, err := ring.Write(payload); err != nil {
		t.Fatal(err)
	}
	data := unsafe.SliceData(ring.buf)
	for range 100 {
		if _, err := ring.Write(payload); err != nil {
			t.Fatal(err)
		}
	}
	if unsafe.SliceData(ring.buf) != data {
		t.Fatal("ring buffer reallocated during writes")
	}
	if len(ring.buf) != stderrLimit || cap(ring.buf) != stderrLimit {
		t.Fatalf("ring buffer len/cap = %d/%d, want %d", len(ring.buf), cap(ring.buf), stderrLimit)
	}
	allocs := bestAllocsPerRun(100, 3, func() {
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
		kind, err := updateKind(update)
		if err != nil {
			t.Fatal(err)
		}
		data := unsafe.StringData(kind)
		for range 10 {
			got, err := updateKind(update)
			if err != nil {
				t.Fatal(err)
			}
			if unsafe.StringData(got) != data {
				t.Fatalf("updateKind(%q) allocated a new kind string", update)
			}
		}
		allocs := bestAllocsPerRun(100, 3, func() {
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
	if err := json.Unmarshal(line, &env); err != nil {
		t.Fatal(err)
	}
	data := unsafe.StringData(string(env.Method))
	for range 10 {
		if err := json.Unmarshal(line, &env); err != nil {
			t.Fatal(err)
		}
		if string(env.Method) != MethodSessionUpdate {
			t.Fatalf("method = %q", env.Method)
		}
		if unsafe.StringData(string(env.Method)) != data {
			t.Fatal("known method decode allocated a new method string")
		}
	}
	allocs := bestAllocsPerRun(100, 3, func() {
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
