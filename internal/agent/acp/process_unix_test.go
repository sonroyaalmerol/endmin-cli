//go:build unix

package acp_test

import (
	"context"
	"os/exec"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
)

func TestKillEndsTheWholeProcessGroup(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh is not available")
	}
	process, err := acp.Spawn(t.Context(), acp.Config{
		Path:    "sh",
		Args:    []string{"-c", "sleep 60 & cat"},
		RawArgs: true,
	})
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	timer := time.NewTimer(200 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-process.Conn.Done():
		t.Fatal("connection closed before the kill")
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
