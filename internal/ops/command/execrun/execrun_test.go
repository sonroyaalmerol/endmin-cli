package execrun_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/execrun"
)

func TestCancellationAfterOutput(t *testing.T) {
	const helper = "ENDMIN_RUNNER_CHILD"
	if os.Getenv(helper) == "1" {
		if _, err := fmt.Println("ready"); err != nil {
			t.Fatal(err)
		}
		return
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	opts := command.RunOpts{Env: []string{helper + "=1"}, Timeout: 10 * time.Second}
	var ready bool
	result, err := (execrun.Runner{}).Run(ctx, os.Args[0], []string{"-test.run=^TestCancellationAfterOutput$"}, opts, func(line string) {
		if line == "ready" {
			ready = true
			cancel()
		}
	})
	if err != nil || !ready || !result.Killed {
		t.Fatalf("ready=%v, result=%+v, err=%v", ready, result, err)
	}
}

const (
	stderrHelperEnv = "ENDMIN_EXECRUN_STDERR_HELPER"
	longLineEnv     = "ENDMIN_EXECRUN_LONGLINE_HELPER"
	atCapHelperEnv  = "ENDMIN_EXECRUN_ATCAP_HELPER"
	longLineBytes   = 300 << 10
	lineCapBytes    = 256 << 10
	raceExitSleep   = "GORACE=atexit_sleep_ms=0"
)

func TestStderrProgressResetsIdleTimeout(t *testing.T) {
	if os.Getenv(stderrHelperEnv) == "1" {
		if _, err := fmt.Println("ready"); err != nil {
			t.Fatal(err)
		}
		for range 6 {
			if _, err := fmt.Fprintln(os.Stderr, "tick"); err != nil {
				t.Fatal(err)
			}
			time.Sleep(250 * time.Millisecond)
		}
		os.Exit(0)
	}
	opts := command.RunOpts{Env: []string{stderrHelperEnv + "=1", raceExitSleep}, Timeout: 10 * time.Second, Idle: time.Second}
	result, err := (execrun.Runner{}).Run(t.Context(), os.Args[0], []string{"-test.run=^TestStderrProgressResetsIdleTimeout$"}, opts, nil)
	must.OK(t, err)
	if result.Killed || result.Code != 0 {
		t.Fatalf("result = %+v, want completion; stderr progress must keep the idle timer alive", result)
	}
	if !strings.Contains(result.Stderr, "tick") {
		t.Fatalf("Stderr = %q, want the progress lines", result.Stderr)
	}
}

func TestMissingProgramReportsExitCodeOne(t *testing.T) {
	result, err := (execrun.Runner{}).Run(t.Context(), "endmin-no-such-program", nil, command.RunOpts{Timeout: 5 * time.Second}, nil)
	if err != nil {
		t.Fatalf("err = %v, want nil because a failed start is reported in the result", err)
	}
	if result.Code != 1 || result.Stderr == "" {
		t.Fatalf("result = %+v, want Code 1 and the start error in Stderr", result)
	}
}

func TestOversizedLineWithoutNewlineIsFlushed(t *testing.T) {
	if os.Getenv(longLineEnv) == "1" {
		if _, err := fmt.Fprint(os.Stdout, strings.Repeat("a", longLineBytes)); err != nil {
			t.Fatal(err)
		}
		os.Exit(0)
	}
	opts := command.RunOpts{Env: []string{longLineEnv + "=1", raceExitSleep}, Timeout: 10 * time.Second, MaxBuffer: 1 << 20}
	var maxLine, total int
	_, err := (execrun.Runner{}).Run(t.Context(), os.Args[0], []string{"-test.run=^TestOversizedLineWithoutNewlineIsFlushed$"}, opts, func(line string) {
		maxLine = max(maxLine, len(line))
		total += len(line)
	})
	must.OK(t, err)
	if maxLine != lineCapBytes {
		t.Fatalf("largest reported line = %d bytes, want the cap %d", maxLine, lineCapBytes)
	}
	if total < longLineBytes {
		t.Fatalf("reported %d bytes, want at least %d", total, longLineBytes)
	}
}

func TestLineAtCapIsNotSplit(t *testing.T) {
	if os.Getenv(atCapHelperEnv) == "1" {
		if _, err := fmt.Fprint(os.Stdout, strings.Repeat("a", lineCapBytes-1)+"\n"); err != nil {
			t.Fatal(err)
		}
		os.Exit(0)
	}
	opts := command.RunOpts{Env: []string{atCapHelperEnv + "=1", raceExitSleep}, Timeout: 10 * time.Second, MaxBuffer: 1 << 20}
	var lines []int
	_, err := (execrun.Runner{}).Run(t.Context(), os.Args[0], []string{"-test.run=^TestLineAtCapIsNotSplit$"}, opts, func(line string) {
		lines = append(lines, len(line))
	})
	must.OK(t, err)
	if len(lines) != 1 || lines[0] != lineCapBytes-1 {
		t.Fatalf("lines = %v, want one line of %d bytes without an early flush", lines, lineCapBytes-1)
	}
}

func TestACommandThatRunsOutOfTimeIsKilledWithItsChildren(t *testing.T) {
	const short = 300 * time.Millisecond
	for name, tc := range map[string]struct {
		script string
		opts   command.RunOpts
	}{
		"no time left":               {"sleep 60", command.RunOpts{Timeout: short}},
		"no time left, with a child": {"sleep 60; :", command.RunOpts{Timeout: short}},
		"silent":                     {"echo start; sleep 60", command.RunOpts{Timeout: 50 * time.Second, Idle: short}},
		"silent, with a child":       {"echo start; sleep 60; :", command.RunOpts{Timeout: 50 * time.Second, Idle: short}},
		"never silent":               {"while true; do echo x; sleep 0.05; done", command.RunOpts{Timeout: 2 * short, Idle: short}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc.opts.Cwd = t.TempDir()
			started := time.Now()
			result, err := (execrun.Runner{}).Run(t.Context(), "sh", []string{"-c", tc.script}, tc.opts, nil)
			if err != nil || !result.Killed || result.Code == 0 || time.Since(started) > 30*time.Second {
				t.Fatalf("result = %+v, %v after %s; want it killed", result, err, time.Since(started))
			}
		})
	}
}

