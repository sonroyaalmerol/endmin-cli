package spec_test

import (
	"encoding/json"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"strings"
	"testing"
)

func TestParseDocumentAndOverride(t *testing.T) {
	doc := []byte(`{"roles":{"scout":["zai/file-flash"]}}`)
	cfg, err := spec.ParseModelConfig(doc, nil)
	if err != nil {
		t.Fatalf("Parse err = %v", err)
	}
	if got := cfg.Chain(spec.Scout); len(got) != 1 || got[0] != "zai/file-flash" {
		t.Fatalf("Parse chain = %v", got)
	}
	cfg, err = spec.ParseModelConfig(doc, json.RawMessage(`{"roles":{"scout":["zai/override-flash"]}}`))
	if err != nil {
		t.Fatalf("Parse with override err = %v", err)
	}
	if got := cfg.Chain(spec.Scout); len(got) != 1 || got[0] != "zai/override-flash" {
		t.Fatalf("Parse override chain = %v", got)
	}
	for _, blank := range [][]byte{nil, []byte(""), []byte("  "), []byte("null")} {
		if _, err := spec.ParseModelConfig(blank, nil); err != nil {
			t.Fatalf("Parse(%q) err = %v", blank, err)
		}
	}
}

func TestParseRejectsBadDocuments(t *testing.T) {
	cases := []struct{ doc, want string }{
		{`{"bogus":1}`, `settings: json: unknown field "bogus"`},
		{`{"roles":{"research":["zai/a"]}}`, `settings: roles: "research": unknown role`},
		{`{`, `settings: empty or incomplete JSON`},
		{`{} {}`, `settings: unexpected data after the JSON object`},
	}
	for _, tc := range cases {
		_, err := spec.ParseModelConfig([]byte(tc.doc), nil)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Parse(%s) err = %v, want %q", tc.doc, err, tc.want)
		}
	}
	_, err := spec.ParseModelConfig(nil, json.RawMessage(`{"bogus":1}`))
	if err == nil || !strings.Contains(err.Error(), `models: json: unknown field "bogus"`) {
		t.Errorf("Parse with a bad override err = %v", err)
	}
}
