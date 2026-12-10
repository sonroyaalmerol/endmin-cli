package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
)

func TestProbeAliasing(t *testing.T) {
	if !probeAliasing() {
		t.Fatal("encoding/json does not alias input in UnmarshalJSON on this toolchain")
	}
	if !aliasesInput() {
		t.Fatal("cached probe says encoding/json copies")
	}
}

func TestRetain(t *testing.T) {
	data := []byte(`{"a":1}`)
	copied := retain(data, false)
	if &copied[0] == &data[0] {
		t.Fatal("retain with alias=false shared the input")
	}
	data[2] = 'b'
	if string(copied) != `{"a":1}` {
		t.Fatalf("copy changed with input: %q", copied)
	}
	aliased := retain(data, true)
	if &aliased[0] != &data[0] {
		t.Fatal("retain with alias=true did not share the input")
	}
	data[5] = '2'
	if string(aliased) != `{"b":2}` {
		t.Fatalf("alias did not observe the mutation: %q", aliased)
	}
}

func TestBorrowedUnmarshalJSON(t *testing.T) {
	line := []byte(`{"params":{"sessionUpdate":"plan"}}`)
	var env inbound
	if err := json.Unmarshal(line, &env); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(env.Params, []byte(`{"sessionUpdate":"plan"}`)) {
		t.Fatalf("params = %q", env.Params)
	}
	update := bytes.Index(line, []byte("plan"))
	line[update] = 'P'
	if !bytes.Contains(env.Params, []byte("Plan")) {
		t.Fatal("borrowed params did not alias the input line")
	}
}

func TestHandleNotificationBorrowsUpdate(t *testing.T) {
	if !probeAliasing() {
		t.Skip("encoding/json copies input on this toolchain")
	}
	line := []byte(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hi"}}}}`)
	var env inbound
	if err := json.Unmarshal(line, &env); err != nil {
		t.Fatal(err)
	}
	var got SessionUpdateEnvelope
	called := false
	agent := &Agent{handler: ClientHandlers{Update: func(_ context.Context, update SessionUpdateEnvelope) {
		called = true
		got = update
	}}}
	agent.handleNotification(context.Background(), MethodSessionUpdate, json.RawMessage(env.Params))
	if !called {
		t.Fatal("session update handler not called")
	}
	if got.SessionID != "s1" || got.Update.Kind != UpdateAgentMessageChunk {
		t.Fatalf("envelope = %+v", got)
	}
	if len(got.Update.Raw) == 0 {
		t.Fatal("empty raw update")
	}
	pos := bytes.Index(line, []byte(`"hi"`))
	if pos < 0 {
		t.Fatal("text not found in line")
	}
	line[pos+1] = 'H'
	if !bytes.Contains(got.Update.Raw, []byte(`"Hi"`)) {
		t.Fatal("session update raw does not alias the input line")
	}
	if !bytes.Contains(env.Params, []byte(`"Hi"`)) {
		t.Fatal("params do not alias the input line")
	}
}

func TestHandleNotificationCopiesForExternalUnmarshal(t *testing.T) {
	line := []byte(`{"sessionId":"s1","update":{"sessionUpdate":"plan"}}`)
	var envelope SessionUpdateEnvelope
	if err := json.Unmarshal(line, &envelope); err != nil {
		t.Fatal(err)
	}
	pos := bytes.Index(line, []byte("plan"))
	line[pos] = 'P'
	if string(envelope.Update.Raw) != `{"sessionUpdate":"plan"}` {
		t.Fatalf("public SessionUpdate did not copy: %q", envelope.Update.Raw)
	}
}

func TestHandleNotificationInvalidJSON(t *testing.T) {
	called := false
	agent := &Agent{handler: ClientHandlers{Update: func(context.Context, SessionUpdateEnvelope) {
		called = true
	}}}
	agent.handleNotification(context.Background(), MethodSessionUpdate, json.RawMessage(`{`))
	agent.handleNotification(context.Background(), MethodSessionUpdate, json.RawMessage(`{"sessionId":"s1","update":5}`))
	if called {
		t.Fatal("handler called for invalid payload")
	}
	agent.handleNotification(context.Background(), MethodSessionUpdate, json.RawMessage(`{"sessionId":"s1"}`))
	if !called {
		t.Fatal("handler not called when update is absent")
	}
}

func TestParseID(t *testing.T) {
	valid := map[string]int64{
		"0":                    0,
		"1":                    1,
		"01":                   1,
		"123":                  123,
		"-1":                   -1,
		"-42":                  -42,
		"9223372036854775807":  9223372036854775807,
		"-9223372036854775807": -9223372036854775807,
	}
	for raw, want := range valid {
		got, err := parseID([]byte(raw))
		if err != nil {
			t.Fatalf("parseID(%q) error = %v", raw, err)
		}
		if got != want {
			t.Fatalf("parseID(%q) = %d, want %d", raw, got, want)
		}
	}
	invalid := []string{"", "-", "+1", "1.0", "a", `"1"`, "1 ", " 1", "0x10", "9223372036854775808", "-9223372036854775808", "1e3"}
	for _, raw := range invalid {
		if got, err := parseID([]byte(raw)); err == nil {
			t.Fatalf("parseID(%q) = %d, want error", raw, got)
		}
	}
}