func TestLinesArriveWhileTheCommandRuns(t *testing.T) {
	var lines []string
	dir := t.TempDir()
	live, err := (execrun.Runner{}).Run(t.Context(), "sh", []string{"-c", "echo one; while [ ! -e seen ]; do sleep 0.05; done; printf two"}, command.RunOpts{Cwd: dir, Timeout: 30 * time.Second}, func(line string) {
		lines = append(lines, line)
		if err := os.WriteFile(filepath.Join(dir, "seen"), nil, 0o600); err != nil {
			t.Error(err)
		}
	})
	if err != nil || live.Code != 0 || live.Killed || live.Truncated || live.Stdout != "one\ntwo" || !slices.Equal(lines, []string{"one", "two"}) {
		t.Fatalf("result = %+v, %v, lines %q", live, err, lines)
	}
}

func TestKeptOutputIsCappedAndLinesAreNot(t *testing.T) {
	var lines []string
	result, err := (execrun.Runner{}).Run(t.Context(), "sh", []string{"-c", "head -c 20000 /dev/zero | tr '\\0' 'a'; echo; echo final; echo err >&2"}, command.RunOpts{Cwd: t.TempDir(), Timeout: 30 * time.Second, MaxBuffer: 1024}, func(line string) {
		if line != "err" {
			lines = append(lines, line)
		}
	})
	if err != nil || !result.Truncated || result.Stdout != "final\n" || result.Stderr != "err\n" {
		t.Fatalf("result = %+v, %v", result, err)
	}
	if !slices.Equal(lines, []string{strings.Repeat("a", 20000), "final"}) {
		t.Fatalf("%d lines, want the long one whole and the last", len(lines))
	}
}
