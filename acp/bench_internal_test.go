package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"testing"
)

var benchSizes = []int{1 << 10, 64 << 10, 1 << 20}

func benchSizeName(size int) string {
	switch size {
	case 1 << 10:
		return "1KiB"
	case 64 << 10:
		return "64KiB"
	case 1 << 20:
		return "1MiB"
	}
	return strconv.Itoa(size)
}

func textPayload(size int) []byte {
	return bytes.Repeat([]byte("a"), size)
}

func benchNotificationLine(size int) []byte {
	var buf bytes.Buffer
	buf.WriteString(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"session-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"`)
	buf.Write(textPayload(size))
	buf.WriteString(`"}}}}`)
	return buf.Bytes()
}

func benchResponseLine(size int) []byte {
	var buf bytes.Buffer
	buf.WriteString(`{"jsonrpc":"2.0","id":1,"result":{"content":"`)
	buf.Write(textPayload(size))
	buf.WriteString(`"}}`)
	return buf.Bytes()
}

func benchRequestLine(size int) []byte {
	var buf bytes.Buffer
	buf.WriteString(`{"jsonrpc":"2.0","id":1,"method":"fs/write_text_file","params":{"sessionId":"session-1","path":"/tmp/a","content":"`)
	buf.Write(textPayload(size))
	buf.WriteString(`"}}`)
	return buf.Bytes()
}

func benchRawParams(size int) json.RawMessage {
	var buf bytes.Buffer
	buf.WriteString(`{"sessionId":"session-1","path":"/tmp/a","content":"`)
	buf.Write(textPayload(size))
	buf.WriteString(`"}`)
	return buf.Bytes()
}

func BenchmarkHandleLineNotification(b *testing.B) {
	for _, size := range benchSizes {
		b.Run(benchSizeName(size), func(b *testing.B) {
			line := benchNotificationLine(size)
			agent := &Agent{handler: ClientHandlers{Update: func(context.Context, SessionUpdateEnvelope) {}}}
			c := &Conn{ctx: context.Background(), pending: map[int64]chan callResult{}, notifies: agent.handleNotification}
			b.ReportAllocs()
			b.SetBytes(int64(len(line)))
			for b.Loop() {
				c.handleLine(line)
			}
		})
	}
}

func BenchmarkHandleLineResponse(b *testing.B) {
	for _, size := range benchSizes {
		b.Run(benchSizeName(size), func(b *testing.B) {
			line := benchResponseLine(size)
			ch := make(chan callResult, 1)
			c := &Conn{ctx: context.Background(), pending: map[int64]chan callResult{1: ch}}
			b.ReportAllocs()
			b.SetBytes(int64(len(line)))
			for b.Loop() {
				c.mu.Lock()
				c.pending[1] = ch
				c.mu.Unlock()
				c.handleLine(line)
				<-ch
			}
		})
	}
}

func BenchmarkHandleLineRequest(b *testing.B) {
	for _, size := range benchSizes {
		b.Run(benchSizeName(size), func(b *testing.B) {
			line := benchRequestLine(size)
			handled := 0
			c := &Conn{
				ctx:     context.Background(),
				writeCh: make(chan *bytes.Buffer, 1),
				requests: func(_ context.Context, _ string, params json.RawMessage) (any, *RPCError) {
					handled = len(params)
					return struct{}{}, nil
				},
			}
			b.ReportAllocs()
			b.SetBytes(int64(len(line)))
			for b.Loop() {
				c.handleLine(line)
				c.wg.Wait()
				<-c.writeCh
			}
			if handled == 0 {
				b.Fatal("request handler not called")
			}
		})
	}
}

func BenchmarkEncodeEnvelope(b *testing.B) {
	for _, size := range benchSizes {
		rawEnv := outbound{JSONRPC: "2.0", Method: MethodWriteTextFile, Params: benchRawParams(size)}
		warmEnvelopeBuffer(b, rawEnv)
		b.Run("raw/"+benchSizeName(size), func(b *testing.B) {
			benchEncodeEnvelope(b, rawEnv)
		})
		structEnv := outbound{JSONRPC: "2.0", Method: MethodWriteTextFile, Params: WriteTextFileParams{
			SessionID: "session-1",
			Path:      "/tmp/a",
			Content:   string(textPayload(size)),
		}}
		warmEnvelopeBuffer(b, structEnv)
		b.Run("struct/"+benchSizeName(size), func(b *testing.B) {
			benchEncodeEnvelope(b, structEnv)
		})
	}
}

func warmEnvelopeBuffer(b *testing.B, env outbound) {
	b.Helper()
	buf, err := encodeEnvelope(env)
	if err != nil {
		b.Fatal(err)
	}
	releaseBuffer(buf)
}

func benchEncodeEnvelope(b *testing.B, env outbound) {
	buf, err := encodeEnvelope(env)
	if err != nil {
		b.Fatal(err)
	}
	encoded := buf.Len()
	releaseBuffer(buf)
	b.ReportAllocs()
	b.SetBytes(int64(encoded))
	for b.Loop() {
		buf, err := encodeEnvelope(env)
		if err != nil {
			b.Fatal(err)
		}
		releaseBuffer(buf)
	}
}

func BenchmarkRingBufferWrite(b *testing.B) {
	ring := newRingBuffer(stderrLimit)
	payload := textPayload(1 << 10)
	b.ReportAllocs()
	b.SetBytes(int64(len(payload)))
	for b.Loop() {
		if _, err := ring.Write(payload); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParseID(b *testing.B) {
	raw := []byte("123456789")
	b.ReportAllocs()
	for b.Loop() {
		if _, err := parseID(raw); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkUpdateKind(b *testing.B) {
	updates := map[string][]byte{
		"known":   []byte(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hi"}}`),
		"escaped": []byte(`{"sessionUpdate":"tool_call_update","title":"a\"b","content":[]}`),
		"nested":  []byte(`{"sessionUpdate":"plan","entries":[{"content":"x","priority":"high"}]}`),
	}
	for name, data := range updates {
		b.Run(name+"/scan", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := updateKind(data); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(name+"/decode", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := decodeUpdateKind(data); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
