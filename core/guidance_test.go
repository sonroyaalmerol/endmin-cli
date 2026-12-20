package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/guide"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

// A repository's own AGENTS.md reaches the model only after the user said
// yes, and the session starts again to follow it; a skill the user runs is
// sent with its instructions but shown as typed.
func TestTheUsersGuidanceReachesThePrimaryModel(t *testing.T) {
	withOpsType(t)
	answers := &selectAnswerer{prefix: guide.TrustYes}
	var log eventLog
	f := newFixture(t, func(opts *Options) {
		opts.HasUI, opts.WorkflowType, opts.TypeChosen = true, "ops", true
		opts.Events = func(event HostEvent) { answers.sink(event); log.sink(event) }
		if err := os.WriteFile(filepath.Join(opts.Cwd, "AGENTS.md"), []byte("Indent with tabs."), 0o600); err != nil {
			t.Fatal(err)
		}
		skill := filepath.Join(opts.AgentDir, "skills", "greet", "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(skill), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(skill, []byte("---\nname: greet\ndescription: Greets people\n---\nSay hello warmly.\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	answers.mu.Lock()
	answers.host = f.host
	answers.mu.Unlock()
	prompt := func(i int) string {
		meta := f.fake.NewSessions()[i].Meta
		if meta == nil || meta.Antigravity == nil || meta.Antigravity.SystemPrompt == nil {
			t.Fatalf("session %d has no system prompt", i)
		}
		return meta.Antigravity.SystemPrompt.Append
	}
	first := prompt(0)
	if strings.Contains(first, "Indent with tabs.") || !strings.Contains(first, "- greet: Greets people") {
		t.Fatalf("before the user answered, the session prompt was:\n%s", first)
	}

	if err := f.host.Start("greet the team"); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool { return len(f.fake.Prompts()) == 1 }, "the first turn")
	if sent := f.fake.Prompts()[0].Prompt[0].Text; !strings.Contains(sent, "Potential matches for this task: greet") || strings.Contains(sent, "Say hello warmly.") {
		t.Fatalf("expected a suggestion without the body, got %q", sent)
	}
	if shown := answers.shown(); len(shown) != 1 || !strings.Contains(shown[0], "- AGENTS.md") {
		t.Fatalf("questions = %q", shown)
	}
	last := prompt(len(f.fake.NewSessions()) - 1)
	if !strings.Contains(last, "Indent with tabs.") {
		t.Fatalf("after yes, the session prompt was:\n%s", last)
	}

	if err := f.host.Input(t.Context(), "/greet Ana", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool { return len(f.fake.Prompts()) == 2 }, "the skill's turn")
	sent := f.fake.Prompts()[1].Prompt[0].Text
	if !strings.Contains(sent, "Say hello warmly.") || !strings.HasSuffix(sent, "Ana") {
		t.Fatalf("the skill was sent as %q", sent)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool {
		for _, event := range log.all() {
			if data, ok := event.Data.(UserMessageData); ok && data.Text == "/greet Ana" {
				return true
			}
		}
		return false
	}, "the skill to be shown as typed")

	// The answer is kept: a later session does not ask again.
	if _, decided := f.host.guide.Trust(); !decided {
		t.Fatal("the answer was not kept")
	}
}
