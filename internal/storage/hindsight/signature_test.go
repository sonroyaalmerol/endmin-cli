package hindsight

import (
	"encoding/json"
	"regexp"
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
		{"word path", "edit internal/storage/hindsight/signature.go", "edit <path>"},
		{"uuid", "id 123E4567-e89b-12d3-a456-426614174000", "id <id>"},
		{"hex run", "commit 9ee27131f0c2b1e6", "commit <id>"},
		{"number", "exit 42 after 3 tries", "exit <n> after <n> tries"},
		{"spacing", "  lots   of\tspace  ", "lots of space"},
	} {
		if got := Normalize(tc.in); got != tc.want {
			t.Errorf("%s: Normalize(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}

func TestErrorLineIgnoresPaths(t *testing.T) {
	a := ErrorLine("open /home/u/x/a.go: no such file or directory")
	b := ErrorLine("open /tmp/b.go: no such file or directory")
	if a != b {
		t.Fatalf("ErrorLine gave %q for one path and %q for another, want equal signatures", a, b)
	}
}

func TestErrorLinePicksTheFailingLineOverEarlierOutput(t *testing.T) {
	got := ErrorLine("go test ./a/\n--- FAIL: TestX\ncommand failed with exit 2\n")
	if got != "command failed with exit <n>" {
		t.Fatalf("ErrorLine = %q, want the failing line normalized to %q", got, "command failed with exit <n>")
	}
}

func TestErrorLineFallsBackToFirstNonEmptyLine(t *testing.T) {
	got := ErrorLine("\n\n  plain output  \nmore output\n")
	if got != "plain output" {
		t.Fatalf("ErrorLine = %q, want first non-empty line %q when no line names a failure", got, "plain output")
	}
}

func TestErrorLineCapsSignatureAtRuneBoundary(t *testing.T) {
	got := ErrorLine("error " + strings.Repeat("é", 300))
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

func TestArgPatternKeepsPathLiteral(t *testing.T) {
	pattern := regexp.MustCompile(ArgPattern("go test ./a/..."))
	if !pattern.MatchString("go test ./a/...") || pattern.MatchString("go test ./b/...") {
		t.Fatalf("pattern %q must only match the given path", pattern.String())
	}
}

func TestArgPatternRejectsDifferentCommand(t *testing.T) {
	pattern := regexp.MustCompile(ArgPattern("go test ./a/..."))
	if pattern.MatchString(Normalize("go vet ./b/...")) {
		t.Fatalf("pattern %q matches a different command, want only the same command shape", pattern.String())
	}
}

func TestArgPatternLetsAPlaceholderMatchAnyToken(t *testing.T) {
	pattern := regexp.MustCompile(ArgPattern("open 42"))
	if !pattern.MatchString("open 99") {
		t.Fatalf("pattern %q requires the literal placeholder instead of any single token", pattern.String())
	}
}

func TestArgPatternQuotesRegexMetacharacters(t *testing.T) {
	pattern := regexp.MustCompile(ArgPattern("grep foo+bar"))
	if pattern.MatchString(Normalize("grep foobar")) {
		t.Fatalf("pattern %q treats + as a quantifier, want the literal argument only", pattern.String())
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
		if got := MainArg("bash", json.RawMessage(tc.args)); got != tc.want {
			t.Errorf("%s: MainArg = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestMainArgKeepsProgramsOfDifferentArgvApart(t *testing.T) {
	test := MainArg("run_program", json.RawMessage(`{"argv":["go","test","./..."],"cwd":"sub"}`))
	if test != "go test ./..." {
		t.Errorf("MainArg = %q, want the joined argv", test)
	}
	build := MainArg("run_program", json.RawMessage(`{"argv":["go","build","./..."]}`))
	if Normalize(test) == Normalize(build) {
		t.Errorf("both signatures are %q, want different programs to differ", Normalize(test))
	}
}

func TestMainArgCapsJSONFallback(t *testing.T) {
	args := json.RawMessage(`{"other":"` + strings.Repeat("a", 500) + `"}`)
	got := MainArg("bash", args)
	if len(got) > 200 {
		t.Fatalf("MainArg fallback = %d bytes, want at most 200", len(got))
	}
}

func TestCleanRejectsSecretAndKeepsPlainText(t *testing.T) {
	token := "use " + "ghp" + "_" + "aB3dE5fG7hJ9kL1mN3pQ5rS7tU9vW1xY3z45" + " to log in"
	if Clean(token) {
		t.Fatalf("Clean accepted text holding a GitHub token, want it rejected")
	}
	if !Clean("go test ./internal/storage/hindsight/... failed") {
		t.Fatalf("Clean rejected plain failure text, want it kept")
	}
}

func TestArgPatternKeepsBareFilenamesDistinct(t *testing.T) {
	pattern := regexp.MustCompile(ArgPattern("file1.go"))
	if !pattern.MatchString("file1.go") || pattern.MatchString("file2.go") {
		t.Fatalf("filename pattern %q lost the literal path", pattern)
	}
}
