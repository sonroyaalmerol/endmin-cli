package workspaces

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

type run struct {
	dirs     []string
	attached string
}

func (r *run) SessionID() string             { return "" }
func (r *run) WorkDirs() []string            { return r.dirs }
func (r *run) ShellGuard() string            { return "" }
func (r *run) Attached(resolved string) bool { return resolved == r.attached }
func (r *run) RunFile(string) bool           { return false }
func (r *run) RunFiles() *toolloop.Mount     { return nil }

func table(t *testing.T) (*Table, *run, string) {
	t.Helper()
	top := fspath.ResolveLenient(t.TempDir())
	for _, dir := range []string{"project", "extra", "agent", "elsewhere"} {
		testkit.Must(t, os.Mkdir(filepath.Join(top, dir), 0o700))
	}
	host := &run{}
	refuse := func(context.Context, string, guard.Access) error { return errors.New("refused by the test") }
	return New(host, Options{Outside: refuse, Cwd: filepath.Join(top, "project"), AgentDir: filepath.Join(top, "agent"), Log: slog.New(slog.DiscardHandler)}), host, top
}

func TestANewDirectoryAppliesToTheNextCall(t *testing.T) {
	w, host, top := table(t)
	extra := filepath.Join(top, "extra")
	input := map[string]any{"path": filepath.Join(extra, "a.txt")}
	set, err := w.For(toolloop.ReadToolName, input)
	testkit.Must(t, err)
	if set.Root != filepath.Join(top, "project") {
		t.Fatalf("root = %s, want the working directory while the other is not added", set.Root)
	}
	host.dirs = []string{extra}
	set, err = w.For(toolloop.ReadToolName, input)
	testkit.Must(t, err)
	if set.Root != extra {
		t.Fatalf("root = %s, want %s", set.Root, extra)
	}
}

func TestTheAgentDirectoryIsNoWorkspace(t *testing.T) {
	w, host, top := table(t)
	host.dirs = []string{filepath.Join(top, "agent", "inner")}
	if got := len(w.Sets()); got != 1 {
		t.Fatalf("%d workspaces, want only the working directory", got)
	}
	if _, err := w.For(toolloop.ReadToolName, map[string]any{"path": filepath.Join(top, "agent", "settings.db")}); !errors.Is(err, ErrAgentDirPath) {
		t.Fatalf("err = %v, want %v", err, ErrAgentDirPath)
	}
}

func TestAnAttachedFileCanBeReadButNotWritten(t *testing.T) {
	w, host, top := table(t)
	host.attached = filepath.Join(top, "elsewhere", "notes.md")
	testkit.Must(t, w.Allowed(t.Context(), host.attached, guard.ReadAccess))
	if err := w.Allowed(t.Context(), host.attached, guard.WriteAccess); err == nil {
		t.Fatal("a file outside the run's directories may be written without asking")
	}
}
