package core

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
)

// recordingRunner records the command names it is asked to run and answers with
// the name, so a test can see which binary a core actually spawns.
type recordingRunner struct {
	names []string
}

func (r *recordingRunner) Run(_ context.Context, name string, _ []string, _ worker.RunOpts, _ func(string)) (worker.Result, error) {
	r.names = append(r.names, name)
	return worker.Result{Stdout: name}, nil
}

func TestAgyPathRunnerRewritesOnlyAgy(t *testing.T) {
	base := &recordingRunner{}
	runner := agyPathRunner{base: base, agyPath: "/opt/agy/bin/agy"}
	if _, err := runner.Run(context.Background(), "agy", []string{"models"}, worker.RunOpts{}, nil); err != nil {
		t.Fatalf("Run(agy): %v", err)
	}
	if _, err := runner.Run(context.Background(), "git", []string{"status"}, worker.RunOpts{}, nil); err != nil {
		t.Fatalf("Run(git): %v", err)
	}
	want := []string{"/opt/agy/bin/agy", "git"}
	if !slices.Equal(base.names, want) {
		t.Fatalf("commands = %v, want %v", base.names, want)
	}
}

func TestRunnerWithoutAgyPathIsNil(t *testing.T) {
	c := newEnvCore(t)
	if runner := c.runner(); runner != nil {
		t.Fatalf("runner = %T, want nil without agyPath, env, home and runner", runner)
	}
}

func TestRunnerWrapsTheConfiguredAgyPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake agy binary is a shell script")
	}
	fakeAgy := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(fakeAgy, []byte("#!/bin/sh\nprintf 'agy %s' \"$*\"\n"), 0o700); err != nil {
		t.Fatalf("write the fake agy: %v", err)
	}
	c := newEnvCore(t, WithAgyPath("  "+fakeAgy+"  "))
	runner := c.runner()
	wrapped, ok := runner.(agyPathRunner)
	if !ok {
		t.Fatalf("runner = %T, want agyPathRunner", runner)
	}
	if wrapped.agyPath != fakeAgy {
		t.Fatalf("agyPath = %q, want the trimmed configured path", wrapped.agyPath)
	}
	result, err := runner.Run(context.Background(), "agy", []string{"models"}, worker.RunOpts{}, nil)
	if err != nil {
		t.Fatalf("Run(agy): %v", err)
	}
	// The rewrite happens before the lookup, so the bare "agy" name resolved to the
	// configured binary instead of whatever the host has on PATH.
	if result.Stdout != "agy models" {
		t.Fatalf("stdout = %q, want the configured binary's answer", result.Stdout)
	}
}

func TestRunnerKeepsTheInjectedRunner(t *testing.T) {
	injected := &recordingRunner{}
	c := newEnvCore(t, WithRunner(injected), WithAgyPath("/opt/agy/bin/agy"))
	if runner := c.runner(); runner != injected {
		t.Fatalf("runner = %T, want the injected runner unwrapped", runner)
	}
	if _, err := c.runner().Run(context.Background(), "agy", nil, worker.RunOpts{}, nil); err != nil {
		t.Fatalf("Run(agy): %v", err)
	}
	if want := []string{"agy"}; !slices.Equal(injected.names, want) {
		t.Fatalf("commands = %v, want %v", injected.names, want)
	}
}
