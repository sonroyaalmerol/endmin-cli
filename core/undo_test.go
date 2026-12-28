package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/undo"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

// changeDesk answers the questions of /undo and keeps what was shown.
type changeDesk struct {
	mu      sync.Mutex
	host    *Host
	yes     bool
	silent  bool // nobody answers
	dropped []string
	shown   []string
	notices []string
}

func (d *changeDesk) sink(event HostEvent) {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch data := event.Data.(type) {
	case uiNotify:
		d.notices = append(d.notices, data.Message)
	case uiResolved:
		d.dropped = append(d.dropped, data.RequestID)
	case uiRequest:
		d.shown = append(d.shown, data.Title+"\n"+data.Content)
		if d.silent {
			return
		}
		answer := ""
		if data.Kind == "select" {
			answer = data.Options[len(data.Options)-1]
			if d.yes {
				answer = data.Options[0]
			}
		}
		if err := d.host.RespondUI(data.RequestID, answer, true); err != nil {
			panic(err)
		}
	}
}

func (d *changeDesk) last(t *testing.T, of *[]string, want string) string {
	t.Helper()
	found := ""
	testkit.WaitFor(t, 10*time.Second, func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		at := slices.IndexFunc(*of, func(text string) bool { return strings.Contains(text, want) })
		if at < 0 {
			return false
		}
		found = (*of)[at]
		*of = nil
		return true
	}, want)
	return found
}

type undoFixture struct {
	*hostFixture
	t       *testing.T
	desk    *changeDesk
	prompts chan string
	edit    func(call func(tool, args string))
}

func newUndoFixture(t *testing.T) *undoFixture {
	t.Helper()
	return newUndoFixtureIn(t, testkit.GitRepo(t))
}

func newUndoFixtureIn(t *testing.T, cwd string) *undoFixture {
	t.Helper()
	desk := &changeDesk{yes: true}
	f := &undoFixture{t: t, desk: desk, prompts: make(chan string, 8), hostFixture: newFixture(t, func(opts *Options) {
		opts.Cwd = cwd
		opts.HasUI = true
		opts.TypeChosen = true
		opts.UITimeout = 10 * time.Second
		opts.Events = desk.sink
	})}
	desk.host = f.host
	f.host.SetActive([]string{toolloop.ReadToolName, toolloop.EditToolName, toolloop.WriteToolName, toolloop.RunProgramToolName})
	f.fake.SetScript(testkit.Script{PromptHook: func(ctx context.Context, prompt acp.PromptParams) {
		if f.edit != nil {
			f.edit(func(tool, args string) {
				result, err := f.host.toolHandler().Call(ctx, tool, json.RawMessage(args), nil)
				if err != nil || result.IsError {
					t.Errorf("%s = %+v, %v", tool, result, err)
				}
			})
		}
		f.prompts <- testkit.PromptText(prompt)
	}})
	return f
}

// turn sends text and has the model make edit; it returns the prompt.
func (f *undoFixture) turn(text string, edit func(call func(tool, args string))) string {
	f.t.Helper()
	f.edit = edit
	if err := f.host.Input(f.t.Context(), text, DeliverAsFollowUp); err != nil {
		f.t.Fatal(err)
	}
	prompt := <-f.prompts
	f.idle()
	return prompt
}

func (f *undoFixture) idle() {
	f.t.Helper()
	testkit.WaitFor(f.t, 10*time.Second, func() bool { return !f.host.queue.Busy() }, "the turn to end")
}

// closed waits until the last question is gone: a command that comes while it
// is open is dropped, and an answered one is still open for a moment.
func (f *undoFixture) closed() {
	f.t.Helper()
	testkit.WaitFor(f.t, 10*time.Second, f.host.changes.Idle, "the question to close")
}

func (f *undoFixture) command(name string) {
	f.t.Helper()
	if err := f.host.Input(f.t.Context(), "/"+name, DeliverAsFollowUp); err != nil {
		f.t.Fatal(err)
	}
}

