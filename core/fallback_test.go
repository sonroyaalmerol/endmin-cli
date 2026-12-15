package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

type eventLog struct {
	mu     sync.Mutex
	events []HostEvent
}

func (l *eventLog) sink(event HostEvent) {
	l.mu.Lock()
	l.events = append(l.events, event)
	l.mu.Unlock()
}

func (l *eventLog) count(kind EventType) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	total := 0
	for _, event := range l.events {
		if event.Type == kind {
			total++
		}
	}
	return total
}

func (l *eventLog) first(kind EventType) (HostEvent, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, event := range l.events {
		if event.Type == kind {
			return event, true
		}
	}
	return HostEvent{}, false
}

func (l *eventLog) notices() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, 0, len(l.events))
	for _, event := range l.events {
		if event.Type != EventUINotify {
			continue
		}
		if data, ok := event.Data.(uiNotify); ok {
			out = append(out, data.Message)
		}
	}
	return out
}

func (l *eventLog) find(t *testing.T, text string) {
	t.Helper()
	testkit.WaitFor(t, 5*time.Second, func() bool {
		for _, notice := range l.notices() {
			if strings.Contains(notice, text) {
				return true
			}
		}
		return false
	}, "the notice containing "+text)
}

func TestNewFailsOnAgentFallback(t *testing.T) {
	var events eventLog
	logFile := filepath.Join(t.TempDir(), "acp.log")
	fakeHost := testkit.NewACPHost()
	fakeHost.SetScript(testkit.Script{NewSessionHook: func(context.Context, acp.NewSessionParams) {
		file, err := os.OpenFile(logFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Errorf("open the log: %v", err)
			return
		}
		_, writeErr := fmt.Fprintf(file, "Agent %q not found, falling back to default\n", agent.AgyAgentName)
		closeErr := file.Close()
		if writeErr != nil {
			t.Errorf("write the log: %v", writeErr)
		}
		if closeErr != nil {
			t.Errorf("close the log: %v", closeErr)
		}
	}})
	rt, err := agent.New(t.Context(), agent.Options{Starter: fakeHost.Starter(), FileSystem: true, CancelGrace: 500 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := rt.Close(closeCtx); err != nil {
			t.Error(err)
		}
	})
	profile := &agent.AgyProfile{Name: agent.AgyAgentName, LogFile: logFile}
	opts := Options{AgentDir: t.TempDir(), Cwd: testkit.GitRepo(t), Events: events.sink, AgentProfile: profile}
	if _, err := NewHost(context.Background(), rt, opts); !errors.Is(err, agent.ErrAgyAgentFallback) {
		t.Fatalf("New error = %v, want ErrAgentFallback", err)
	}
	event, ok := events.first(EventAgentFallback)
	if !ok {
		t.Fatal("no agent_fallback event")
	}
	payload, ok := event.Data.(AgentFallback)
	if !ok || payload.Agent != agent.AgyAgentName || payload.LogFile != logFile {
		t.Fatalf("agent_fallback payload = %+v", event.Data)
	}
	if events.count(EventError) == 0 {
		t.Fatal("no error event for the fallback")
	}
}

func TestNewSessionEmitsAgentUnverified(t *testing.T) {
	var events eventLog
	logFile := filepath.Join(t.TempDir(), "missing.log")
	f := newFixture(t, func(opts *Options) {
		opts.Events = events.sink
		opts.AgentProfile = &agent.AgyProfile{Name: agent.AgyAgentName, LogFile: logFile}
	})
	f.host.fallbackWait = time.Millisecond
	if got := events.count(EventAgentUnverified); got != 1 {
		t.Fatalf("agent_unverified events = %d, want 1", got)
	}
	event, _ := events.first(EventAgentUnverified)
	payload, ok := event.Data.(AgentFallback)
	if !ok || payload.Agent != agent.AgyAgentName || payload.LogFile != logFile {
		t.Fatalf("agent_unverified payload = %+v", event.Data)
	}
	if _, err := f.host.NewSession(context.Background(), endmin.NewSessionSpec{}); err != nil {
		t.Fatal(err)
	}
	if got := events.count(EventAgentUnverified); got != 1 {
		t.Fatalf("agent_unverified events after a second session = %d, want 1", got)
	}
}

func TestNativeToolCallStopsRun(t *testing.T) {
	var events eventLog
	logFile := filepath.Join(t.TempDir(), "acp.log")
	if err := os.WriteFile(logFile, []byte("started\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, func(opts *Options) {
		opts.Events = events.sink
		opts.AgentProfile = &agent.AgyProfile{Name: agent.AgyAgentName, LogFile: logFile}
	})
	f.host.fallbackWait = time.Millisecond
	f.fake.SetScript(testkit.Script{
		Delay: 2 * time.Second,
		ToolCalls: []acp.ToolCall{
			{ToolCallID: "call-native", Name: "run_command", Kind: acp.ToolKindExecute, Status: acp.ToolStatusInProgress},
		},
	})
	if err := f.host.Start("Ship the parser rewrite"); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 10*time.Second, func() bool { return events.count(EventAgentFallback) == 1 }, "the agent_fallback event")
	event, _ := events.first(EventAgentFallback)
	payload, ok := event.Data.(AgentFallback)
	if !ok || payload.Reason != "native tool run_command" || payload.Agent != agent.AgyAgentName {
		t.Fatalf("agent_fallback payload = %+v", event.Data)
	}
	testkit.WaitFor(t, 5*time.Second, func() bool { return f.host.IsIdle() }, "the cancelled turn")
	testkit.WaitFor(t, 5*time.Second, func() bool {
		select {
		case <-f.host.driverDone:
			return true
		default:
			return false
		}
	}, "the stopped driver")
	if got := f.host.governanceNotices(); len(got) != 0 {
		t.Fatalf("governance notices = %v, want none", got)
	}
	if events.count(EventError) == 0 {
		t.Fatal("no error event for the native tool call")
	}
	if events.count(EventPolicyViolation) != 0 {
		t.Fatal("a fallback native call was reported as a policy violation")
	}
}
