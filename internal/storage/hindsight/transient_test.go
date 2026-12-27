package hindsight

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/edit/transaction"
)

const maxHashAllocs = 16

type observed struct {
	tool   string
	args   string
	result string
	failed bool
}

func observe(e *Engine, session string, o observed) []string {
	return e.Observe(session, o.tool, json.RawMessage(o.args), o.result, o.failed)
}

var (
	readNotes   = observed{tool: "read_file", args: `{"path":"notes.txt","limit":5}`, result: "1\told text"}
	absentGrep  = observed{tool: "grep_search", args: `{"pattern":"absent"}`, result: "[0 matches in 0 files | limit hit: no]"}
	editSuccess = observed{tool: "edit_file", args: `{"path":"a.go","old":"a","new":"b"}`, result: "replaced 1 occurrence(s)"}
)

func TestARepeatedTransientCallIsWarnedFromItsSecondTime(t *testing.T) {
	cases := map[string]struct {
		call observed
		want transientKind
	}{
		"unchanged read":        {readNotes, unchangedRead},
		"empty grep":            {absentGrep, emptySearch},
		"empty glob":            {observed{tool: "glob_files", args: `{"pattern":"*.rs"}`, result: "[0 of 0 matches | scanned 3]"}, emptySearch},
		"absent old string":     {observed{tool: "edit_file", args: `{"path":"a.go","old":"x","new":"y"}`, result: "the old string does not occur in a.go", failed: true}, staleEdit},
		"changed file":          {observed{tool: "write", args: `{"path":"a.go"}`, result: "a.go changed since you saw it, where you change it too.", failed: true}, staleEdit},
		"file changed mid edit": {observed{tool: "edit_file", args: `{"path":"b.go"}`, result: "b.go: " + transaction.ErrChanged.Error(), failed: true}, staleEdit},
		"unmatched pattern":     {observed{tool: "project_check", args: `{"kind":"test","run":"No"}`, result: "go test ./...: pass, but no test matched: check the run pattern"}, emptyTestFilter},
		"empty project check":   {observed{tool: "project_check", args: `{"kind":"test","run":"Nope"}`, result: "go test ./...: no tests ran, check the filter and test discovery"}, emptyTestFilter},
		"missing program":       {observed{tool: "run_program", args: `{"argv":["nope"]}`, result: `exec: "nope": ` + exec.ErrNotFound.Error(), failed: true}, unavailableCommand},
		"program not installed": {observed{tool: "run_program", args: `{"argv":["gh"]}`, result: "gh is not installed, or not on PATH: missing", failed: true}, unavailableCommand},
		"wrong runner":          {observed{tool: "project_check", args: `{"kind":"test","runner":"cargo"}`, result: `no matching test check for runner "cargo".`, failed: true}, wrongRunner},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := openTestEngine(t, t.TempDir(), "repo")
			if notes := observe(e, "s", c.call); len(notes) != 0 {
				t.Fatalf("first call returned %q, want no warning before a repeat", notes)
			}
			if notes := observe(e, "s", c.call); !slices.Equal(notes, []string{string(c.want)}) {
				t.Fatalf("second call returned %q, want the warning %q", notes, c.want)
			}
		})
	}
}

func TestAnEmptyFilterOfRunProgramIsWarnedThoughItsTimingDiffers(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	call := observed{tool: "run_program", args: `{"argv":["go","test","-run","Nope"]}`, result: "ok\tpkg\t0.003s [no tests to run]\nexit code: 0"}
	observe(e, "s", call)
	call.result = "ok\tpkg\t0.004s [no tests to run]\nexit code: 0"
	if notes := observe(e, "s", call); !slices.Equal(notes, []string{string(emptyTestFilter)}) {
		t.Fatalf("second empty run returned %q, want the empty filter warning", notes)
	}
}

func TestInputThatDiffersOnlyInFieldOrderIsTheSameCall(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	observe(e, "s", readNotes)
	reordered := readNotes
	reordered.args = `{"limit":5, "path":"notes.txt"}`
	if notes := observe(e, "s", reordered); len(notes) != 1 {
		t.Fatalf("reordered input returned %q, want the unchanged read warning", notes)
	}
}

func TestOtherInputIsNotWarned(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	observe(e, "s", readNotes)
	further := readNotes
	further.args = `{"path":"notes.txt","limit":9}`
	if notes := observe(e, "s", further); len(notes) != 0 {
		t.Fatalf("other input returned %q, want no warning", notes)
	}
}

func TestAReadThatChangedIsNotWarned(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	observe(e, "s", readNotes)
	changed := readNotes
	changed.result = "1\tnew text"
	if notes := observe(e, "s", changed); len(notes) != 0 {
		t.Fatalf("changed content returned %q, want no warning", notes)
	}
}

func TestASearchThatFindsSomethingClearsItsWarning(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	observe(e, "s", absentGrep)
	found := absentGrep
	found.result = "a.go:1:absent\n[1 matches in 1 files]"
	observe(e, "s", found)
	if notes := observe(e, "s", absentGrep); len(notes) != 0 {
		t.Fatalf("empty search after a hit returned %q, want no warning", notes)
	}
}

