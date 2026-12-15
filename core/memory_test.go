package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

// memoryFixture is a host whose agent directory already holds curated memory,
// so the injection and policy paths run against a non-empty store.
func memoryFixture(t *testing.T) *hostFixture {
	t.Helper()
	agentDir := t.TempDir()
	repo := testkit.GitRepo(t)
	store, err := memory.Open(agentDir, memory.RepoIdentity{ID: "memtestrepo0001", CanonicalRoot: repo})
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
	if _, err := f.host.NewSession(t.Context(), coding.NewSessionSpec{Entries: stageEntries(coding.StageExecute)}); err != nil {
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
	if !strings.HasPrefix(prompt, strings.TrimSpace(f.host.driver.systemPrompt())) {
		t.Fatal("the memory block must follow the base prompt, not precede it")
	}
}

// TestMemoryToolsRespectTheStageMatrix pins the policy gate: reading memory is
// allowed everywhere, writing it only in Execute.
func TestMemoryToolsRespectTheStageMatrix(t *testing.T) {
	f := memoryFixture(t)
	cases := []struct {
		stage  int
		write  agent.Verdict
		reason string
	}{
		{stage: coding.StageResearch, write: agent.VerdictReject},
		{stage: coding.StageDesign, write: agent.VerdictReject},
		{stage: coding.StagePlan, write: agent.VerdictReject},
		{stage: coding.StageExecute, write: agent.VerdictAllow},
	}
	for _, tc := range cases {
		f.host.setEntries(stageEntries(tc.stage))
		f.host.SetActive([]string{coding.ToolMemoryRead, coding.ToolMemoryWrite})
		decide := func(name string) agent.Decision {
			t.Helper()
			decision, err := f.host.policy().Decide(context.Background(), agent.PermissionRequest{
				SessionID: f.host.SessionID(),
				Request: acp.PermissionRequest{SessionID: f.host.SessionID(), ToolCall: acp.ToolCallUpdate{
					ToolCallID: "mem-" + name,
					Name:       name,
					Kind:       acp.ToolKindRead,
					RawInput:   []byte(`{"target":"index"}`),
				}},
			})
			if err != nil {
				t.Fatal(err)
			}
			return decision
		}
		if decision := decide(coding.ToolMemoryRead); decision.Verdict != agent.VerdictAllow {
			t.Fatalf("stage %d memory_read = %d (%s), want allow", tc.stage, decision.Verdict, decision.Reason)
		}
		decision := decide(coding.ToolMemoryWrite)
		if decision.Verdict == agent.VerdictReject && !strings.Contains(decision.Reason, ErrPolicyReject.Error()) {
			t.Fatalf("stage %d memory_write reason = %q, want the policy rejection", tc.stage, decision.Reason)
		}
		switch tc.stage {
		case coding.StageExecute:
			if decision.Verdict == agent.VerdictReject {
				t.Fatalf("execute memory_write = %d (%s), want it permitted", decision.Verdict, decision.Reason)
			}
		default:
			if decision.Verdict != agent.VerdictReject {
				t.Fatalf("stage %d memory_write = %d, want a rejection", tc.stage, decision.Verdict)
			}
		}
	}
}

// TestBridgeMemoryReminderFiresOnce proves the compaction fallback: a tool call
// touching a path an unseen rule covers appends one <memory-reminder>, and the
// following call does not repeat it.
func TestBridgeMemoryReminderFiresOnce(t *testing.T) {
	f := memoryFixture(t)
	f.host.setEntries(stageEntries(coding.StageExecute))
	f.host.SetActive([]string{"read_file", coding.ToolMemoryRead})
	// A session must exist and have been given the block for a reminder to be
	// meaningful, so prime the tracking through the injection path.
	if _, err := f.host.NewSession(t.Context(), coding.NewSessionSpec{Entries: stageEntries(coding.StageExecute)}); err != nil {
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
	if !strings.Contains(first, memoryReminderOpen) || !strings.Contains(first, "tests") {
		t.Fatalf("first read = %q, want the rule reminder", first)
	}
	if second := call(); strings.Contains(second, memoryReminderOpen) {
		t.Fatalf("second read repeated the reminder: %q", second)
	}
}

// TestSwitchPromptReinjectsMemory covers the model/driver switch path: a new
// session gets a fresh block instead of the old one it may have lost.
func TestSwitchPromptReinjectsMemory(t *testing.T) {
	f := memoryFixture(t)
	if _, err := f.host.NewSession(t.Context(), coding.NewSessionSpec{Entries: stageEntries(coding.StageExecute)}); err != nil {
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

// TestMemoryKickoffLinePointsAtTheIndex keeps the kickoff concise: a stage
// kickoff names the rules but never re-injects the whole block.
func TestMemoryKickoffLinePointsAtTheIndex(t *testing.T) {
	f := memoryFixture(t)
	line := f.host.memoryKickoffLine()
	if line == "" || !strings.Contains(line, "memory_read") {
		t.Fatalf("kickoff line = %q, want a memory_read pointer", line)
	}
	if strings.Contains(line, memoryReminderOpen) || memory.HasBlock(line) {
		t.Fatalf("kickoff line must stay a pointer, got %q", line)
	}
}
