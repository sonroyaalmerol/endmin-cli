//go:build linux

package worker

import (
	"errors"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestWaitExitedLeavesChildUnreaped(t *testing.T) {
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("sleep not found")
	}
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signal: %v", err)
	}
	returned := make(chan struct{})
	go func() {
		waitExited(cmd.Process.Pid)
		close(returned)
	}()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-returned:
	case <-timer.C:
		t.Fatal("waitExited did not return after the child exited")
	}
	waitErr := cmd.Wait()
	if _, ok := errors.AsType[*exec.ExitError](waitErr); !ok {
		t.Fatalf("Wait() = %v, want ExitError because the child must stay unreaped", waitErr)
	}
}

func TestWaitExitedIgnoresForeignPid(t *testing.T) {
	returned := make(chan struct{})
	go func() {
		waitExited(2147483647)
		close(returned)
	}()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-returned:
	case <-timer.C:
		t.Fatal("waitExited blocked on a pid that is not a child")
	}
}