func (f *undoFixture) read(name string) string {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.host.Cwd(), name))
	if err != nil {
		return "(none)"
	}
	return string(data)
}

func TestUndoPutsBackWhatTheModelChangedAndTellsIt(t *testing.T) {
	f := newUndoFixture(t)
	if err := os.WriteFile(filepath.Join(f.host.Cwd(), "a.txt"), []byte("mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.turn("change the greeting", func(call func(tool, args string)) {
		call(toolloop.WriteToolName, `{"path":"a.txt","content":"model\n"}`)
		if runtime.GOOS == "windows" {
			call(toolloop.WriteToolName, `{"path":"b.txt","content":"made"}`)
			return
		}
		call(toolloop.RunProgramToolName, `{"argv":["tee","b.txt"],"stdin":"made"}`)
	})
	if f.read("a.txt") != "model\n" || f.read("b.txt") != "made" {
		t.Fatalf("a = %q, b = %q", f.read("a.txt"), f.read("b.txt"))
	}

	f.command(CmdChanges)
	if diff := f.desk.last(t, &f.desk.shown, "Changes for"); !strings.Contains(diff, "change the greeting") || !strings.Contains(diff, "-mine\n+model") {
		t.Fatalf("changes = %s", diff)
	}
	f.closed()

	f.desk.yes = false
	f.command(CmdUndo)
	f.desk.last(t, &f.desk.shown, "Undo what was changed for “change the greeting”")
	f.desk.yes = true
	f.closed()
	if f.read("a.txt") != "model\n" {
		t.Fatal("it undid although the user said no")
	}

	f.command(CmdUndo)
	question := f.desk.last(t, &f.desk.shown, "Undo what was changed")
	if !strings.Contains(question, "change   a.txt  +1 −1") || !strings.Contains(question, "delete   b.txt") {
		t.Fatalf("question = %s", question)
	}
	f.desk.last(t, &f.desk.notices, "Undid the changes to 2 files. /redo")
	if f.read("a.txt") != "mine\n" || f.read("b.txt") != "(none)" {
		t.Fatalf("a = %q, b = %q", f.read("a.txt"), f.read("b.txt"))
	}
	f.idle()
	if prompt := f.turn("now what", nil); !strings.Contains(prompt, "The user ran /undo") || !strings.Contains(prompt, "a.txt, b.txt") || !strings.HasSuffix(prompt, "now what") {
		t.Fatalf("prompt = %q", prompt)
	}
	if prompt := f.turn("and now", nil); strings.Contains(prompt, "/undo") {
		t.Fatalf("told twice: %q", prompt)
	}

	// A turn that changed nothing does not stand in the way of /redo.
	f.command(CmdRedo)
	f.desk.last(t, &f.desk.notices, "Brought back the changes to 2 files")
	if f.read("a.txt") != "model\n" || f.read("b.txt") != "made" {
		t.Fatalf("a = %q, b = %q", f.read("a.txt"), f.read("b.txt"))
	}
}

func TestUndoWaitsForTheTurnAndSaysWhenThereIsNothing(t *testing.T) {
	f := newUndoFixture(t)
	f.command(CmdUndo)
	f.desk.last(t, &f.desk.notices, undo.NothingToUndo)
	f.turn("work", func(call func(tool, args string)) {
		f.command(CmdUndo)
		f.desk.last(t, &f.desk.notices, "waits until the files are at rest")
		call(toolloop.WriteToolName, `{"path":"a.txt","content":"model\n"}`)
	})
	if err := os.WriteFile(filepath.Join(f.host.Cwd(), "a.txt"), []byte("the user's\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.command(CmdUndo)
	if question := f.desk.last(t, &f.desk.shown, "None of it can be put back"); !strings.Contains(question, "Left alone, as they changed since:\n  a.txt") {
		t.Fatalf("question = %s", question)
	}
	f.desk.last(t, &f.desk.notices, "Skipped. /undo goes one message further")
	if f.read("a.txt") != "the user's\n" {
		t.Fatal("the user's change is gone")
	}
}
