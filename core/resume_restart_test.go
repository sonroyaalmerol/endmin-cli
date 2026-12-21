package core

import (
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

func TestAResumedRunThatRestartsItsStageOpensOneSession(t *testing.T) {
	agentDir := t.TempDir()
	store, err := workflow.Open(agentDir, coding.Contracts())
	if err != nil {
		t.Fatal(err)
	}
	seedResumeRun(t, store, workflow.State{SessionID: resumeSession, Stage: workflow.StageResearch})
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	log := &eventLog{}
	f := resumeFixture(t, log, func(fakeHost *testkit.ACPHost) {
		fakeHost.SetScript(testkit.Script{Delay: 5 * time.Millisecond})
		fakeHost.DisableResume()
	}, func(opts *Options) {
		opts.AgentDir = agentDir
		opts.Resume = &HostResume{SessionID: resumeSession, Entries: stageEntries(workflow.StageResearch), Interrupted: true}
	})
	if err := f.host.Resume(); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.Prompts()) > 0 }, "the kickoff prompt")
	if prompts := testkit.PromptTexts(f.fake.Prompts()); !strings.Contains(prompts[0], "Endmin Research (") {
		t.Fatalf("prompts = %q, want the research kickoff", prompts)
	}
	if got := log.count(EventSessionStart); got != 1 {
		t.Fatalf("session starts = %d, want 1", got)
	}
	log.mu.Lock()
	defer log.mu.Unlock()
	for _, event := range log.events {
		if notice, ok := event.Data.(uiNotify); ok && strings.Contains(notice.Message, "could not reattach") {
			t.Fatalf("notice %q repeats the restart notice", notice.Message)
		}
	}
}

func TestRestartedStageUsesTheCurrentPoolAndExplicitPin(t *testing.T) {
	for _, tc := range []struct{ name, pin, want string }{
		{"previous fallback", "", "gemini-primary"},
		{"explicit pin", "manual", "manual"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			store, err := workflow.Open(dir, coding.Contracts())
			if err != nil {
				t.Fatal(err)
			}
			seedResumeRun(t, store, workflow.State{SessionID: resumeSession, Stage: workflow.StageResearch})
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			f := resumeFixture(t, nil, func(fake *testkit.ACPHost) { fake.DisableResume() }, func(opts *Options) {
				opts.AgentDir = dir
				opts.Model = "old-fallback"
				opts.Pin = tc.pin
				opts.Models.Roles = map[spec.Role][]string{spec.CodingOrchestrator: {"gemini-primary", "old-fallback"}}
				opts.Resume = &HostResume{SessionID: resumeSession, Entries: stageEntries(workflow.StageResearch)}
			})
			if err := f.host.Resume(); err != nil {
				t.Fatal(err)
			}
			testkit.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.Prompts()) > 0 }, "stage kickoff")
			if got := f.host.modelStatus(); got.Current != tc.want || got.Pinned != tc.pin {
				t.Fatalf("after restart: %+v, want %s", got, tc.want)
			}
		})
	}
}
