package toolloop_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/probe"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
)

func waitToolAt(t *testing.T, root string, opts ...toolloop.WorkspaceOption) toolloop.Tool {
	t.Helper()
	tools, err := toolloop.WorkspaceTools(root, opts...)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		if tool.Name == toolloop.WaitUntilToolName {
			return tool
		}
	}
	t.Fatalf("%s is not registered", toolloop.WaitUntilToolName)
	return toolloop.Tool{}
}

func TestWaitUntilSucceedsOnURL(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		if _, err := io.WriteString(w, "status=ready"); err != nil {
			t.Errorf("write body: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	tool := waitToolAt(t, t.TempDir())
	out, err := tool.Run(t.Context(), json.RawMessage(`{"url":"`+server.URL+`","status":201,"contains":"ready"}`))
	if err != nil || !strings.Contains(out, "HTTP 201") || !strings.Contains(out, "1 attempts") {
		t.Fatalf("wait_until = %q, %v; want HTTP 201 on the first attempt", out, err)
	}
}

func TestWaitUntilSucceedsOnTCP(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Errorf("close listener: %v", err)
		}
	})
	addr := listener.Addr().String()
	tool := waitToolAt(t, t.TempDir())
	out, err := tool.Run(t.Context(), json.RawMessage(`{"tcp":"`+addr+`"}`))
	if err != nil || !strings.Contains(out, addr) || !strings.Contains(out, "is open") {
		t.Fatalf("wait_until = %q, %v; want %s reported open", out, err, addr)
	}
}

func TestWaitUntilSucceedsOnReadOnlyCommand(t *testing.T) {
	tool := waitToolAt(t, t.TempDir())
	out, err := tool.Run(t.Context(), json.RawMessage(`{"command":"exit 0"}`))
	if err != nil || !strings.Contains(out, "It is so") || !strings.Contains(out, "exit code: 0") {
		t.Fatalf("wait_until = %q, %v; want the command reported as passing", out, err)
	}
}

func TestWaitUntilStopsWhenCommandIsNotFound(t *testing.T) {
	tool := waitToolAt(t, t.TempDir())
	_, err := tool.Run(t.Context(), json.RawMessage(`{"command":"exit 127","timeout_seconds":1,"every_seconds":1}`))
	if !errors.Is(err, toolloop.ErrWaitStopped) {
		t.Fatalf("err = %v, want ErrWaitStopped for exit code 127", err)
	}
}

func TestWaitUntilPausesForSeconds(t *testing.T) {
	tool := waitToolAt(t, t.TempDir())
	synctest.Test(t, func(t *testing.T) {
		out, err := tool.Run(context.Background(), json.RawMessage(`{"seconds":1}`))
		if err != nil || out != "Waited 1s." {
			t.Fatalf("wait_until = %q, %v; want Waited 1s.", out, err)
		}
	})
}

func TestWaitUntilCapsPauseAtMaxWaitTimeout(t *testing.T) {
	tool := waitToolAt(t, t.TempDir())
	synctest.Test(t, func(t *testing.T) {
		out, err := tool.Run(context.Background(), json.RawMessage(`{"seconds":901}`))
		if err != nil || out != "Waited 15m0s." {
			t.Fatalf("wait_until = %q, %v; want the pause capped at 15m0s", out, err)
		}
	})
}

func TestWaitUntilRejectsConflictingModes(t *testing.T) {
	tool := waitToolAt(t, t.TempDir())
	for _, args := range []string{
		`{"url":"http://127.0.0.1:1","tcp":"127.0.0.1:1","timeout_seconds":1,"every_seconds":1}`,
		`{"url":"http://127.0.0.1:1","command":"exit 0","timeout_seconds":1,"every_seconds":1}`,
		`{"tcp":"127.0.0.1:1","seconds":1}`,
		`{"command":"exit 0","seconds":1}`,
	} {
		if _, err := tool.Run(t.Context(), json.RawMessage(args)); !errors.Is(err, toolloop.ErrWaitMode) {
			t.Errorf("%s: err = %v, want ErrWaitMode", args, err)
		}
	}
}

func TestWaitUntilRejectsURLModifiersWithoutURL(t *testing.T) {
	tool := waitToolAt(t, t.TempDir())
	for _, args := range []string{
		`{"tcp":"127.0.0.1:1","status":200,"timeout_seconds":1,"every_seconds":1}`,
		`{"command":"exit 0","contains":"ok","timeout_seconds":1,"every_seconds":1}`,
	} {
		if _, err := tool.Run(t.Context(), json.RawMessage(args)); !errors.Is(err, toolloop.ErrWaitURLOnly) {
			t.Errorf("%s: err = %v, want ErrWaitURLOnly", args, err)
		}
	}
}

