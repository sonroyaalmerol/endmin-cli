package acp

import (
	"bytes"
	"encoding/json"
	"testing"
)

func FuzzUpdateKind(f *testing.F) {
	seeds := []string{
		`{}`,
		`{"sessionUpdate":"agent_message_chunk"}`,
		`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hi"}}`,
		`{"sessionUpdate":"tool_call","title":"a\"b","rawInput":{"path":"x\\y"}}`,
		`{"sessionUpdate":"plan","entries":[{"content":"[x]","priority":"high"}],"n":-1.5e3}`,
		`{"sessionUpdate":"usage_update","used":0,"size":1048576}`,
		`{"sessionId":"s1","sessionUpdate":"custom_kind"}`,
		`{"sessionUpdate":"a","sessionUpdate":"b"}`,
		`{"sessionUpdate":"a","SESSIONUPDATE":"b"}`,
		`{"sessionupdate":"a"}`,
		`{"SESSIONUPDATE":"b"}`,
		`{"SessionUpdate":"c"}`,
		`{"s\u0065ssionUpdate":"escaped-key"}`,
		`{"sessionUpdate":"agent_message_chunk","sessionUpdate":"plan"}`,
		`{"sessionUpdate":null}`,
		`{"sessionUpdate":"a","sessionUpdate":null}`,
		`{"sessionUpdate":null,"sessionUpdate":"b"}`,
		`{"sessionUpdate":5}`,
		`{"sessionUpdate":{"nested":true}}`,
		`{"sessionUpdate":["a","b"]}`,
		`{"other":[1,{"deep":["x"]}],"sessionUpdate":"agent_thought_chunk"}`,
		`{"sessionUpdate":"end\u0022quote"}`,
		`{"sessionUpdate":"\u0061gent_message_chunk"}`,
		` {"sessionUpdate" : "spaced" } `,
		`{"a":1,"b":[true,false,null],"sessionUpdate":"tool_call_update"}`,
		`{"sessionUpdate":"","x":"y"}`,
		`{"sessionUpdate":"agent_message_chunk"} `,
	}
	for _, seed := range seeds {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if !json.Valid(data) {
			return
		}
		trimmed := bytes.TrimSpace(data)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return
		}
		want, wantErr := decodeUpdateKind(trimmed)
		got, gotErr := updateKind(trimmed)
		if (gotErr == nil) != (wantErr == nil) {
			t.Fatalf("error mismatch for %q: scan=%v decode=%v", trimmed, gotErr, wantErr)
		}
		if got != want {
			t.Fatalf("kind mismatch for %q: scan=%q decode=%q", trimmed, got, want)
		}
	})
}
