package toolloop

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func TestWorkerUsesProviderRetentionUnlessOverridden(t *testing.T) {
	for _, mode := range []string{"long", "none", "short"} {
		l := Loop{Model: spec.ModelRef{Provider: "test", ID: "model"}, Client: &llm.Client{Providers: map[string]spec.Provider{"test": {CacheRetention: mode}}}}
		if l.cacheRetention() != mode {
			t.Errorf("retention = %q, want %q", l.cacheRetention(), mode)
		}
		l.CacheRetention = "short"
		if l.cacheRetention() != "short" {
			t.Fatal("ignored explicit override")
		}
	}
}

func TestWorkerShellProtectsAgentSettings(t *testing.T) {
	l := Loop{Workspace: t.TempDir(), AgentDir: t.TempDir(), Client: &llm.Client{}, Stage: spec.StageImplement}
	_, tools, _, err := l.prepare()
	if err != nil {
		t.Fatal(err)
	}
	defer l.background.Close()
	args, err := json.Marshal(bashArgs{Command: "strings '" + filepath.Join(l.AgentDir, "settings.db") + "'"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tools[BashToolName].Run(t.Context(), args); err == nil || !strings.Contains(err.Error(), "settings database") {
		t.Fatalf("guard = %v", err)
	}
}

func TestClipLargeBatchAndOldImages(t *testing.T) {
	images := []llm.Image{{Data: []byte("image")}}
	h := []llm.Message{{Role: "user", Images: images}, {Role: "assistant"}, {Role: "tool", Images: images}, {Role: "assistant"}, {Role: "tool", Images: images}}
	out, changed := clipOldToolOutput(h, 1)
	if !changed || len(out[0].Images) != 1 || len(out[2].Images) != 0 || len(out[4].Images) != 1 || messageBytes(out) >= messageBytes(h) {
		t.Fatal("expected only the old tool image to be removed")
	}
	batch := make([]llm.Message, 5)
	for i := range batch {
		batch[i] = llm.Message{Role: "tool", Content: strings.Repeat("x", 4000)}
	}
	if size := messageBytes(clipOversizedMessages(batch, 8000)); size > 8000 || len(batch[0].Content) != 4000 {
		t.Fatalf("clipped batch = %d bytes", size)
	}
}
