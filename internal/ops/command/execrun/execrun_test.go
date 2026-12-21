package execrun_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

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
		for range 12 {
			if _, err := fmt.Fprintln(os.Stderr, "tick"); err != nil {
				t.Fatal(err)
			}
			time.Sleep(50 * time.Millisecond)
		}
		os.Exit(0)
	}
	opts := command.RunOpts{Env: []string{stderrHelperEnv + "=1", raceExitSleep}, Timeout: 10 * time.Second, Idle: 300 * time.Millisecond}
	result, err := (execrun.Runner{}).Run(t.Context(), os.Args[0], []string{"-test.run=^TestStderrProgressResetsIdleTimeout$"}, opts, nil)
	if err != nil {
		t.Fatal(err)
	}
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
	if err != nil {
		t.Fatal(err)
	}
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
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 1 || lines[0] != lineCapBytes-1 {
		t.Fatalf("lines = %v, want one line of %d bytes without an early flush", lines, lineCapBytes-1)
	}
}
