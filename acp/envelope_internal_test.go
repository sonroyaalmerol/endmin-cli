package acp

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

func encodeEnvelopeWithEncoder(env outbound) (*bytes.Buffer, error) {
	buf := new(bytes.Buffer)
	if err := json.NewEncoder(buf).Encode(env); err != nil {
		return nil, err
	}
	return buf, nil
}

func decodeEnvelope(t *testing.T, buf *bytes.Buffer) any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(buf.Bytes()))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("decode %q: %v", buf.Bytes(), err)
	}
	return value
}

func TestEncodeEnvelopeRawMatchesEncoder(t *testing.T) {
	drainBufferPool()
	t.Cleanup(drainBufferPool)
	cases := []struct {
		name string
		env  outbound
	}{
		{
			name: "raw params",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: MethodSessionPrompt, Params: json.RawMessage(`{"sessionId":"s1","prompt":[{"type":"text","text":"hi"}]}`)},
		},
		{
			name: "raw params whitespace",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage(" 2 "), Method: MethodSessionPrompt, Params: json.RawMessage(" {\n \"a\" : [ 1 , 2 ] , \"b\" : { \"c\" : null } } ")},
		},
		{
			name: "raw params html",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage(`"id<&>"`), Method: MethodSessionPrompt, Params: json.RawMessage(`{"text":"<script>&amp;</script>","tag":"<b>"}`)},
		},
		{
			name: "raw params unicode",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage("3"), Method: MethodSessionUpdate, Params: json.RawMessage(`{"text":"héllo 日本語 \u2028 \u2029","emoji":"😀"}`)},
		},
		{
			name: "raw params null",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage("4"), Method: MethodSessionCancel, Params: json.RawMessage("null")},
		},
		{
			name: "raw params scalar",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage("5"), Method: MethodSessionCancel, Params: json.RawMessage(`"just a string"`)},
		},
		{
			name: "raw result",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage("6"), Result: json.RawMessage(`{"stopReason":"end_turn"}`)},
		},
		{
			name: "raw params and result",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage("7"), Method: MethodSessionPrompt, Params: json.RawMessage(`{"a":1}`), Result: json.RawMessage(`[1,2,3]`)},
		},
		{
			name: "notification without id",
			env:  outbound{JSONRPC: "2.0", Method: MethodSessionUpdate, Params: json.RawMessage(`{"sessionId":"s1","update":{"sessionUpdate":"plan"}}`)},
		},
		{
			name: "id null",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage("null"), Method: MethodSessionPrompt, Params: json.RawMessage(`{}`)},
		},
		{
			name: "method unicode",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage("8"), Method: "custom/méthod/日本語", Params: json.RawMessage(`{}`)},
		},
		{
			name: "method escaped",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage("9"), Method: "custom/\"quoted\"/back\\slash\nnew\ttab\x01ctl<> &", Params: json.RawMessage(`{}`)},
		},
		{
			name: "method invalid utf8",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage("10"), Method: "custom/\xff\xfe", Params: json.RawMessage(`{}`)},
		},
		{
			name: "method line separators",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage("11"), Method: "custom/\u2028\u2029", Params: json.RawMessage(`{}`)},
		},
		{
			name: "struct params use encoder",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage("12"), Method: MethodSessionPrompt, Params: PromptParams{SessionID: "s1", Prompt: []ContentBlock{TextBlock("<hi>")}}},
		},
		{
			name: "error keeps encoder",
			env:  outbound{JSONRPC: "2.0", ID: json.RawMessage("13"), Params: json.RawMessage(`{"a":1}`), Error: errorf(CodeInternalError, "boom")},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, gotErr := encodeEnvelope(tc.env)
			want, wantErr := encodeEnvelopeWithEncoder(tc.env)
			if (gotErr == nil) != (wantErr == nil) {
				t.Fatalf("error mismatch: fast=%v encoder=%v", gotErr, wantErr)
			}
			if gotErr != nil {
				return
			}
			defer releaseBuffer(got)
			if !bytes.HasSuffix(got.Bytes(), []byte("}\n")) {
				t.Fatalf("missing trailing newline in %q", got.Bytes())
			}
			fast := decodeEnvelope(t, got)
			slow := decodeEnvelope(t, want)
			if !reflect.DeepEqual(fast, slow) {
				t.Fatalf("semantic mismatch:\nfast  = %#v\nslow  = %#v\nbytes = %q", fast, slow, got.Bytes())
			}
		})
	}
}

func TestEncodeEnvelopeInvalidRawErrors(t *testing.T) {
	drainBufferPool()
	t.Cleanup(drainBufferPool)
	cases := []outbound{
		{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: MethodSessionPrompt, Params: json.RawMessage(`{"a":`)},
		{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: MethodSessionPrompt, Params: json.RawMessage(`{"a":1}x`)},
		{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: MethodSessionPrompt, Params: json.RawMessage(`{"a":01}`)},
		{JSONRPC: "2.0", ID: json.RawMessage("2"), Result: json.RawMessage(`[1,]`)},
		{JSONRPC: "2.0", ID: json.RawMessage("not json"), Method: MethodSessionPrompt, Params: json.RawMessage(`{}`)},
	}
	for i, env := range cases {
		if buf, err := encodeEnvelope(env); err == nil {
			releaseBuffer(buf)
			t.Fatalf("case %d: expected error", i)
		}
	}
}

func FuzzEncodeEnvelopeRawMatchesEncoder(f *testing.F) {
	drainBufferPool()
	f.Cleanup(drainBufferPool)
	seeds := []string{
		`{}`,
		`null`,
		`[1,2,3]`,
		`"text"`,
		`true`,
		`{"nested":{"x":[true,false,null]},"n":-1.5e3}`,
		` {"a" : 1 } `,
		`{"html":"<a>&</a>"}`,
		`{"text":"héllo 日本語 \u2028 \u2029"}`,
		`{"a":1}x`,
		`{"a":`,
		`{"a":01}`,
	}
	for _, seed := range seeds {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		env := outbound{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: MethodSessionPrompt, Params: json.RawMessage(data)}
		got, gotErr := encodeEnvelope(env)
		want, wantErr := encodeEnvelopeWithEncoder(env)
		if (gotErr == nil) != (wantErr == nil) {
			t.Fatalf("error mismatch for %q: fast=%v encoder=%v", data, gotErr, wantErr)
		}
		if gotErr != nil {
			return
		}
		defer releaseBuffer(got)
		fast := decodeEnvelope(t, got)
		slow := decodeEnvelope(t, want)
		if !reflect.DeepEqual(fast, slow) {
			t.Fatalf("semantic mismatch for %q:\nfast  = %#v\nslow  = %#v", data, fast, slow)
		}
	})
}
