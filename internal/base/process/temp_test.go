//go:build unix

package process_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
)

func shell(t *testing.T, script string, timeout time.Duration) process.RunResult {
	t.Helper()
	result, err := process.RunCommand(t.Context(), t.TempDir(), []string{"sh", "-c", script}, nil, timeout, 0)
	must.OK(t, err)
	return result
}

func useTemp(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	process.UseTemp(root)
	t.Cleanup(func() { process.UseTemp("") })
	return root
}

func TestAStoppedCommandLeavesNothing(t *testing.T) {
	root := useTemp(t)
	dir := strings.TrimSpace(shell(t, `echo kept > "$TMPDIR/kept"; echo "$TMPDIR"`, time.Minute).Stdout)
	if filepath.Dir(dir) != root {
		t.Fatalf("TMPDIR = %q, want one within %q", dir, root)
	}
	if got := shell(t, `cat "$TMPDIR/kept"; mkdir -p "$TMPDIR/build/ro"; touch "$TMPDIR/build/ro/x"; chmod 500 "$TMPDIR/build/ro"; sleep 60`, 300*time.Millisecond); !got.TimedOut || got.Stdout != "kept\n" {
		t.Fatalf("result = %+v", got)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "kept" {
		t.Fatalf("left %v, %v; want only what the command that ended by itself kept", entries, err)
	}
	must.OK(t, process.TidyTemp(time.Now().Add(-time.Hour)))
	if _, err := os.Stat(filepath.Join(dir, "kept")); err != nil {
		t.Fatalf("a recent file is gone: %v", err)
	}
	must.OK(t, process.TidyTemp(time.Now().Add(time.Hour)))
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("an old file stayed: %v, %v", entries, err)
	}
}

func TestCommandsAtOnceHaveTheirOwnDirectoriesAndLaterOnesReuseThem(t *testing.T) {
	useTemp(t)
	env := func() (string, *process.Temp) {
		vars, temp, err := process.NewTemp([]string{"TMPDIR=/elsewhere"})
		must.OK(t, err)
		return vars[1], temp
	}
	first, a := env()
	second, b := env()
	if first == second {
		t.Fatalf("two running commands share %s", first)
	}
	must.OK(t, a.Close(false))
	again, c := env()
	if again != first {
		t.Fatalf("got %s, want %s again: the Go tool keeps test results only for the same TMPDIR", again, first)
	}
	must.OK(t, b.Close(false))
	must.OK(t, c.Close(false))
}

func BenchmarkTemp(b *testing.B) {
	process.UseTemp(b.TempDir())
	b.Cleanup(func() { process.UseTemp("") })
	env := os.Environ()
	b.ReportAllocs()
	for b.Loop() {
		_, temp, err := process.NewTemp(env)
		must.OK(b, err)
		must.OK(b, temp.Close(true))
	}
}
