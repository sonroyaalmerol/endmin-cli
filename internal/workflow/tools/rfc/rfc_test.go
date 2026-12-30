package rfc

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

// call runs the tool against a site that serves internal/rfc's testdata.
func call(t *testing.T, params string) (string, bool) {
	t.Helper()
	res, err := Tool(adapter.Deps{AgentDir: agentDir(t)}).Run(t.Context(), json.RawMessage(params), nil)
	must.OK(t, err)
	return res.Text, res.IsError
}

var testDir string

func agentDir(t *testing.T) string {
	if testDir == "" {
		t.Fatal("no site")
	}
	return testDir
}

func TestMain(m *testing.M) {
	files := map[string]string{
		"/rfc-index.xml": "rfc-index.xml", "/api/v1/errata.json": "errata.json",
		"/rfc/rfc8259.txt": "rfc8259.txt", "/rfc/rfc2119.txt": "rfc2119.txt", "/rfc/rfc9213.txt": "rfc9213.txt",
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, filepath.Join("..", "..", "..", "rfc", "testdata", name))
	}))
	site = server.URL
	dir, err := os.MkdirTemp("", "rfcs-test-")
	if err != nil {
		panic(err)
	}
	testDir = dir
	code := m.Run()
	server.Close()
	if err := os.RemoveAll(dir); err != nil {
		panic(err)
	}
	os.Exit(code)
}

func TestEachActionDoesTheReading(t *testing.T) {
	for _, c := range []struct {
		params string
		want   []string
		not    []string
	}{
		{`{"action":"search","query":"json"}`, []string{"RFC 8259  The JavaScript Object Notation (JSON) Data Interchange Format", "obsoleted by RFC 8259"}, nil},
		{`{"action":"info","rfc":"7159"}`, []string{"RFC 7159 is obsolete: RFC 8259 replaced it.", "Obsoleted by: RFC 8259 (The JavaScript Object Notation"}, nil},
		{`{"action":"info","rfc":"BCP 14"}`, []string{"BCP 14 is made of 2 RFCs.", "RFC 2119: Key words", "RFC 8174: Ambiguity"}, nil},
		{`{"action":"read","rfc":"8259","section":"8.1"}`, []string{"RFC 8259 §8.1 Character Encoding", "MUST be encoded using UTF-8"}, []string{"[Page", "8.2"}},
		{`{"action":"read","rfc":"8259","section":"3"}`, []string{"Errata reported against §3 Values", "Erratum"}, nil},
		{`{"action":"read","rfc":"8259"}`, []string{"Abstract:", "8 String and Character Issues ("}, nil},
		{`{"action":"outline","rfc":"8259","section":"8"}`, []string{"8 String and Character Issues", "  8.1 Character Encoding"}, []string{"9 Parsers"}},
		{`{"action":"requirements","rfc":"8259","section":"8.1","keyword":"MUST NOT"}`, []string{"[MUST NOT] Implementations MUST NOT add a byte order mark"}, []string{"[MUST]"}},
		{`{"action":"grammar","rfc":"8259","rule":"object"}`, []string{"; §4 Objects", "object = begin-object", "member = string name-separator value", "Core rules of RFC 5234 it uses: DIGIT, HEXDIG"}, nil},
		{`{"action":"grammar","rfc":"8259"}`, []string{"RFC 8259 defines", "begin-array"}, nil},
		{`{"action":"find","rfc":"8259","query":"duplicate names"}`, []string{"§4 Objects:"}, nil},
		{`{"action":"errata","rfc":"8259"}`, []string{"RFC 8259: ", "rejected, not shown", "It should say:"}, nil},
	} {
		text, failed := call(t, c.params)
		if failed {
			t.Errorf("%s failed: %s", c.params, text)
			continue
		}
		for _, want := range c.want {
			if !strings.Contains(text, want) {
				t.Errorf("%s lacks %q:\n%s", c.params, want, text)
			}
		}
		for _, not := range c.not {
			if strings.Contains(text, not) {
				t.Errorf("%s has %q:\n%s", c.params, not, text)
			}
		}
	}
}

func TestMistakesSayWhatToDoInstead(t *testing.T) {
	for params, want := range map[string]string{
		`{"action":"read","rfc":"14"}`:                          "RFC 14 was never issued",
		`{"action":"read","rfc":"BCP 14"}`:                      "name one of them",
		`{"action":"read","rfc":"8259","section":"Objects x"}`:  "outline lists its sections",
		`{"action":"read","rfc":"8259","section":"Parsers"}`:    "", // found by title
		`{"action":"grammar","rfc":"8259","rule":"obj"}`:        "rules with that in their name: begin-object, end-object, object",
		`{"action":"read","rfc":"8259","section":"3","part":9}`: "has 1 parts",
		`{"action":"read"}`:                                     "say which RFC",
		`{"action":"search"}`:                                   "search needs a query",
	} {
		text, failed := call(t, params)
		if want == "" {
			if failed {
				t.Errorf("%s failed: %s", params, text)
			}
			continue
		}
		if !failed || !strings.Contains(text, want) {
			t.Errorf("%s = %q (failed %v), want %q", params, text, failed, want)
		}
	}
}

func TestEveryWorkflowGetsTheTool(t *testing.T) {
	lending := Lending()
	if spec := lending.Tool(adapter.Deps{}).Spec; spec.Name != Name || !strings.Contains(spec.Prompt.String(), "`"+Name+"` tool") {
		t.Fatal("the lending does not carry the tool")
	}
}
