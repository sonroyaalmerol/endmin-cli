package coding_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/guidance"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/worker"
)

const skillBodySentinel = "ENDMIN-SKILL-BODY-SENTINEL-4f19"

// guided gives every worker of the env the user's guidance: a skill, and
// instructions for everyone, for scouts and for reviewers.
func (e *workerEnv) guided(t *testing.T) {
	t.Helper()
	write(t, filepath.Join(e.agentDir, "skills", "golang", "SKILL.md"), "---\nname: golang\ndescription: Go style, modules and tests\n---\n"+skillBodySentinel+"\n")
	store, err := memory.Open(t.Context(), t.TempDir(), memory.RepoIdentity{ID: "guidedrepo000001"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	for audience, text := range map[string]string{"": "Keep answers short.", "role:scout": "Scouts cite files.", "role:reviewer": "Reviewers are strict."} {
		if err := store.SetInstructionsFor(memory.ScopeUser, audience, text); err != nil {
			t.Fatal(err)
		}
	}
	e.monitor = worker.NewMonitor(e.fake, e.agentDir).Guided(guidance.New(guidance.Config{Store: store, AgentDir: e.agentDir}), coding.Name)
	cfg := testkit.TestPrefs()
	cfg.Roles[spec.Implementer] = []string{"zai/glm-5.4"}
	e.discover = coding.NewDiscoverWorker(e.deps(cfg))
	e.impl = coding.NewImplementWorker(e.deps(cfg))
}

// lastRequest is the system prompt and tool names of the last model request.
func (e *workerEnv) lastRequest(t *testing.T) (string, []string) {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.llmRequests) == 0 {
		t.Fatal("no model request was made")
	}
	raw, err := json.Marshal(e.llmRequests[len(e.llmRequests)-1])
	if err != nil {
		t.Fatal(err)
	}
	var request struct {
		Messages []struct{ Role, Content string }
		Tools    []struct {
			Function struct{ Name string }
		}
	}
	if err := json.Unmarshal(raw, &request); err != nil {
		t.Fatal(err)
	}
	system := ""
	for _, m := range request.Messages {
		if m.Role == "system" {
			system += m.Content
		}
	}
	var tools []string
	for _, tool := range request.Tools {
		tools = append(tools, tool.Function.Name)
	}
	return system, tools
}

func TestEveryWorkerGetsTheGuidanceForItsRole(t *testing.T) {
	e := workerNewEnv(t)
	e.guided(t)
	if _, err := e.discover.Execute(context.Background(), coding.DiscoverParams{Prompt: "Map the golang retry code"}, nil); err != nil {
		t.Fatal(err)
	}
	system, tools := e.lastRequest(t)
	for _, want := range []string{"Keep answers short.", "Scouts cite files.", "Potential matches for this task: golang", "- golang: Go style, modules and tests"} {
		if !strings.Contains(system, want) {
			t.Fatalf("the scout was not told %q:\n%s", want, system)
		}
	}
	if strings.Contains(system, "Reviewers are strict.") || strings.Contains(system, skillBodySentinel) {
		t.Fatalf("the scout got another role's instructions or a skill's body:\n%s", system)
	}
	if !strings.Contains(strings.Join(tools, " "), guidance.ReadSkillName) {
		t.Fatalf("the scout cannot read skills: %v", tools)
	}

	store := workflow.New(e.agentDir, coding.Contracts())
	run := store.RunDir("run-guide1")
	writeRun(t, store, filepath.Join(run, "cwd.txt"), e.repo+"\n")
	writeRun(t, store, filepath.Join(run, "task.md"), "Fix the retry\n")
	e.runner.Handler = func(call Call) (adapter.Result, error) {
		if len(call.Args) > 0 && call.Args[0] == "status" {
			return OK(""), nil
		}
		return e.exec(call)
	}
	if _, err := e.impl.Execute(context.Background(), coding.ImplementParams{Prompt: "Fix the retry", RunID: "run-guide1"}, nil); err != nil {
		t.Fatal(err)
	}
	system, tools = e.lastRequest(t)
	if !strings.Contains(system, "Keep answers short.") || strings.Contains(system, "Scouts cite files.") || !strings.Contains(strings.Join(tools, " "), guidance.ReadSkillName) {
		t.Fatalf("the implementer's guidance:\n%s\ntools %v", system, tools)
	}
}
