package coding

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

func TestLargeLentTasksAreFoundForTheCodingWorkflow(t *testing.T) {
	for task, want := range map[string]bool{
		"Fix the typo in the Dockerfile's EXPOSE line and run docker build.":                                       false,
		"Bump the image tag in deploy/api.yaml to 1.4.2.":                                                          false,
		"Turn this library into a service.\n\n1. Library: add DoWithWait.\n2. New CLI in cmd/retryctl.\n3. Tests.": true,
		"Add a new CLI command that prints the config.":                                                            true,
		"Change retry.go, main.go, retry_test.go and README.md to read the wait from a flag.":                      true,
	} {
		if got := wholeCoding(task); got != want {
			t.Errorf("%q: %v, want %v", task, got, want)
		}
	}
}

func noModels() spec.ModelConfig { return spec.ModelConfig{} }

func runLent(t *testing.T, agentDir, task string, models func() spec.ModelConfig) (adapter.ToolResult, error) {
	t.Helper()
	params, err := json.Marshal(map[string]string{"task": task})
	must.OK(t, err)
	tool := lent(adapter.Deps{
		AgentDir: agentDir,
		Host:     testkit.NewFakePorts(agentDir, t.TempDir()),
		Models:   models,
	})
	return tool.Run(context.Background(), params, nil)
}

func TestLentCallReleasesItsWorkflowStore(t *testing.T) {
	agentDir := t.TempDir()
	if _, err := runLent(t, agentDir, "Fix the typo.", noModels); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(storage.StatePath(agentDir)); err != nil {
		t.Fatalf("the call should have opened a store under the agent directory: %v", err)
	}
	if err := os.RemoveAll(agentDir); err != nil {
		t.Fatalf("the agent directory should be removable once the call returned: %v", err)
	}
	store := workflow.New(agentDir, Contracts())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := os.Stat(storage.StatePath(agentDir)); err != nil {
		t.Errorf("a later open should create the database again, as the call's store handle should not stay cached: %v", err)
	}
}

func TestLentCallReportsAStoreThatCannotBeOpened(t *testing.T) {
	agentDir := filepath.Join(t.TempDir(), "file")
	must.OK(t, os.WriteFile(agentDir, nil, 0o600))
	modelReads := 0
	result, err := runLent(t, agentDir, "Fix the typo.", func() spec.ModelConfig {
		modelReads++
		return spec.ModelConfig{}
	})
	var pathErr *fs.PathError
	if !errors.As(err, &pathErr) {
		t.Errorf("error = %v, want the store's open failure so the caller learns the agent directory is unusable", err)
	}
	if modelReads != 0 {
		t.Errorf("model config reads = %d, want 0 because no worker should run without a store", modelReads)
	}
	if !reflect.DeepEqual(result, adapter.ToolResult{}) {
		t.Errorf("result = %+v, want it empty because the worker produced nothing", result)
	}
}

func TestLentCallWithoutATaskOpensNoStore(t *testing.T) {
	agentDir := t.TempDir()
	result, err := runLent(t, agentDir, " ", noModels)
	if err != nil || !result.IsError {
		t.Fatalf("result = %+v, error = %v, want a tool error asking for the task", result, err)
	}
	if _, err := os.Stat(storage.StatePath(agentDir)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stat of the store database = %v, want it absent because a rejected call should open no store", err)
	}
}
