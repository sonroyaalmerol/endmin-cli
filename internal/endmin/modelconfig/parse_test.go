package modelconfig_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

func TestParseDocumentAndOverride(t *testing.T) {
	doc := []byte(`{"roles":{"scout":["zai/file-flash"]}}`)
	cfg, err := modelconfig.Parse(doc, nil)
	if err != nil {
		t.Fatalf("Parse err = %v", err)
	}
	if got := cfg.Chain(role.Scout); len(got) != 1 || got[0] != "zai/file-flash" {
		t.Fatalf("Parse chain = %v", got)
	}
	cfg, err = modelconfig.Parse(doc, json.RawMessage(`{"roles":{"scout":["zai/override-flash"]}}`))
	if err != nil {
		t.Fatalf("Parse with override err = %v", err)
	}
	if got := cfg.Chain(role.Scout); len(got) != 1 || got[0] != "zai/override-flash" {
		t.Fatalf("Parse override chain = %v", got)
	}
	for _, blank := range [][]byte{nil, []byte(""), []byte("  "), []byte("null")} {
		if _, err := modelconfig.Parse(blank, nil); err != nil {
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
		_, err := modelconfig.Parse([]byte(tc.doc), nil)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Parse(%s) err = %v, want %q", tc.doc, err, tc.want)
		}
	}
	_, err := modelconfig.Parse(nil, json.RawMessage(`{"bogus":1}`))
	if err == nil || !strings.Contains(err.Error(), `models: json: unknown field "bogus"`) {
		t.Errorf("Parse with a bad override err = %v", err)
	}
}