func TestWaitUntilRequiresAMode(t *testing.T) {
	tool := waitToolAt(t, t.TempDir())
	if _, err := tool.Run(t.Context(), json.RawMessage(`{}`)); !errors.Is(err, toolloop.ErrWaitNone) {
		t.Fatalf("err = %v, want ErrWaitNone", err)
	}
}

func TestWaitUntilRejectsNegativeTimes(t *testing.T) {
	tool := waitToolAt(t, t.TempDir())
	for _, args := range []string{
		`{"seconds":-1}`,
		`{"tcp":"127.0.0.1:1","every_seconds":-1,"timeout_seconds":1}`,
	} {
		if _, err := tool.Run(t.Context(), json.RawMessage(args)); !errors.Is(err, toolloop.ErrWaitSeconds) {
			t.Errorf("%s: err = %v, want ErrWaitSeconds", args, err)
		}
	}
}

func TestWaitUntilRefusesAgentSettingsDatabase(t *testing.T) {
	root, agent := t.TempDir(), t.TempDir()
	db := filepath.Join(agent, "settings.db")
	if err := os.WriteFile(db, []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	tool := waitToolAt(t, root, toolloop.WithAgentDir(agent))
	args, err := json.Marshal(map[string]string{"command": "strings '" + db + "'"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = tool.Run(t.Context(), args)
	if err == nil {
		t.Fatal("wait_until read the agent settings database")
	}
	if !strings.Contains(err.Error(), "settings database") {
		t.Fatalf("err = %v, want the guard's refusal of the agent settings database", err)
	}
}

func TestWaitUntilRefusesMutatingCommandBeforeAskingApproval(t *testing.T) {
	approvals := 0
	tool := waitToolAt(t, t.TempDir(), toolloop.WithShellApproval(func(context.Context, string, shell.Assessment) error {
		approvals++
		return nil
	}))
	if _, err := tool.Run(t.Context(), json.RawMessage(`{"command":"sudo touch marker"}`)); !errors.Is(err, toolloop.ErrWaitReadOnly) {
		t.Fatalf("err = %v, want ErrWaitReadOnly", err)
	}
	if approvals != 0 {
		t.Fatalf("approval calls = %d, want 0 before the read-only refusal", approvals)
	}
}

func TestWaitUntilEnforcesStrictShellGuard(t *testing.T) {
	tool := waitToolAt(t, t.TempDir(), toolloop.WithShellGuard(guard.Strict))
	if _, err := tool.Run(t.Context(), json.RawMessage(`{"command":"cat /dev/null"}`)); err == nil || !strings.Contains(err.Error(), "[shell-guard]") {
		t.Fatalf("err = %v, want the strict shell guard refusal", err)
	}
}

func TestWaitUntilRefusesMutatingCommand(t *testing.T) {
	root := t.TempDir()
	keep := filepath.Join(root, "keep")
	if err := os.WriteFile(keep, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := waitToolAt(t, root)
	if _, err := tool.Run(t.Context(), json.RawMessage(`{"command":"rm keep"}`)); !errors.Is(err, toolloop.ErrWaitReadOnly) {
		t.Fatalf("err = %v, want ErrWaitReadOnly", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("keep was removed: %v", err)
	}
}

func TestWaitUntilRefusesCommandThatWaits(t *testing.T) {
	tool := waitToolAt(t, t.TempDir())
	if _, err := tool.Run(t.Context(), json.RawMessage(`{"command":"sleep 5","timeout_seconds":1,"every_seconds":1}`)); !errors.Is(err, toolloop.ErrWaitCommand) {
		t.Fatalf("err = %v, want ErrWaitCommand", err)
	}
}

func TestWaitUntilRefusesURLWithoutSchemeWithoutPolling(t *testing.T) {
	tool := waitToolAt(t, t.TempDir())
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		_, err := tool.Run(context.Background(), json.RawMessage(`{"url":"localhost:8080/health","timeout_seconds":300}`))
		if !errors.Is(err, probe.ErrURL) {
			t.Fatalf("err = %v, want ErrURL", err)
		}
		if elapsed := time.Since(started); elapsed != 0 {
			t.Fatalf("wait_until polled for %s; want the malformed URL refused at once", elapsed)
		}
	})
}

func TestWaitUntilRefusesTCPWithoutPortWithoutPolling(t *testing.T) {
	tool := waitToolAt(t, t.TempDir())
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		_, err := tool.Run(context.Background(), json.RawMessage(`{"tcp":"localhost","timeout_seconds":300}`))
		if !errors.Is(err, probe.ErrTCPAddr) {
			t.Fatalf("err = %v, want ErrTCPAddr", err)
		}
		if elapsed := time.Since(started); elapsed != 0 {
			t.Fatalf("wait_until polled for %s; want the malformed TCP address refused at once", elapsed)
		}
	})
}
