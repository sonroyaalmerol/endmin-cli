package workflow

import (
	"encoding/json"
	"testing"
)

func TestDecodeInput(t *testing.T) {
	cases := []struct {
		name  string
		raw   string
		want  map[string]any
		fails bool
	}{
		{name: "empty", raw: "", want: map[string]any{}},
		{name: "whitespace", raw: " \n\t ", want: map[string]any{}},
		{name: "null", raw: "null", want: map[string]any{}},
		{name: "padded null", raw: " null ", want: map[string]any{}},
		{name: "object", raw: `{"path":"a","n":2,"ok":true}`, want: map[string]any{"path": "a", "n": float64(2), "ok": true}},
		{name: "padded object", raw: "\n\t{\"a\":1}\n", want: map[string]any{"a": float64(1)}},
		{name: "padded array", raw: " [] ", fails: true},
		{name: "empty object", raw: "{}", want: map[string]any{}},
		{name: "invalid", raw: `{"a":`, fails: true},
		{name: "number", raw: "5", fails: true},
		{name: "string", raw: `"text"`, fails: true},
		{name: "true", raw: "true", fails: true},
		{name: "null word", raw: `"null"`, fails: true},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got, err := decodeInput(json.RawMessage(testCase.raw))
			if testCase.fails {
				if err == nil {
					t.Fatalf("decodeInput(%q) error = nil", testCase.raw)
				}
				return
			}
			if err != nil {
				t.Fatalf("decodeInput(%q) error = %v", testCase.raw, err)
			}
			if len(got) != len(testCase.want) {
				t.Fatalf("decodeInput(%q) = %v, want %v", testCase.raw, got, testCase.want)
			}
			for key, want := range testCase.want {
				if got[key] != want {
					t.Fatalf("decodeInput(%q)[%q] = %v, want %v", testCase.raw, key, got[key], want)
				}
			}
		})
	}
}
