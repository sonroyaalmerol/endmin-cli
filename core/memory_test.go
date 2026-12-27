package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/guidance"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/history"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/learning"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	memorytool "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/rfc"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/ops"
)

// memoryFixture is a host whose agent directory already holds curated memory,
// so the injection and policy paths run against a non-empty store.
func memoryFixture(t testing.TB) *hostFixture {
	t.Helper()
	agentDir := t.TempDir()
	repo := testkit.GitRepo(t)
	store, err := memory.Open(t.Context(), agentDir, memory.RepoIdentity{ID: "memtestrepo0001", CanonicalRoot: repo})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := store.SetInstructions(memory.ScopeRepo, "Run gofmt before handing off."); err != nil {
		t.Fatal(err)
	}
	if err := store.SetRule(memory.ScopeUser, memory.Rule{Name: "tests", Globs: []string{"**/*_test.go"}, Content: "table tests only"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetTopic(memory.ScopeRepo, memory.Topic{Slug: "retries", Title: "Retries", Content: "Back off exponentially."}); err != nil {
		t.Fatal(err)
	}
	return newFixture(t, func(opts *Options) {
		opts.AgentDir = agentDir
		opts.Cwd = repo
		opts.Memory = store
	})
}

// TestMemoryInjectionLandsInTheSystemPrompt guards the compaction-surviving
// pinning point: the rendered block is part of the session options, which the
// API backend pins at history[0].
func TestMemoryInjectionLandsInTheSystemPrompt(t *testing.T) {
	f := memoryFixture(t)
	if _, err := f.host.NewSession(t.Context(), spec.NewSessionSpec{Entries: stageEntries(workflow.StageExecute)}); err != nil {
		t.Fatal(err)
	}
	sessions := f.fake.NewSessions()
	if len(sessions) == 0 {
		t.Fatal("no session was created")
	}
	// The session creation path may retry, so the newest session carries the
	// options that were actually applied.
	meta := sessions[len(sessions)-1].Meta
	if meta == nil || meta.Antigravity == nil || meta.Antigravity.SystemPrompt == nil {
		t.Fatalf("new session has no system prompt meta: %+v", sessions[0])
	}
	prompt := meta.Antigravity.SystemPrompt.Append
	if !memory.HasBlock(prompt) {
		t.Fatalf("system prompt holds no memory block:\n%s", prompt)
	}
	if !strings.Contains(prompt, "Run gofmt before handing off.") {
		t.Fatalf("system prompt lost the curated repo instructions:\n%s", prompt)
	}
	// The operator prompt stays first so its prefix does not move.
	if !strings.HasPrefix(prompt, strings.TrimSpace(f.host.driver.SystemPrompt().String())) {
		t.Fatal("the memory block must follow the base prompt, not precede it")
	}
}

// TestNoStageTurnsMemoryOrBorrowedToolsOff: what is worth keeping, an RFC or a
// small ops task come up in any stage.
func TestNoStageTurnsMemoryOrBorrowedToolsOff(t *testing.T) {
	f := memoryFixture(t)
	for _, stage := range []int{workflow.StageResearch, workflow.StageDesign, workflow.StagePlan, workflow.StageExecute} {
		f.host.setEntries(stageEntries(stage))
		f.host.SetActive(coding.StageTools(stage))
		for _, tool := range []string{memorytool.StateName, memorytool.RecallName, rfc.Name, history.Name, ops.TaskName} {
			if !f.host.toolActive(tool) {
				t.Errorf("stage %d refuses %s", stage, tool)
			}
		}
		for _, tool := range []string{guidance.ReadSkillName, AskUserToolName} {
			if !slices.Contains(f.host.ActiveTools(), tool) {
				t.Errorf("stage %d does not list %s", stage, tool)
			}
			result, err := newBridgeHandler(f.host).Call(t.Context(), tool, []byte(`{"name":"nothing-here","question":"q"}`), nil)
			if err != nil || strings.Contains(result.Text, "not active") || strings.Contains(result.Text, ErrPolicyReject.Error()) {
				t.Errorf("stage %d refuses %s: %v %s", stage, tool, err, result.Text)
			}
		}
		if stage == workflow.StageResearch && f.host.toolActive(coding.ToolImplementWorkerName) {
			t.Error("research may implement")
		}
	}
}

// TestBridgeMemoryReminderFiresOnce proves the compaction fallback: a tool call
// touching a path an unseen rule covers appends one <memory-reminder>, and the
// following call does not repeat it.
func TestBridgeMemoryReminderFiresOnce(t *testing.T) {
	f := memoryFixture(t)
	f.host.setEntries(stageEntries(workflow.StageExecute))
	f.host.SetActive([]string{"read_file", memorytool.StateName})
	// A session must exist and have been given the block for a reminder to be
	// meaningful, so prime the tracking through the injection path.
	if _, err := f.host.NewSession(t.Context(), spec.NewSessionSpec{Entries: stageEntries(workflow.StageExecute)}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.host.Cwd(), "main_test.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	call := func() string {
		t.Helper()
		result, err := callBridgeTool(t, f.host, "read_file", map[string]any{"path": "main_test.go"})
		if err != nil {
			t.Fatal(err)
		}
		return result.Text
	}
	first := call()
	if !strings.Contains(first, learning.ReminderOpen) || !strings.Contains(first, "tests") {
		t.Fatalf("first read = %q, want the rule reminder", first)
	}
	if second := call(); strings.Contains(second, learning.ReminderOpen) {
		t.Fatalf("second read repeated the reminder: %q", second)
	}
}

func concurrentReminders(f *hostFixture, args json.RawMessage, callers int) int {
	start := make(chan struct{})
	results := make(chan string, callers)
	for range callers {
		go func() {
			<-start
			results <- f.host.memoryReminder(nil, "read_file", args)
		}()
	}
	close(start)
	reminders := 0
	for range callers {
		if strings.Contains(<-results, learning.ReminderOpen) {
			reminders++
		}
	}
	return reminders
}

func TestConcurrentMemoryRefreshReminderFiresOnce(t *testing.T) {
	f := memoryFixture(t)
	if _, err := f.host.NewSession(t.Context(), spec.NewSessionSpec{Entries: stageEntries(workflow.StageExecute)}); err != nil {
		t.Fatal(err)
	}
	if err := f.host.memoryStore().SetInstructions(memory.ScopeRepo, "Run gofmt and go vet before handing off."); err != nil {
		t.Fatal(err)
	}
	if got := concurrentReminders(f, json.RawMessage(`{"path":"main_test.go"}`), 16); got != 1 {
		t.Fatalf("concurrent reminders after a store change = %d, want exactly 1", got)
	}
}

func TestConcurrentMemoryRuleReminderFiresOnce(t *testing.T) {
	f := memoryFixture(t)
	if _, err := f.host.NewSession(t.Context(), spec.NewSessionSpec{Entries: stageEntries(workflow.StageExecute)}); err != nil {
		t.Fatal(err)
	}
	if got := concurrentReminders(f, json.RawMessage(`{"path":"main_test.go"}`), 16); got != 1 {
		t.Fatalf("concurrent rule reminders = %d, want exactly 1", got)
	}
}

func TestMemoryReminderAfterRefreshSkipsCoveredRule(t *testing.T) {
	f := memoryFixture(t)
	if _, err := f.host.NewSession(t.Context(), spec.NewSessionSpec{Entries: stageEntries(workflow.StageExecute)}); err != nil {
		t.Fatal(err)
	}
	if err := f.host.memoryStore().SetInstructions(memory.ScopeRepo, "Run gofmt and go vet before handing off."); err != nil {
		t.Fatal(err)
	}
	args := json.RawMessage(`{"path":"main_test.go"}`)
	first := f.host.memoryReminder(nil, "read_file", args)
	if !strings.Contains(first, learning.ReminderOpen) || !strings.Contains(first, "tests") {
		t.Fatalf("first reminder = %q, want the refreshed block with the matched rule", first)
	}
	if second := f.host.memoryReminder(nil, "read_file", args); strings.Contains(second, learning.ReminderOpen) {
		t.Fatalf("follow-up reminder = %q, want none after the refresh covered the rule", second)
	}
}

// TestSwitchPromptReinjectsMemory covers the model/driver switch path: a new
// session gets a fresh block instead of the old one it may have lost.
func TestSwitchPromptReinjectsMemory(t *testing.T) {
	f := memoryFixture(t)
	if _, err := f.host.NewSession(t.Context(), spec.NewSessionSpec{Entries: stageEntries(workflow.StageExecute)}); err != nil {
		t.Fatal(err)
	}
	prompt := f.host.switchPrompt("original operator prompt")
	if !memory.HasBlock(prompt) {
		t.Fatalf("switch prompt holds no memory block:\n%s", prompt)
	}
	if strings.Count(prompt, "<persistent-memory>") != 1 {
		t.Fatalf("switch prompt duplicated the memory block:\n%s", prompt)
	}
	if !strings.Contains(prompt, "original operator prompt") {
		t.Fatalf("switch prompt dropped the original prompt:\n%s", prompt)
	}
}
