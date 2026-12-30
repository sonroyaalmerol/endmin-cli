package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

type hostFixture struct {
	host *Host
	fake *testkit.FakeACP
	errs *testkit.Errors
}

func newFixture(t testing.TB, mutate func(*Options)) *hostFixture {
	t.Helper()
	return newFixtureWith(t, testkit.NewACPHost(), mutate)
}

func newFixtureWith(t testing.TB, fakeHost *testkit.ACPHost, mutate func(*Options)) *hostFixture {
	t.Helper()
	rt, err := agent.New(t.Context(), agent.Options{Starter: fakeHost.Starter(), FileSystem: true, CancelGrace: 500 * time.Millisecond})
	must.OK(t, err)
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := rt.Close(closeCtx); err != nil {
			t.Error(err)
		}
	})
	// Most of these tests are of coding's runs: the first message starts one.
	opts := Options{AgentDir: t.TempDir(), Cwd: testkit.GitRepo(t), WorkflowType: TypeCoding, TypeChosen: true}
	if mutate != nil {
		mutate(&opts)
	}
	host, err := NewHost(context.Background(), rt, opts)
	must.OK(t, err)
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := host.Close(closeCtx); err != nil {
			t.Error(err)
		}
	})
	fake := fakeHost.Fake()
	if fake == nil {
		t.Fatal("fake agent not started")
	}
	return &hostFixture{host: host, fake: fake, errs: &testkit.Errors{}}
}

func modeIDs(calls []acp.SetModeParams) []string {
	out := make([]string, 0, len(calls))
	for _, call := range calls {
		out = append(out, call.ModeID)
	}
	return out
}

func writeLine(conn net.Conn, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(conn, "%s\n", data)
	return err
}

func appendReceipt(host *Host, stage string) error {
	marker, ok := workflow.StageMarker(host)
	if !ok {
		return fmt.Errorf("no stage marker")
	}
	host.AppendEntry(workflow.WorkerReceiptType, map[string]any{
		"runId":    marker.ID,
		"stage":    stage,
		"artifact": marker.ID + "-" + stage + ".md",
		"model":    "gemini-4-neon-high",
	})
	return nil
}

type promptGate struct {
	release chan struct{}
	once    sync.Once
	session chan string
}

func holdResearchPrompt(t *testing.T, fake *testkit.FakeACP) *promptGate {
	t.Helper()
	gate := &promptGate{release: make(chan struct{}), session: make(chan string, 1)}
	t.Cleanup(gate.open)
	fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond, PromptHook: func(ctx context.Context, prompt acp.PromptParams) {
		if !strings.Contains(testkit.PromptText(prompt), "Endmin Research (") {
			return
		}
		select {
		case gate.session <- prompt.SessionID:
		default:
		}
		select {
		case <-gate.release:
		case <-ctx.Done():
		}
	}})
	return gate
}

func (g *promptGate) wait(t *testing.T) string {
	t.Helper()
	var session string
	testkit.WaitFor(t, 5*time.Second, func() bool {
		select {
		case session = <-g.session:
			return true
		default:
			return false
		}
	}, "the research prompt")
	return session
}

func (g *promptGate) open() {
	g.once.Do(func() { close(g.release) })
}
