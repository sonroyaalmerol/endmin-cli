package execrun_test

import (
	"context"
	"fmt"
	"os"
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
