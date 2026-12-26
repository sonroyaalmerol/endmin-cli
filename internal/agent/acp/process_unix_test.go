//go:build unix

package acp_test

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
)

const (
	helperEnv     = "__ENDMIN_ACP_HELPER"
	spawnSleepCat = "spawn-sleep-cat"
	sleepOnly     = "sleep"
)

func TestMain(m *testing.M) {
	switch os.Getenv(helperEnv) {
	case spawnSleepCat:
		if err := spawnSleeperThenCat(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	case sleepOnly:
		time.Sleep(60 * time.Second)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func spawnSleeperThenCat() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	sleeper := exec.Command(exe)
	sleeper.Env = append(os.Environ(), helperEnv+"="+sleepOnly)
	sleeper.Stdout = os.Stdout
	sleeper.Stderr = os.Stderr
	if err := sleeper.Start(); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(os.Stderr, "sleeper started"); err != nil {
		return err
	}
	_, err = io.Copy(io.Discard, os.Stdin)
	return err
}

type firstWrite chan struct{}

func (w firstWrite) Write(p []byte) (int, error) {
	select {
	case w <- struct{}{}:
	default:
	}
	return len(p), nil
}

func TestKillEndsTheWholeProcessGroup(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("executable: %v", err)
	}
	t.Setenv(helperEnv, spawnSleepCat)
	sleeperStarted := make(firstWrite, 1)
	process, err := acp.Spawn(t.Context(), acp.Config{
		Path:    exe,
		RawArgs: true,
		Stderr:  sleeperStarted,
	})
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	select {
	case <-sleeperStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("the helper did not report a started grandchild, so the group kill would prove nothing")
	}
	timer := time.NewTimer(200 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-process.Conn.Done():
		t.Fatalf("connection closed before the kill: %s", process.Stderr)
	case <-timer.C:
	}
	if err := process.Kill(); err != nil {
		t.Fatalf("kill: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := process.Conn.Wait(ctx); err != nil {
		t.Fatalf("read loop did not finish after the group kill: %v", err)
	}
}
