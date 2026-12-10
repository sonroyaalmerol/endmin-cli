package acp

import (
	"bytes"
	"encoding/json"
	"testing"
)

var updateKindSeeds = []string{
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

var invalidUpdateJSON = []string{
	`{"sessionUpdate":"a"}x`,
	`{"sessionUpdate":"a",}`,
	`{"sessionUpdate":tru}`,
	`{"a":[1,]}`,
	`{"sessionUpdate":"a"`,
	`{"a":"` + "\x01" + `"}`,
	`{"a":01}`,
}

func FuzzUpdateKind(f *testing.F) {
	for _, seed := range updateKindSeeds {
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

func FuzzSessionUpdateUnmarshal(f *testing.F) {
	for _, seed := range updateKindSeeds {
		f.Add([]byte(seed))
	}
	for _, seed := range invalidUpdateJSON {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var update SessionUpdate
		gotErr := update.UnmarshalJSON(data)
		kind, wantErr := decodeUpdateKind(data)
		if (gotErr == nil) != (wantErr == nil) {
			t.Fatalf("error mismatch for %q: unmarshal=%v decode=%v", data, gotErr, wantErr)
		}
		if gotErr != nil {
			return
		}
		if update.Kind != kind {
			t.Fatalf("kind mismatch for %q: unmarshal=%q decode=%q", data, update.Kind, kind)
		}
		if !bytes.Equal(update.Raw, data) {
			t.Fatalf("raw mismatch for %q: %q", data, update.Raw)
		}
	})
}

func TestSessionUpdateUnmarshalRejectsInvalidJSON(t *testing.T) {
	for _, input := range invalidUpdateJSON {
		var update SessionUpdate
		if err := update.UnmarshalJSON([]byte(input)); err == nil {
			t.Fatalf("UnmarshalJSON(%q) = %q, want error", input, update.Kind)
		}
	}
}

func TestSessionUpdateUnmarshalAllocs(t *testing.T) {
	skipUnderRace(t)
	data := []byte(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hi"}}`)
	reused := SessionUpdate{Raw: make([]byte, 0, len(data))}
	allocs := testing.AllocsPerRun(100, func() {
		if err := reused.UnmarshalJSON(data); err != nil {
			t.Fatal(err)
		}
	})
	if allocs != 0 {
		t.Fatalf("UnmarshalJSON with spare capacity allocations = %v, want 0", allocs)
	}
	result := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			var update SessionUpdate
			if err := update.UnmarshalJSON(data); err != nil {
				b.Fatal(err)
			}
		}
	})
	if got := result.AllocsPerOp(); got != 1 {
		t.Fatalf("UnmarshalJSON allocations = %d per op, want 1 (Raw copy)", got)
	}
	if got, want := result.AllocedBytesPerOp(), int64(len(data))+64; got > want {
		t.Fatalf("UnmarshalJSON allocated %d bytes per op, want <= %d", got, want)
	}
}
