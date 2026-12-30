package program_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/program"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
)

func parsedWords(t *testing.T, env map[string]string, argv []string) []string {
	t.Helper()
	line, err := program.CommandLine(env, argv)
	must.OK(t, err)
	script, err := shell.Parse(shell.Sh, line)
	if err != nil {
		t.Fatalf("the guard cannot read %q: %v", line, err)
	}
	if len(script.Calls) == 0 {
		t.Fatalf("the guard found no program in %q", line)
	}
	words := []string{script.Calls[0].Program}
	for _, arg := range script.Calls[0].Args {
		words = append(words, arg.Text)
	}
	return words
}

func FuzzQuoteMatchesShellParse(f *testing.F) {
	for _, seed := range [][3]string{
		{"a b", "it's", `back\slash`},
		{"$(rm -rf /)", "`id`", "${HOME}"},
		{"a;b&&c", "> out", "{x,y}"},
		{"line\nbreak", "cr\r\nlf", "~"},
		{"", "*", "#"},
		{"\x01", "\u200b'\\", "\U000e0001\x7f\x1b[0m"},
	} {
		f.Add(seed[0], seed[1], seed[2])
	}
	f.Fuzz(func(t *testing.T, name, first, second string) {
		argv := []string{"prog-" + strings.ReplaceAll(name, "/", "_"), first, second}
		if slices.ContainsFunc(argv, func(word string) bool { return strings.ContainsRune(word, 0) || !utf8.ValidString(word) }) {
			t.Skip("CommandLine refuses such words")
		}
		if words := parsedWords(t, map[string]string{"VALUE": second}, argv); !slices.Equal(words, argv) {
			t.Fatalf("the guard read %q, want the executed %q", words, argv)
		}
	})
}

func TestTheGuardReadsTheProgramThatRuns(t *testing.T) {
	for _, argv := range [][]string{
		{"if", "then"},
		{"declare", "-x"},
		{"A=b", "c"},
		{"go", "test", "-run", "^TestX$"},
		{"my tool", "'", ""},
	} {
		if words := parsedWords(t, nil, argv); !slices.Equal(words, argv) {
			t.Errorf("the guard read %q, want the executed %q", words, argv)
		}
	}
}

func TestCommandLineRefusesWhatTheGuardCannotRead(t *testing.T) {
	for _, argv := range [][]string{nil, {""}, {"echo", "a\x00b"}, {"echo", "\xff"}} {
		if _, err := program.CommandLine(nil, argv); !errors.Is(err, program.ErrArgv) {
			t.Errorf("CommandLine(%q) = %v, want ErrArgv", argv, err)
		}
	}
	if _, err := program.CommandLine(map[string]string{"A B;rm": "x"}, []string{"true"}); !errors.Is(err, program.ErrEnvName) {
		t.Errorf("an env name that is shell syntax gave %v, want ErrEnvName", err)
	}
}

func TestInlineShellScriptsAreRefused(t *testing.T) {
	for _, argv := range [][]string{
		{"sh", "-c", "true"},
		{"/bin/bash", "-lc", "true"},
		{"bash", "-ec", "true"},
		{"zsh", "-c", "true"},
		{"pwsh", "-c", "Get-Date"},
		{"powershell.exe", "-Command", "Get-Date"},
		{`C:\Windows\System32\CMD.EXE`, "/c", "dir"},
		{"env", "A=1", "sh", "-c", "true"},
		{"timeout", "5", "bash", "-c", "true"},
		{"find", ".", "-exec", "sh", "-c", "true", ";"},
		{"bash"},
		{"sh", "-s"},
		{"sh", "-"},
		{"bash", "/dev/stdin"},
		{"bash", "-euo", "pipefail", "-c", "git checkout -- ."},
		{"bash", "+o", "history", "-c", "true"},
		{"bash", "-oc", "pipefail", "true"},
		{"bash", "-eo", "pipefail"},
		{"zsh", "-oextendedglob", "-c", "git checkout -- ."},
		{"bash", "-oO", "pipefail", "extglob", "-c", "git checkout -- ."},
		{"bash", "-login", "-c", "git checkout -- ."},
		{"bash", "-noprofile", "-c", "git checkout -- ."},
		{"bash", "-rcfile", "rc", "-c", "git checkout -- ."},
		{"sh", "-onoglob", "-c", "git checkout -- ."},
		{"zsh", "-fO", "-c", "git checkout -- ."},
		{"sh", "-oerrexit", "-c", "git checkout -- ."},
		{"sh", "-onounset", "-c", "git checkout -- ."},
		{"bash", "-e", "-rcfile", "true", "x"},
	} {
		if err := program.RefuseInlineShell(argv); !errors.Is(err, program.ErrInlineShell) {
			t.Errorf("RefuseInlineShell(%q) = %v, want ErrInlineShell", argv, err)
		}
	}
}

func TestScriptFilesAndOtherProgramsAreNotTakenForInlineShells(t *testing.T) {
	for _, argv := range [][]string{
		{"sh", "./script.sh"},
		{"bash", "script.sh", "-c"},
		{"pwsh", "-File", "script.ps1"},
		{"bash", "--version"},
		{"bash", "-norc", "script.sh"},
		{"bash", "-euo", "pipefail", "script.sh"},
		{"zsh", "-oextendedglob", "script.sh"},
		{"grep", "-c", "x", "file"},
		{"git", "-c", "a=b", "status"},
	} {
		if err := program.RefuseInlineShell(argv); err != nil {
			t.Errorf("RefuseInlineShell(%q) = %v, want it to run", argv, err)
		}
	}
}
