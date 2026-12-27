package undo_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/undo"
	"github.com/sonroyaalmerol/endmin-cli/internal/git/snapshots"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

type host struct {
	cwd      string
	agentDir string
	env      []string
}

func (h host) Cwd() string                            { return h.cwd }
func (h host) AgentDir() string                       { return h.agentDir }
func (h host) Env() []string                          { return h.env }
func (h host) WorkDirs() []string                     { return nil }
func (h host) Log() *slog.Logger                      { return slog.New(slog.NewTextHandler(io.Discard, nil)) }
func (h host) Spawn(func()) bool                      { return false }
func (h host) ToolKnown(string) bool                  { return false }
func (h host) Notify(string, string)                  {}
func (h host) SessionID() string                      { return "session" }
func (h host) LastRequest() (string, string, bool)    { return "", "", false }
func (h host) HasUI() bool                            { return false }
func (h host) Busy() bool                             { return false }
func (h host) Editor(context.Context, string, string) {}
func (h host) Enqueue(func(context.Context) error)    {}
func (h host) AddNote(string)                         {}
func (h host) EmitError(string, string)               {}
func (h host) UserContext() context.Context           { return context.Background() }
func (h host) Select(context.Context, string, []string) (string, bool) {
	return "", false
}
func (h host) DriverChanged(context.Context, string, json.RawMessage, []string) ([]string, string) {
	return nil, ""
}

func newChangeLogHost(t *testing.T) (host, context.Context) {
	t.Helper()
	testkit.RequireGit(t)
	root := testkit.GitRepo(t)
	testkit.Git(t, root, "config", "user.name", "test")
	testkit.Git(t, root, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, root, "add", "a.txt")
	testkit.Git(t, root, "commit", "-qm", "add a")
	env := append(os.Environ(),
		"GIT_AUTHOR_NAME=test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test",
		"GIT_COMMITTER_EMAIL=test@example.com",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_SYSTEM="+os.DevNull,
	)
	return host{cwd: root, agentDir: t.TempDir(), env: env}, t.Context()
}

func TestRunScriptWriteFalseSkipsSnapshot(t *testing.T) {
	h, ctx := newChangeLogHost(t)
	changes := undo.NewChangeLog(h)
	done := changes.Watch(ctx, toolloop.RunScriptToolName, json.RawMessage(`{"code":"package main","write":false}`))
	if err := os.WriteFile(filepath.Join(h.cwd, "a.txt"), []byte("two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	done()
	if _, err := changes.Recorded(ctx).Undo(ctx); !errors.Is(err, snapshots.ErrNothing) {
		t.Fatalf("run_script with write=false recorded an undoable change, err = %v, want ErrNothing", err)
	}
}

func TestAListOfEditsIsUndoneWithoutWhatTheUserChangedBefore(t *testing.T) {
	h, ctx := newChangeLogHost(t)
	put := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(h.cwd, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	changes := undo.NewChangeLog(h)
	changes.Watch(ctx, toolloop.RunProgramToolName, nil)()
	put("a.txt", "the user's a\n")
	put("b.txt", "the user's b\n")
	done := changes.Watch(ctx, toolloop.EditFileToolName, json.RawMessage(`{"edits":[{"path":"a.txt"},{"path":"b.txt"}]}`))
	put("a.txt", "the model's a\n")
	put("b.txt", "the model's b\n")
	done()
	workspace := changes.Recorded(ctx)
	plan, err := workspace.Undo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := workspace.Apply(ctx, plan, false); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"a.txt": "the user's a\n", "b.txt": "the user's b\n"} {
		if got, err := os.ReadFile(filepath.Join(h.cwd, name)); err != nil || string(got) != want {
			t.Errorf("%s after undo = %q, %v, want %q as before the edits", name, got, err, want)
		}
	}
}

func TestRunScriptWriteTrueRecordsSnapshot(t *testing.T) {
	h, ctx := newChangeLogHost(t)
	changes := undo.NewChangeLog(h)
	done := changes.Watch(ctx, toolloop.RunScriptToolName, json.RawMessage(`{"code":"package main","write":true}`))
	if err := os.WriteFile(filepath.Join(h.cwd, "a.txt"), []byte("two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	done()
	plan, err := changes.Recorded(ctx).Undo(ctx)
	if err != nil {
		t.Fatalf("Undo after run_script with write=true = %v, want a recorded change", err)
	}
	if len(plan.Changes) != 1 || plan.Changes[0].Path != "a.txt" {
		t.Fatalf("Undo changes = %+v, want a.txt", plan.Changes)
	}
}
