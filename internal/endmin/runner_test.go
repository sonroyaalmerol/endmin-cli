package endmin_test

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
)

func TestExecRunnerKillsAfterStdioClosed(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not found")
	}
	started := time.Now()
	res, err := endmin.ExecRunner{}.Run(context.Background(), "sh", []string{"-c", "exec >&- 2>&-; sleep 5"}, endmin.RunOpts{Timeout: 200 * time.Millisecond}, nil)
	workerMust(t, err)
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
	res, err := endmin.ExecRunner{}.Run(context.Background(), "sh", []string{"-c", "cat"}, endmin.RunOpts{Stdin: strings.NewReader("hello\n"), Timeout: 5 * time.Second}, nil)
	workerMust(t, err)
	if res.Code != 0 || res.Stdout != "hello\n" {
		t.Fatalf("result = %+v", res)
	}
}
