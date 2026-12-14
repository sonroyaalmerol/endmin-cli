package core_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/acptest"
	"github.com/sonroyaalmerol/endmin-cli/workflow"
)

func TestCheckpointWorkflowTypeJSON(t *testing.T) {
	var legacy core.Checkpoint
	if err := json.Unmarshal([]byte(`{"sessionId":"sess","stage":0,"live":false}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.WorkflowType != "" {
		t.Fatalf("legacy workflowType = %q, want empty", legacy.WorkflowType)
	}
	raw, err := json.Marshal(core.Checkpoint{SessionID: "sess", WorkflowType: "coding"})
	if err != nil {
		t.Fatal(err)
	}
	var decoded core.Checkpoint
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.WorkflowType != "coding" {
		t.Fatalf("decoded workflowType = %q, want coding", decoded.WorkflowType)
	}
	task, err := json.Marshal(core.Task{})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(task, []byte("workflowType")) {
		t.Fatalf("empty task = %s, want no workflowType", task)
	}
}

func TestWorkflowTypesListsCoding(t *testing.T) {
	types := core.WorkflowTypes()
	if len(types) != 1 || types[0].Name != workflow.TypeCoding || types[0].Title != "Coding" {
		t.Fatalf("WorkflowTypes = %+v, want coding", types)
	}
}

func TestStartRunRejectsUnknownWorkflowType(t *testing.T) {
	starter := acptest.NewHost()
	c := resumeCore(t, starter, t.TempDir())
	_, err := c.StartRun(context.Background(), core.Task{
		Text:         "Ship the parser rewrite",
		Cwd:          acptest.GitRepo(t),
		WorkflowType: "nope",
	})
	if !errors.Is(err, workflow.ErrUnknownType) {
		t.Fatalf("error = %v, want ErrUnknownType", err)
	}
	if runs := c.Runs(); len(runs) != 0 {
		t.Fatalf("runs = %d, want none", len(runs))
	}
}

func TestStartRunDefaultsWorkflowTypeToCoding(t *testing.T) {
	starter := acptest.NewHost()
	starter.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	c := resumeCore(t, starter, t.TempDir())
	run, err := c.StartRun(context.Background(), core.Task{
		Text: "Ship the parser rewrite",
		Cwd:  acptest.GitRepo(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := run.State().Workflow.WorkflowType; got != workflow.TypeCoding {
		t.Fatalf("state workflowType = %q, want %q", got, workflow.TypeCoding)
	}
	if got := run.Checkpoint().WorkflowType; got != workflow.TypeCoding {
		t.Fatalf("checkpoint workflowType = %q, want %q", got, workflow.TypeCoding)
	}
}

func TestStartRunUnknownWorkflowTypeCreatesNothing(t *testing.T) {
	starter := acptest.NewHost()
	agentDir := t.TempDir()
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
	_, err = c.StartRun(context.Background(), core.Task{
		Text:         "Ship the parser rewrite",
		Cwd:          acptest.GitRepo(t),
		WorkflowType: "nope",
	})
	if !errors.Is(err, workflow.ErrUnknownType) {
		t.Fatalf("error = %v, want ErrUnknownType", err)
	}
	if starter.Fake() != nil {
		t.Fatal("a runtime was started for an unknown workflow type")
	}
}
