package core

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/runs"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

func lostSessionEvents(result string) []runs.Event {
	return []runs.Event{
		{Type: string(agent.EventPromptSent), SessionID: "lost", Data: agent.PromptSent{Text: "Carry out step fourteen"}},
		{Type: string(agent.EventMessageChunk), SessionID: "lost", Data: agent.TextChunk{Content: acp.TextBlock("Half of step fourteen is in.")}},
		{Type: string(agent.EventToolCallUpdate), SessionID: "lost", Data: acp.ToolCallUpdate{ToolCallID: "c", Title: "run_checks", Status: acp.ToolStatusCompleted, Content: []acp.ToolCallContent{{Type: "content", Content: &acp.ContentBlock{Type: "text", Text: result}}}}},
	}
}

func systemPromptOf(t *testing.T, f *hostFixture, i int) string {
	t.Helper()
	sessions := f.fake.NewSessions()
	if len(sessions) <= i {
		t.Fatalf("%d sessions opened, want at least %d", len(sessions), i+1)
	}
	meta := sessions[i].Meta
	if meta == nil || meta.Antigravity == nil || meta.Antigravity.SystemPrompt == nil {
		t.Fatalf("session %d has no system prompt", i)
	}
	return meta.Antigravity.SystemPrompt.Append
}

func TestASessionThatCarriesALostOneOnGetsItsRecord(t *testing.T) {
	f := newFixture(t, func(opts *Options) {
		opts.Replay = func() []runs.Event { return lostSessionEvents("all checks pass") }
	})
	f.host.lost("lost")
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, workflow.StageExecute)); err != nil {
		t.Fatal(err)
	}
	opened := len(f.fake.NewSessions())
	carried := systemPromptOf(t, f, opened-1)
	for _, want := range []string{"Carry out step fourteen", "Half of step fourteen is in.", "all checks pass"} {
		if !strings.Contains(carried, want) {
			t.Fatalf("system prompt lacks %q:\n%s", want, carried)
		}
	}

	if _, err := f.host.NewSession(t.Context(), stageSpec(t, workflow.StageExecute)); err != nil {
		t.Fatal(err)
	}
	if next := systemPromptOf(t, f, opened); strings.Contains(next, "Half of step fourteen") {
		t.Fatal("a session opened on purpose was handed the record of one lost before")
	}
}

type recordAnswer struct {
	mu     sync.Mutex
	host   *Host
	answer string
	asked  []string
}

func (a *recordAnswer) sink(event HostEvent) {
	request, ok := event.Data.(uiRequest)
	if event.Type != EventUIRequest || !ok {
		return
	}
	a.mu.Lock()
	a.asked = append(a.asked, request.Title)
	host, answer := a.host, a.answer
	a.mu.Unlock()
	if err := host.RespondUI(request.RequestID, answer, true); err != nil {
		panic(err)
	}
}

func TestALongRecordWaitsInAFileUntilTheUserSendsIt(t *testing.T) {
	long := strings.Repeat("a line of check output\n", handoverInline/8)
	answers := &recordAnswer{answer: handoverSendYes}
	f := newFixture(t, func(opts *Options) {
		opts.HasUI = true
		opts.Events = answers.sink
		opts.Replay = func() []runs.Event { return lostSessionEvents(long) }
	})
	answers.mu.Lock()
	answers.host = f.host
	answers.mu.Unlock()
	f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond})

	f.host.lost("lost")
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, workflow.StageExecute)); err != nil {
		t.Fatal(err)
	}
	carried := systemPromptOf(t, f, len(f.fake.NewSessions())-1)
	if strings.Contains(carried, long) || !strings.Contains(carried, "tokens") {
		t.Fatal("a long record went into the system prompt instead of a file")
	}
	testkit.WaitFor(t, 5*time.Second, func() bool {
		answers.mu.Lock()
		defer answers.mu.Unlock()
		return len(answers.asked) == 1
	}, "the question whether to send the record")
	if title := answers.asked[0]; !strings.Contains(title, "tokens") {
		t.Fatalf("question = %q, want the record's size", title)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool {
		f.host.notesMu.Lock()
		defer f.host.notesMu.Unlock()
		return strings.Contains(f.host.notes, long)
	}, "the record to wait for the next prompt")

	f.host.SendUserMessage("go on", spec.SendOpts{})
	testkit.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.Prompts()) >= 1 && f.host.IsIdle() }, "the turn")
	if sent := promptText(f.fake.Prompts()[0]); !strings.Contains(sent, long) {
		t.Fatalf("the user sent the record, but the next prompt lacks it:\n%.400s", sent)
	}
}

func TestALongRecordStaysAFileWhenTheUserSaysNo(t *testing.T) {
	long := strings.Repeat("a line of check output\n", handoverInline/8)
	answers := &recordAnswer{answer: handoverSendNo}
	f := newFixture(t, func(opts *Options) {
		opts.HasUI = true
		opts.Events = answers.sink
		opts.Replay = func() []runs.Event { return lostSessionEvents(long) }
	})
	answers.mu.Lock()
	answers.host = f.host
	answers.mu.Unlock()
	f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond})

	f.host.lost("lost")
	if _, err := f.host.NewSession(t.Context(), stageSpec(t, workflow.StageExecute)); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool {
		answers.mu.Lock()
		defer answers.mu.Unlock()
		return len(answers.asked) == 1
	}, "the question whether to send the record")
	f.host.SendUserMessage("go on", spec.SendOpts{})
	testkit.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.Prompts()) >= 1 && f.host.IsIdle() }, "the turn")
	if sent := promptText(f.fake.Prompts()[0]); strings.Contains(sent, "a line of check output") {
		t.Fatal("the record was sent although the user said no")
	}
}

func promptText(params acp.PromptParams) string {
	var texts []string
	for _, block := range params.Prompt {
		texts = append(texts, block.Text)
	}
	return strings.Join(texts, "\n")
}
