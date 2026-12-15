package core_test

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/workflow"
)

func resumeCore(t *testing.T, starter *testkit.ACPHost, agentDir string) *core.Core {
	t.Helper()
	c, err := core.New(
		core.WithAgentDir(agentDir),
		core.WithStarter(starter.Starter()),
		core.WithLogger(slog.New(slog.DiscardHandler)),
		core.WithCancelGrace(500*time.Millisecond),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

func countDirs(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatal(err)
	}
	count := 0
	for _, entry := range entries {
		if entry.IsDir() {
			count++
		}
	}
	return count
}

func TestResumeRunReattachesTheSession(t *testing.T) {
	starter := testkit.NewACPHost()
	starter.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	agentDir := t.TempDir()
	cwd := testkit.GitRepo(t)
	first := resumeCore(t, starter, agentDir)
	run, err := first.StartRun(context.Background(), core.Task{Text: "Ship the parser rewrite", Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	var checkpoint core.Checkpoint
	testkit.WaitFor(t, 20*time.Second, func() bool {
		checkpoint = run.Checkpoint()
		return checkpoint.WorkflowRunID != "" && checkpoint.SessionID != ""
	}, "the workflow checkpoint")
	if !strings.HasPrefix(checkpoint.WorkflowRunID, "run-") {
		t.Fatalf("workflow run id = %q", checkpoint.WorkflowRunID)
	}
	if len(checkpoint.Entries) == 0 {
		t.Fatal("checkpoint has no entries")
	}
	if err := run.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	runsDir := filepath.Join(agentDir, "workflows", "workflow", "runs")
	before := countDirs(t, runsDir)
	starter.SetScript(testkit.Script{Delay: 5 * time.Millisecond, KnownSessions: []string{checkpoint.SessionID}})
	second := resumeCore(t, starter, agentDir)
	resumed, err := second.StartRun(context.Background(), core.Task{
		Cwd:    cwd,
		Resume: &core.Resume{SessionID: checkpoint.SessionID, Entries: checkpoint.Entries},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := resumed.Checkpoint().SessionID; got != checkpoint.SessionID {
		t.Fatalf("resumed session = %q, want %q", got, checkpoint.SessionID)
	}
	if after := countDirs(t, runsDir); after != before {
		t.Fatalf("workflow runs = %d, want %d", after, before)
	}
	fake := starter.Fake()
	if fake == nil {
		t.Fatal("fake agent was not started")
	}
	resumes := fake.Resumes()
	if len(resumes) != 1 || resumes[0].SessionID != checkpoint.SessionID {
		t.Fatalf("resume calls = %+v, want %q", resumes, checkpoint.SessionID)
	}
}

func TestResumeRunFallsBackToANewSession(t *testing.T) {
	starter := testkit.NewACPHost()
	starter.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
	agentDir := t.TempDir()
	cwd := testkit.GitRepo(t)
	c := resumeCore(t, starter, agentDir)
	run, err := c.StartRun(context.Background(), core.Task{
		Cwd:    cwd,
		Resume: &core.Resume{SessionID: "session-unknown"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := run.Checkpoint().SessionID; got == "" || got == "session-unknown" {
		t.Fatalf("session = %q, want a fresh session", got)
	}
}

func TestStartRunRejectsEmptyTaskWithoutResume(t *testing.T) {
	starter := testkit.NewACPHost()
	c := resumeCore(t, starter, t.TempDir())
	_, err := c.StartRun(context.Background(), core.Task{Text: "   "})
	if err == nil {
		t.Fatal("empty task was accepted")
	}
	if !errors.Is(err, workflow.ErrEmptyTask) {
		t.Fatalf("error = %v, want ErrEmptyTask", err)
	}
}
