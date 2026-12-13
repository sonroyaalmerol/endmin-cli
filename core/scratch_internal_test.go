package core

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/acptest"
)

func newScratchCore(t *testing.T, opts ...Option) (*Core, string) {
	t.Helper()
	agentDir := t.TempDir()
	options := []Option{
		WithAgentDir(agentDir),
		WithHome(t.TempDir()),
		WithStarter(acptest.NewHost().Starter()),
	}
	options = append(options, opts...)
	c, err := New(options...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := c.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return c, agentDir
}

func closeRuntime(t *testing.T, rt *agent.Runtime) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := rt.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeScratchDir(t *testing.T) {
	c, agentDir := newScratchCore(t)
	rt, err := c.newRuntime(t.Context(), t.TempDir(), nil, DriverConfig{}, resolveRunDefaults(Task{}, c.opts, settingValues{}), true)
	if err != nil {
		t.Fatal(err)
	}
	root := rt.ScratchDir()
	prefix := filepath.Join(agentDir, "tmp") + string(filepath.Separator)
	if !strings.HasPrefix(root, prefix) {
		t.Fatalf("scratch dir = %q, want a child of %q", root, prefix)
	}
	closeRuntime(t, rt)
	if _, err := os.Stat(root); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("scratch dir survived close: %v", err)
	}
}

func TestWithoutScratchDisablesScratchDir(t *testing.T) {
	c, _ := newScratchCore(t, WithoutScratch())
	rt, err := c.newRuntime(t.Context(), t.TempDir(), nil, DriverConfig{}, resolveRunDefaults(Task{}, c.opts, settingValues{}), true)
	if err != nil {
		t.Fatal(err)
	}
	if root := rt.ScratchDir(); root != "" {
		t.Fatalf("scratch dir = %q, want empty", root)
	}
	closeRuntime(t, rt)
}
