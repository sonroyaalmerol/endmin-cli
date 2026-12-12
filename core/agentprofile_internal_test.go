package core

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/acptest"
	"github.com/sonroyaalmerol/endmin-cli/internal/agyagent"
)

type argvRecorder struct {
	mu    sync.Mutex
	argvs [][]string
}

func (r *argvRecorder) starter(base acp.Starter) acp.Starter {
	return func(ctx context.Context, cfg acp.Config, args []string) (io.ReadCloser, io.WriteCloser, acp.Command, error) {
		r.mu.Lock()
		r.argvs = append(r.argvs, slices.Clone(args))
		r.mu.Unlock()
		return base(ctx, cfg, args)
	}
}

func (r *argvRecorder) first(t *testing.T) []string {
	t.Helper()
	acptest.WaitFor(t, 10*time.Second, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.argvs) > 0
	}, "the agy process")
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.argvs[0])
}

func flagValue(args []string, flag string) string {
	for i, arg := range args {
		if arg == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func TestStartRunInstallsCustomAgent(t *testing.T) {
	starter := acptest.NewHost()
	starter.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	agentDir := t.TempDir()
	home := t.TempDir()
	recorder := &argvRecorder{}
	c, err := New(
		WithAgentDir(agentDir),
		WithStarter(recorder.starter(starter.Starter())),
		WithHome(home),
		WithLogger(slog.New(slog.DiscardHandler)),
		WithCancelGrace(500*time.Millisecond),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := c.Close(closeCtx); err != nil {
			t.Error(err)
		}
	})
	run, err := c.StartRun(context.Background(), Task{Text: "Ship the parser rewrite", Cwd: acptest.GitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	args := recorder.first(t)
	wantGemini := filepath.Join(agentDir, "agy", "gemini")
	wantLog := filepath.Join(agentDir, "agy", "logs", "acp-"+run.ID()+".log")
	if got := flagValue(args, "--agent"); got != agyagent.AgentName {
		t.Fatalf("--agent = %q in %v", got, args)
	}
	if got := flagValue(args, "--gemini-dir"); got != wantGemini {
		t.Fatalf("--gemini-dir = %q, want %q", got, wantGemini)
	}
	if got := flagValue(args, "--log-file"); got != wantLog {
		t.Fatalf("--log-file = %q, want %q", got, wantLog)
	}
	for _, flag := range []string{"--gemini-dir", "--log-file"} {
		if value := flagValue(args, flag); !filepath.IsAbs(value) {
			t.Fatalf("%s = %q, want an absolute path", flag, value)
		}
	}
	agentFile := filepath.Join(wantGemini, "config", "agents", agyagent.AgentName, "agent.md")
	data, err := os.ReadFile(agentFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "workflow_read: {eager: true}") || !strings.Contains(string(data), "tools: []") {
		t.Fatalf("agent.md = %s", data)
	}
	link := filepath.Join(wantGemini, "antigravity-cli")
	target := filepath.Join(home, ".gemini", "antigravity-cli")
	current, err := os.Readlink(link)
	if err != nil {
		t.Fatal(err)
	}
	if current != target {
		t.Fatalf("antigravity-cli -> %q, want %q", current, target)
	}
}

func TestProbeModelsSkipsCustomAgent(t *testing.T) {
	starter := acptest.NewHost()
	starter.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
	recorder := &argvRecorder{}
	c, err := New(
		WithAgentDir(t.TempDir()),
		WithStarter(recorder.starter(starter.Starter())),
		WithHome(t.TempDir()),
		WithLogger(slog.New(slog.DiscardHandler)),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := c.Close(closeCtx); err != nil {
			t.Error(err)
		}
	})
	if _, err := c.probeModels(context.Background()); err != nil {
		t.Fatal(err)
	}
	args := recorder.first(t)
	if got := flagValue(args, "--agent"); got != "" {
		t.Fatalf("probe models passed --agent %q in %v", got, args)
	}
}
