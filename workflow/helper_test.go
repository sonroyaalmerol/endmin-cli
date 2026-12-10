package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/sonroyaalmerol/snry-agy/acp"
	"github.com/sonroyaalmerol/snry-agy/agent"
	"github.com/sonroyaalmerol/snry-agy/internal/acptest"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp"
)

type hostFixture struct {
	host *Host
	fake *acptest.Fake
	errs *acptest.Errors
}

func newFixture(t *testing.T, mutate func(*Options)) *hostFixture {
	t.Helper()
	fakeHost := acptest.NewHost()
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
	opts := Options{AgentDir: t.TempDir(), Cwd: acptest.GitRepo(t)}
	if mutate != nil {
		mutate(&opts)
	}
	host, err := New(context.Background(), rt, opts)
	if err != nil {
		t.Fatal(err)
	}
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
	return &hostFixture{host: host, fake: fake, errs: &acptest.Errors{}}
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
	marker, ok := mwp.StageMarker(host)
	if !ok {
		return fmt.Errorf("no stage marker")
	}
	host.AppendEntry(mwp.WorkerReceiptType, map[string]any{
		"runId":    marker.ID,
		"stage":    stage,
		"artifact": marker.ID + "-" + stage + ".md",
		"model":    "gemini-4-neon-high",
	})
	return nil
}
