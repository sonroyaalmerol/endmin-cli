package core

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/ops"
)

// redSquare is a picture whose only content is its color.
func redSquare(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for x := range 64 {
		for y := range 64 {
			img.Set(x, y, color.RGBA{R: 220, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestAgySeesAnImageItIsSent sends a real agy session an image with the
// user's message.
func TestAgySeesAnImageItIsSent(t *testing.T) {
	if os.Getenv("ENDMIN_E2E") != "1" {
		t.Skip("set ENDMIN_E2E=1 to run against the real agy acp")
	}
	dir := testkit.GitRepo(t)
	bin := filepath.Join(t.TempDir(), "endmin-cli")
	if out, err := exec.Command("go", "build", "-o", bin, "../cmd/endmin-cli").CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	c, err := New(WithAgentDir(t.TempDir()), WithAgyPath("agy"), WithBridgeCommand(BridgeCommand{Path: bin, Args: []string{"mcp-bridge"}}), WithLogger(slog.New(slog.NewTextHandler(os.Stderr, nil))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	models := spec.ModelConfig{Roles: map[spec.Role][]string{spec.Primary: {"antigravity/gemini-4-neon-medium"}}}
	m := &runtimeManager{core: c, reg: c.registry(models), runID: "e2e", cwd: dir}
	h, err := NewHost(t.Context(), nil, Options{AgentDir: c.opts.agentDir, Cwd: dir, Runtimes: m, Registry: m.reg, Models: models, BridgeCommand: c.opts.bridge, Logger: c.opts.logger, WorkflowType: ops.Name, TypeChosen: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(context.Background()) })
	if !h.agentSeesImages() {
		t.Fatal("agy does not say it takes images in prompts")
	}
	img, err := llm.PrepareImage(redSquare(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.StartWith("What single color fills the attached image? Answer with one word and use no tools.", Attached{Images: []llm.Image{img}}); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 3*time.Minute, func() bool { return strings.Contains(h.said.Render(), "Assistant:") && h.queue.isIdle() }, "agy's answer")
	said := h.said.Render()
	t.Log(said)
	if !strings.Contains(strings.ToLower(said), "red") {
		t.Fatalf("agy did not see the image:\n%s", said)
	}
}

// TestAgyWorkerSeesAnImageItReads has a real agy worker read an image file
// through the harness's read_file.
func TestAgyWorkerSeesAnImageItReads(t *testing.T) {
	dir := testkit.GitRepo(t)
	if err := os.WriteFile(filepath.Join(dir, "shot.png"), redSquare(t), 0o600); err != nil {
		t.Fatal(err)
	}
	h := liveHost(t, dir, spec.ModelConfig{})
	out, err := h.runAgentLoop(t.Context(), "antigravity/gemini-4-neon-medium", &toolloop.Loop{
		Client:       h.client(),
		Stage:        spec.StageDiscover,
		SystemPrompt: prompt.Content("You inspect files."),
		Prompt:       "Read shot.png with read_file and report under '## Findings' the single color that fills it, in one word.",
		Workspace:    dir,
		Builtins:     []string{toolloop.ReadFileToolName},
		Gate:         toolloop.AllowAll,
		Deadline:     5 * time.Minute,
		OnEvent:      func(event toolloop.LoopEvent) { t.Logf("%s %s %.200s", event.Kind, event.Name, event.Text) },
	})
	t.Logf("%v\n%s", err, out.Markdown)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(out.Markdown), "red") {
		t.Fatalf("the worker did not see the image:\n%s", out.Markdown)
	}
}
