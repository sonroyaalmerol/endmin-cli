package workflow

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/snry-agy/acp"
	"github.com/sonroyaalmerol/snry-agy/agent"
	"github.com/sonroyaalmerol/snry-agy/internal/acptest"
	"github.com/sonroyaalmerol/snry-ai-logic/mwp"
)

func TestBridgeCallDetection(t *testing.T) {
	cases := []struct {
		name string
		call acp.ToolCallUpdate
		want string
		ok   bool
	}{
		{"bare name", acp.ToolCallUpdate{Name: "mwp_handoff"}, "mwp_handoff", true},
		{"mcp prefix", acp.ToolCallUpdate{Name: "mcp__mwp__mwp_handoff"}, "mwp_handoff", true},
		{"slash prefix", acp.ToolCallUpdate{Name: "mwp/mwp_handoff"}, "mwp_handoff", true},
		{"dot prefix", acp.ToolCallUpdate{Name: "mwp.mwp_handoff"}, "mwp_handoff", true},
		{"underscore prefix", acp.ToolCallUpdate{Name: "mwp_mwp_handoff"}, "mwp_handoff", true},
		{"title", acp.ToolCallUpdate{Title: "mcp__mwp__mwp_start"}, "mwp_start", true},
		{"raw server", acp.ToolCallUpdate{RawInput: []byte(`{"server":"mwp","tool":"mwp_control"}`)}, "mwp_control", true},
		{"raw server bare", acp.ToolCallUpdate{RawInput: []byte(`{"server":"mwp"}`)}, "", true},
		{"native", acp.ToolCallUpdate{Name: "edit"}, "", false},
		{"unrelated", acp.ToolCallUpdate{Name: "custom_tool"}, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := bridgeCall(tc.call)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("bridgeCall = (%q, %v), want (%q, %v)", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestStagePolicyBridgeCallsAreAllowed(t *testing.T) {
	f := newFixture(t, nil)
	host := f.host
	host.setEntries(stageEntries(mwp.StageResearch))
	host.SetActive([]string{"read"})
	for _, call := range []acp.ToolCallUpdate{
		{Name: "mcp__mwp__mwp_handoff", Kind: acp.ToolKindOther},
		{Name: "mwp/mwp_handoff", Kind: acp.ToolKindOther},
		{Title: "mwp_handoff", Kind: acp.ToolKindOther},
		{RawInput: []byte(`{"server":"mwp","tool":"mwp_handoff"}`), Kind: acp.ToolKindOther},
	} {
		decision, err := host.policy().Decide(context.Background(), agent.PermissionRequest{
			SessionID: host.SessionID(),
			Request:   acp.PermissionRequest{SessionID: host.SessionID(), ToolCall: call},
		})
		if err != nil {
			t.Fatal(err)
		}
		if decision.Verdict != agent.VerdictAllow {
			t.Fatalf("bridge call %+v = %d (%s), want allow", call, decision.Verdict, decision.Reason)
		}
	}
}

func TestStagePolicyUnknownTools(t *testing.T) {
	f := newFixture(t, nil)
	host := f.host
	_, baseActive := toolSets(mwp.Describe(mwp.ModelConfig{}))
	host.SetActive(baseActive)
	cases := []struct {
		name  string
		stage int
		live  bool
		kind  string
		tool  string
		want  agent.Verdict
	}{
		{"research unknown", mwp.StageResearch, true, acp.ToolKindOther, "custom_tool", agent.VerdictReject},
		{"plan unknown", mwp.StagePlan, true, acp.ToolKindOther, "custom_tool", agent.VerdictReject},
		{"execute unknown", mwp.StageExecute, true, acp.ToolKindOther, "custom_tool", agent.VerdictDefer},
		{"no marker unknown", 0, false, acp.ToolKindOther, "custom_tool", agent.VerdictDefer},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.live {
				host.setEntries(stageEntries(tc.stage))
			} else {
				host.setEntries(nil)
			}
			call := acp.ToolCallUpdate{ToolCallID: "call-" + tc.name, Name: tc.tool, Kind: tc.kind}
			decision, err := host.policy().Decide(context.Background(), agent.PermissionRequest{
				SessionID: host.SessionID(),
				Request:   acp.PermissionRequest{SessionID: host.SessionID(), ToolCall: call},
			})
			if err != nil {
				t.Fatal(err)
			}
			if decision.Verdict != tc.want {
				t.Fatalf("verdict = %d (%s), want %d", decision.Verdict, decision.Reason, tc.want)
			}
		})
	}
}

func TestGuardTimingAndScope(t *testing.T) {
	f := newFixture(t, nil)
	host := f.host
	host.setEntries(stageEntries(mwp.StageResearch))
	session := host.SessionID()

	edit := acp.ToolCallUpdate{ToolCallID: "call-edit", Kind: acp.ToolKindEdit, Status: acp.ToolStatusInProgress}
	host.observe(agent.Event{Type: agent.EventToolCallUpdate, SessionID: session, Data: edit})
	if !host.takeFlag(&host.violation) {
		t.Fatal("an executing edit in research did not violate the stage policy")
	}
	host.observe(agent.Event{Type: agent.EventToolCall, SessionID: session, Data: acp.ToolCall{ToolCallID: "call-pending", Kind: acp.ToolKindEdit, Status: acp.ToolStatusPending}})
	if host.takeFlag(&host.violation) {
		t.Fatal("a pending edit was treated as an executing call")
	}

	foreign := acp.ToolCallUpdate{ToolCallID: "call-foreign", Kind: acp.ToolKindEdit, Status: acp.ToolStatusInProgress}
	host.observe(agent.Event{Type: agent.EventToolCallUpdate, SessionID: "other-session", Data: foreign})
	if host.takeFlag(&host.violation) {
		t.Fatal("a foreign session call was guarded")
	}

	bridge := acp.ToolCallUpdate{ToolCallID: "call-bridge", Name: "mcp__mwp__mwp_handoff", Kind: acp.ToolKindOther, Status: acp.ToolStatusInProgress}
	host.observe(agent.Event{Type: agent.EventToolCallUpdate, SessionID: session, Data: bridge})
	if host.takeFlag(&host.violation) {
		t.Fatal("a bridge tool call was guarded")
	}

	host.markPermission("call-seen")
	seen := acp.ToolCallUpdate{ToolCallID: "call-seen", Kind: acp.ToolKindEdit, Status: acp.ToolStatusInProgress}
	host.observe(agent.Event{Type: agent.EventToolCallUpdate, SessionID: session, Data: seen})
	if host.takeFlag(&host.violation) {
		t.Fatal("a call that went through the permission request was guarded")
	}
}

func TestGuardRecovery(t *testing.T) {
	var mu sync.Mutex
	var errors int
	sink := func(event Event) {
		if event.Type != "error" {
			return
		}
		mu.Lock()
		errors++
		mu.Unlock()
	}
	f := newFixture(t, func(opts *Options) { opts.Events = sink })
	host := f.host
	f.fake.SetScript(acptest.Script{
		Delay: 5 * time.Millisecond,
		ToolCalls: []acp.ToolCall{
			{ToolCallID: "call-edit", Kind: acp.ToolKindEdit, Status: acp.ToolStatusInProgress, Locations: []acp.ToolCallLocation{{Path: "main.go"}}},
		},
	})
	if err := host.Start("Ship the parser rewrite"); err != nil {
		t.Fatal(err)
	}
	acptest.WaitFor(t, 10*time.Second, func() bool {
		return len(host.governanceNotices()) >= maxGuardNotices && host.IsIdle()
	}, "the governance notices and a settled run")
	acptest.WaitFor(t, 5*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return errors > 0
	}, "the guard stop error")
	notices := host.governanceNotices()
	if len(notices) != maxGuardNotices {
		t.Fatalf("governance notices = %d, want %d", len(notices), maxGuardNotices)
	}
	for _, notice := range notices {
		if !strings.Contains(notice, "blocked by the MWP workflow") {
			t.Fatalf("notice = %q", notice)
		}
	}
	prompts := acptest.PromptTexts(f.fake.Prompts())
	if len(prompts) != maxGuardNotices+1 {
		t.Fatalf("prompts = %d, want %d", len(prompts), maxGuardNotices+1)
	}
	sent := host.lastSent()
	for _, prompt := range prompts {
		if slices.Contains(sent, prompt) || slices.Contains(notices, prompt) {
			continue
		}
		t.Fatalf("prompt %q was neither engine-originated nor a governance notice", prompt)
	}
}

func TestAbortWithoutPromptKeepsFlagClear(t *testing.T) {
	f := newFixture(t, nil)
	host := f.host
	if err := host.Abort(context.Background()); err != nil {
		t.Fatal(err)
	}
	host.mu.Lock()
	aborted := host.aborted
	host.mu.Unlock()
	if aborted {
		t.Fatal("abort without an active prompt set the aborted flag")
	}
}

func TestHasPendingPromptSkipsCommands(t *testing.T) {
	f := newFixture(t, nil)
	host := f.host
	host.enqueue(queueItem{command: mwp.CmdMWPNext})
	if host.hasPendingPrompt() {
		t.Fatal("a queued command counts as a pending prompt")
	}
	host.enqueue(queueItem{text: "operator note"})
	if !host.hasPendingPrompt() {
		t.Fatal("a queued text prompt was not detected")
	}
}
