package llm_test

import (
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
)

func guardNotices(t *testing.T, command string) []string {
	t.Helper()
	notices, deny := llm.ShellGuardCheck(llm.ShellGuardWarn, command)
	if deny {
		t.Fatalf("%q was denied in warn mode", command)
	}
	return notices
}

func TestShellGuardSkipsHeredocBodies(t *testing.T) {
	allowed := []string{
		"go run . <<EOF\ncat foo\nEOF",
		"go run . <<'EOF'\nfind . -name x\nEOF",
		"go run . << EOF\nrg foo\nEOF",
		"go run . <<-EOF\n\tcat foo\n\tEOF",
		"go run . <<EOF\ncat foo",
		"git commit -m x <<EOF\nsed -i s/a/b/ f\nEOF",
	}
	for _, command := range allowed {
		if notices := guardNotices(t, command); len(notices) != 0 {
			t.Errorf("%q notices = %v, want none", command, notices)
		}
	}
	for _, command := range []string{"go run . <<EOF\ncat foo\nEOF", "go run . <<'EOF'\nfind . -name x\nEOF"} {
		notices, deny := llm.ShellGuardCheck(llm.ShellGuardStrict, command)
		if deny {
			t.Errorf("%q was denied: %v", command, notices)
		}
	}
	notices := guardNotices(t, "cat > f <<EOF\nfind x\nEOF")
	if len(notices) != 1 || !strings.Contains(notices[0], "use write instead") {
		t.Fatalf("notices = %v", notices)
	}
	notices = guardNotices(t, "python3 - <<EOF\ncat foo\nEOF")
	if len(notices) != 1 || !strings.Contains(notices[0], "use write instead") {
		t.Fatalf("notices = %v", notices)
	}
	notices = guardNotices(t, "cat > f <<EOF\nls -R\nEOF\nsed -i s/a/b/ f")
	if len(notices) != 2 {
		t.Fatalf("notices = %v", notices)
	}
}

func TestShellGuardIgnoresInterpreterScriptArguments(t *testing.T) {
	for command, want := range map[string]string{
		"python3 x.py -c":            "",
		"python3 -m pytest -k ec":    "",
		"python3 -m pytest":          "",
		"ruby script.rb -e 'puts 1'": "",
		"node app.js -e x":           "",
		"python3 -c 'print(1)'":      "edit_file",
		"python3 -B -c 'print(1)'":   "edit_file",
		"perl -pi -e 's/a/b/' f":     "edit_file",
		"node -e 'x'":                "edit_file",
		"python3 x.py":               "",
	} {
		notices := guardNotices(t, command)
		if want == "" {
			if len(notices) != 0 {
				t.Errorf("%q notices = %v, want none", command, notices)
			}
			continue
		}
		if len(notices) != 1 || !strings.Contains(notices[0], "use "+want+" instead") {
			t.Errorf("%q notices = %v, want %s", command, notices, want)
		}
	}
}

func TestShellGuardSplitsOnSingleAmpersand(t *testing.T) {
	if notices := guardNotices(t, "cat a & cat b"); len(notices) != 2 {
		t.Fatalf("notices = %v, want two", notices)
	}
	for command, want := range map[string]string{
		"sleep 1 & cat f":           "read_file",
		"make all && cat f":         "read_file",
		"cmd 2>&1 | grep x":         "",
		"cmd &> /dev/null":          "",
		"cmd > out 2>&1":            "",
		"go test ./... | grep FAIL": "",
	} {
		notices := guardNotices(t, command)
		if want == "" {
			if len(notices) != 0 {
				t.Errorf("%q notices = %v, want none", command, notices)
			}
			continue
		}
		if len(notices) != 1 || !strings.Contains(notices[0], "use "+want+" instead") {
			t.Errorf("%q notices = %v, want %s", command, notices, want)
		}
	}
}
