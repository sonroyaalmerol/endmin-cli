package worker_test

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
)

func TestExecRunnerKillsAfterStdioClosed(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not found")
	}
	started := time.Now()
	res, err := worker.ExecRunner{}.Run(context.Background(), "sh", []string{"-c", "exec >&- 2>&-; sleep 5"}, worker.RunOpts{Timeout: 200 * time.Millisecond}, nil)
	must(t, err)
	if !res.Killed || res.Code == 0 {
		t.Fatalf("result = %+v, want killed with nonzero code", res)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("kill took %s", elapsed)
	}
}

func TestExecRunnerStdin(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not found")
	}
	res, err := worker.ExecRunner{}.Run(context.Background(), "sh", []string{"-c", "cat"}, worker.RunOpts{Stdin: strings.NewReader("hello\n"), Timeout: 5 * time.Second}, nil)
	must(t, err)
	if res.Code != 0 || res.Stdout != "hello\n" {
		t.Fatalf("result = %+v", res)
	}
}
