package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/conversation"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

// A long paste and a file go to the agent as references it can read in any
// stage, the user sees what they typed, and the copy of the paste is gone
// when the session closes. The user's own file stays.
func TestAttachmentsGoByReferenceAndAreCleanedUp(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	var log eventLog
	f := newFixture(t, func(opts *Options) { opts.WorkflowType, opts.TypeChosen, opts.Events = "ops", true, log.sink })
	own := filepath.Join(t.TempDir(), "report.txt")
	if err := os.WriteFile(own, []byte("the user's report"), 0o600); err != nil {
		t.Fatal(err)
	}
	pasted := strings.Repeat("a pasted line\n", 500)
	typed := "why does this fail? [Pasted text #1: 500 lines] see [File #2: report.txt]"
	if err := f.host.StartWith(typed, Attached{Files: []Attachment{
		{Label: "[Pasted text #1: 500 lines]", Name: "pasted.txt", Content: pasted},
		{Label: "[File #2: report.txt]", Path: own},
	}}); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool { return len(f.fake.Prompts()) == 1 }, "the first turn")
	sent := f.fake.Prompts()[0].Prompt[0].Text
	if !strings.HasPrefix(sent, typed) || strings.Contains(sent, "a pasted line") || !strings.Contains(sent, own) || !strings.Contains(sent, "500 lines") {
		t.Fatalf("the agent got:\n%s", sent)
	}
	match := regexp.MustCompile(`\[Pasted text #1: 500 lines\] is at (\S+)`).FindStringSubmatch(sent)
	if match == nil {
		t.Fatalf("no path for the paste in:\n%s", sent)
	}
	info, err := os.Stat(match[1])
	if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("the paste's file: %v, %v", info, err)
	}
	for _, path := range []string{match[1], own} {
		if !f.host.attached.Readable(fspath.ResolveLenient(path)) {
			t.Fatalf("%s cannot be read", path)
		}
	}
	if f.host.attached.Readable(filepath.Dir(own)) {
		t.Fatal("attaching a file opened its folder")
	}
	// Later messages show what was typed, in the queue as in the transcript.
	if err := f.host.InputWith(t.Context(), "and [File #3: report.txt]", Attached{Files: []Attachment{{Label: "[File #3: report.txt]", Path: own}}}, DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	for _, event := range log.all() {
		switch data := event.Data.(type) {
		case UserMessageData:
			if strings.Contains(data.Text, "<attached>") {
				t.Fatalf("the user is shown %q", data.Text)
			}
		case Queue:
			if strings.Contains(data.Text(), "<attached>") {
				t.Fatalf("the queue shows %q", data.Text())
			}
		}
	}
	if err := f.host.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	left, err := filepath.Glob(filepath.Join(conversation.PastedRoot(), "*"))
	if err != nil || len(left) != 0 {
		t.Fatalf("after closing, %v is left, %v", left, err)
	}
	if _, err := os.Stat(own); err != nil {
		t.Fatalf("the user's own file is gone: %v", err)
	}
}

func TestAttachedFileIsReadableButNotWritable(t *testing.T) {
	f := newFixture(t, nil)
	own := filepath.Join(t.TempDir(), "report.txt")
	if err := os.WriteFile(own, []byte("the user's report"), 0o600); err != nil {
		t.Fatal(err)
	}
	var asked []guard.Access
	f.host.workspaces = f.host.newWorkspaces(func(ctx context.Context, path string, mode guard.Access) error {
		asked = append(asked, mode)
		return errors.New("refused by the test")
	})
	if _, err := f.host.attached.Refer("read it", []Attachment{{Label: "[File #1: report.txt]", Path: own}}); err != nil {
		t.Fatal(err)
	}
	if err := f.host.workspaces.Allowed(t.Context(), own, guard.ReadAccess); err != nil {
		t.Fatalf("a read of the attached file was refused: %v", err)
	}
	if len(asked) != 0 {
		t.Fatalf("a read of the attached file asked the gate %d times, want 0", len(asked))
	}
	if err := f.host.workspaces.Allowed(t.Context(), own, guard.WriteAccess); err == nil {
		t.Fatal("a write to the attached file was allowed, want the gate to decide")
	}
	if !slices.Equal(asked, []guard.Access{guard.WriteAccess}) {
		t.Fatalf("the gate saw %v, want one write question", asked)
	}
}

func TestSpilledTextIsReadableButNotWritable(t *testing.T) {
	spill.Use(spill.Dir(t.TempDir()))
	f := newFixture(t, nil)
	path, err := spill.Keep("the whole output\n")
	if err != nil {
		t.Fatal(err)
	}
	var asked []guard.Access
	f.host.workspaces = f.host.newWorkspaces(func(ctx context.Context, path string, mode guard.Access) error {
		asked = append(asked, mode)
		return errors.New("refused by the test")
	})
	if err := f.host.workspaces.Allowed(t.Context(), path, guard.ReadAccess); err != nil {
		t.Fatalf("a read of the spilled text was refused: %v", err)
	}
	if err := f.host.workspaces.Allowed(t.Context(), path, guard.WriteAccess); err == nil {
		t.Fatal("a write to the spilled text was allowed, want the gate to decide")
	}
	if !slices.Equal(asked, []guard.Access{guard.WriteAccess}) {
		t.Fatalf("the gate saw %v, want one write question", asked)
	}
}

// What a killed session left behind goes when the next one starts.
func TestLeftoverPastesAreSweptAtTheNextStart(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	// No such process: its number is above what any system hands out.
	dead := filepath.Join(conversation.PastedRoot(), "2147483646-abc")
	if err := os.MkdirAll(dead, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".owner.lock", "1-pasted.txt"} {
		if err := os.WriteFile(filepath.Join(dead, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	newFixture(t, nil)
	if _, err := os.Stat(dead); !os.IsNotExist(err) {
		t.Fatalf("the leftover is still there: %v", err)
	}
}

// A first message with an image goes to home, whose model sees the image.
func TestTheFirstCodingMessageKeepsItsImage(t *testing.T) {
	f := newFixture(t, func(opts *Options) { opts.WorkflowType, opts.TypeChosen = coding.Name, true })
	img := llm.Image{MediaType: "image/png", Data: []byte("\x89PNG\r\n\x1a\nfake")}
	if err := f.host.StartWith("fix the layout bug in this screenshot", Attached{Images: []llm.Image{img}}); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool { return len(f.fake.Prompts()) > 0 }, "the first turn")
	if blocks := f.fake.Prompts()[0].Prompt; len(blocks) != 2 || blocks[1].Type != "image" {
		t.Fatalf("prompt blocks = %+v", blocks)
	}
}
