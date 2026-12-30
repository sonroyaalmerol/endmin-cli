package repeat

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestNormalizeFoldsQuotesPathsIDsAndNumbers(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"quoted string", `open "/home/u/x/a.go": no such file`, `open <s>: no such file`},
		{"single quoted string", `echo 'hello world'`, `echo <s>`},
		{"backtick string", "cat `foo bar`", "cat <s>"},
		{"absolute path", "open /home/u/x/a.go: no such file", "open <path>: no such file"},
		{"relative path", "open ./a/b.go: no such file", "open <path>: no such file"},
		{"home path", "cat ~/notes/todo.md", "cat <path>"},
		{"word path", "edit internal/workflow/tools/repeat/signature.go", "edit <path>"},
		{"uuid", "id 123E4567-e89b-12d3-a456-426614174000", "id <id>"},
		{"hex run", "commit 9ee27131f0c2b1e6", "commit <id>"},
		{"number", "exit 42 after 3 tries", "exit <n> after <n> tries"},
		{"spacing", "  lots   of\tspace  ", "lots of space"},
	} {
		if got := normalize(tc.in); got != tc.want {
			t.Errorf("%s: normalize(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}

func TestErrorLineIgnoresPaths(t *testing.T) {
	a := errorLine("open /home/u/x/a.go: no such file or directory")
	b := errorLine("open /tmp/b.go: no such file or directory")
	if a != b {
		t.Fatalf("ErrorLine gave %q for one path and %q for another, want equal signatures", a, b)
	}
}

func TestErrorLinePicksTheFailingLineOverEarlierOutput(t *testing.T) {
	got := errorLine("go test ./a/\n--- FAIL: TestX\ncommand failed with exit 2\n")
	if got != "command failed with exit <n>" {
		t.Fatalf("ErrorLine = %q, want the failing line normalized to %q", got, "command failed with exit <n>")
	}
}

func TestErrorLineFallsBackToFirstNonEmptyLine(t *testing.T) {
	got := errorLine("\n\n  plain output  \nmore output\n")
	if got != "plain output" {
		t.Fatalf("ErrorLine = %q, want first non-empty line %q when no line names a failure", got, "plain output")
	}
}

func TestErrorLineCapsSignatureAtRuneBoundary(t *testing.T) {
	got := errorLine("error " + strings.Repeat("é", 300))
	if len(got) > maxSigBytes {
		t.Fatalf("ErrorLine returned %d bytes, want at most maxSigBytes %d", len(got), maxSigBytes)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("ErrorLine cut a rune: %q", got)
	}
	if !strings.HasPrefix(got, "error ") {
		t.Fatalf("ErrorLine = %q, want the error line kept from its start", got)
	}
}

func TestMainArgPicksNamedFieldThenCompactJSON(t *testing.T) {
	for _, tc := range []struct {
		name string
		args string
		want string
	}{
		{"command first", `{"command":"ls -la","path":"/tmp"}`, "ls -la"},
		{"path when no command", `{"path":"/tmp/x.go"}`, "/tmp/x.go"},
		{"empty command falls through", `{"command":"  ","file":"a.go"}`, "a.go"},
		{"query", `{"url":"","query":"retry loop"}`, "retry loop"},
		{"compact json fallback", `{"other": "value", "n": 2}`, `{"other":"value","n":2}`},
	} {
		if got := mainArg(json.RawMessage(tc.args)); got != tc.want {
			t.Errorf("%s: MainArg = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestMainArgKeepsProgramsOfDifferentArgvApart(t *testing.T) {
	test := mainArg(json.RawMessage(`{"argv":["go","test","./..."],"cwd":"sub"}`))
	if test != "go test ./..." {
		t.Errorf("MainArg = %q, want the joined argv", test)
	}
	build := mainArg(json.RawMessage(`{"argv":["go","build","./..."]}`))
	if normalize(test) == normalize(build) {
		t.Errorf("both signatures are %q, want different programs to differ", normalize(test))
	}
}

func TestMainArgCapsJSONFallback(t *testing.T) {
	args := json.RawMessage(`{"other":"` + strings.Repeat("a", 500) + `"}`)
	got := mainArg(args)
	if len(got) > 200 {
		t.Fatalf("MainArg fallback = %d bytes, want at most 200", len(got))
	}
}

func TestCleanRejectsSecretAndKeepsPlainText(t *testing.T) {
	token := "use " + "ghp" + "_" + "aB3dE5fG7hJ9kL1mN3pQ5rS7tU9vW1xY3z45" + " to log in"
	if clean(token) {
		t.Fatalf("Clean accepted text holding a GitHub token, want it rejected")
	}
	if !clean("go test ./internal/workflow/tools/repeat/... failed") {
		t.Fatalf("Clean rejected plain failure text, want it kept")
	}
}