func TestANewWorkspaceRevisionClearsAWarning(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	revision := "before"
	e.WorkspaceRevision = func() string { return revision }
	observe(e, "s", absentGrep)
	revision = "after"
	if notes := observe(e, "s", absentGrep); len(notes) != 0 {
		t.Fatalf("search at a new revision returned %q, want no warning for the new workspace", notes)
	}
}

func TestACommandThatLeavesTheWorkspaceAloneKeepsWarnings(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	e.WorkspaceRevision = func() string { return "same" }
	observe(e, "s", absentGrep)
	observe(e, "s", observed{tool: "run_program", args: `{"argv":["git","status"]}`, result: "clean"})
	if notes := observe(e, "s", absentGrep); len(notes) != 1 {
		t.Fatalf("search after a read-only command returned %q, want the empty search warning", notes)
	}
}

func TestACallThatCannotBeWarnedDoesNotAskForTheRevision(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	asked := 0
	e.WorkspaceRevision = func() string { asked++; return "same" }
	observe(e, "s", editSuccess)
	observe(e, "s", readNotes)
	if asked != 0 {
		t.Fatalf("revision was read %d times, want none for an edit or a read keyed by its content", asked)
	}
}

func TestArgumentsInAnotherOrderAreAnotherCall(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	call := observed{tool: "run_program", args: `{"argv":["a","b"]}`, result: `exec: "a": ` + exec.ErrNotFound.Error(), failed: true}
	observe(e, "s", call)
	call.args = `{"argv":["b","a"]}`
	if notes := observe(e, "s", call); len(notes) != 0 {
		t.Fatalf("swapped arguments returned %q, want no warning", notes)
	}
}

func TestInputIsHashedWithoutDecodingItIntoValues(t *testing.T) {
	args := json.RawMessage(`{"argv":[` + strings.Repeat(`"argument",`, 64) + `"last"]}`)
	if allocs := testing.AllocsPerRun(100, func() { inputHash(args) }); allocs > maxHashAllocs {
		t.Fatalf("hashing 65 arguments allocated %.0f times, want at most %d on the path of every tool call", allocs, maxHashAllocs)
	}
}

func TestWarningsStayInTheirSession(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	observe(e, "first", absentGrep)
	if notes := observe(e, "second", absentGrep); len(notes) != 0 {
		t.Fatalf("another session returned %q, want no warning", notes)
	}
}

func TestOnlyTheLatestWarningsAreKept(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	search := func(i int) []string {
		call := absentGrep
		call.args = fmt.Sprintf(`{"pattern":"p%d"}`, i)
		return observe(e, "s", call)
	}
	for i := range warningRingSize + 1 {
		search(i)
	}
	if notes := search(1); len(notes) != 1 {
		t.Fatalf("oldest kept search returned %q, want a warning", notes)
	}
	if notes := search(0); len(notes) != 0 {
		t.Fatalf("evicted search returned %q, want no warning", notes)
	}
}

func TestTemporaryFailuresLeaveNoRule(t *testing.T) {
	cases := map[string]observed{
		"outage":          {tool: "run_program", args: `{"argv":["curl","x"]}`, result: "error: dial tcp: connection refused", failed: true},
		"missing program": {tool: "run_program", args: `{"argv":["nope"]}`, result: `exec: "nope": ` + exec.ErrNotFound.Error(), failed: true},
		"stale edit":      {tool: "edit_file", args: `{"path":"a.go","old":"x","new":"y"}`, result: "the old string does not occur in a.go", failed: true},
	}
	for name, call := range cases {
		t.Run(name, func(t *testing.T) {
			e := openTestEngine(t, t.TempDir(), "repo")
			for range repeatK {
				observe(e, "s", call)
			}
			if rules := e.Rules(); len(rules) != 0 {
				t.Fatalf("rules = %+v, want none from a temporary failure", rules)
			}
		})
	}
}

func TestATemporaryFailureIsNotMinedAsAFix(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	observe(e, "s", observed{tool: "run_program", args: `{"argv":["curl","x"]}`, result: "error: connection refused", failed: true})
	observe(e, "s", observed{tool: "run_program", args: `{"argv":["curl","--retry","3","x"]}`, result: "ok"})
	if rules := e.Rules(); len(rules) != 0 {
		t.Fatalf("rules = %+v, want no fix learned from an outage", rules)
	}
}

func TestARunThatMatchedNoTestIsNotLearnedAsAFix(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	observe(e, "s", observed{tool: "run_program", args: `{"argv":["go","test","./a"]}`, result: "error: build failed", failed: true})
	observe(e, "s", observed{tool: "run_program", args: `{"argv":["go","test","-run","Nope","./a"]}`, result: "ok\tpkg\t0.003s [no tests to run]"})
	if rules := e.Rules(); len(rules) != 0 {
		t.Fatalf("rules = %+v, want no fix learned from a run without tests", rules)
	}
}

func TestTransientWarningsAreNotStored(t *testing.T) {
	dir := t.TempDir()
	e := openTestEngine(t, dir, "repo")
	observe(e, "s", absentGrep)
	observe(e, "s", absentGrep)
	reopened := openTestEngine(t, dir, "repo")
	if notes := observe(reopened, "s", absentGrep); len(notes) != 0 || len(reopened.Rules()) != 0 {
		t.Fatalf("after reopening: notes %q, rules %+v, want neither", notes, reopened.Rules())
	}
}
