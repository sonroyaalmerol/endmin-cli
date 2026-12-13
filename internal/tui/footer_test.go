package tui

import (
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/tui/common"
	"github.com/sonroyaalmerol/endmin-cli/internal/tui/styles"
)

func TestFooterNoModel(t *testing.T) {
	st := newStyles()
	line := footerState{cwd: "/tmp/project", home: "/tmp"}.statsLine(false, 80, st)
	plain := stripped(line)
	if !strings.Contains(plain, "0%") {
		t.Fatalf("stats line = %q, want 0%%", plain)
	}
	if !strings.Contains(plain, "no model") {
		t.Fatalf("stats line = %q, want no model", plain)
	}
}

func TestFooterStatsStartOnGutter(t *testing.T) {
	st := newStyles()
	rendered := footerState{}.render(testLayout(80, 40), st)
	found := false
	for _, line := range strings.Split(rendered, "\n") {
		plain := stripped(line)
		if !strings.Contains(plain, "0%") {
			continue
		}
		found = true
		want := strings.Repeat(" ", styles.Gutter) + "0%"
		if !strings.HasPrefix(plain, want) {
			t.Fatalf("stats line = %q, want the gutter then 0%%", plain)
		}
	}
	if !found {
		t.Fatalf("footer = %q, want a stats line", stripped(rendered))
	}
}

func TestFooterModelProvider(t *testing.T) {
	st := newStyles()
	footer := footerState{cwd: "/tmp/project", home: "/tmp", model: "deepseek/deepseek-chat", effort: "high"}
	plain := stripped(footer.statsLine(false, 120, st))
	if !strings.Contains(plain, "(deepseek) deepseek-chat • high") {
		t.Fatalf("stats line = %q", plain)
	}
}

func TestFooterUsage(t *testing.T) {
	st := newStyles()
	footer := footerState{usage: &usageData{Size: 1000, Used: 100}, model: "deepseek/deepseek-chat"}
	plain := stripped(footer.statsLine(false, 120, st))
	if !strings.Contains(plain, "10%") {
		t.Fatalf("stats line = %q, want 10%%", plain)
	}
}

func TestFooterAntigravityProvider(t *testing.T) {
	st := newStyles()
	footer := footerState{cwd: "/tmp/project", home: "/tmp", model: "gemini-4-neon-medium", driver: agyDriverName}
	if plain := stripped(footer.statsLine(false, 120, st)); !strings.Contains(plain, "(antigravity) gemini-4-neon-medium") {
		t.Fatalf("stats line = %q, want the antigravity provider", plain)
	}
	prefixed := footerState{model: "antigravity/gemini-4-neon-medium"}
	if plain := stripped(prefixed.statsLine(false, 120, st)); !strings.Contains(plain, "(antigravity) gemini-4-neon-medium") {
		t.Fatalf("stats line = %q, want the antigravity provider", plain)
	}
	bare := footerState{model: "gemini-4-neon-medium", driver: "api"}
	if plain := stripped(bare.statsLine(false, 120, st)); strings.Contains(plain, "antigravity") {
		t.Fatalf("stats line = %q, want no provider prefix", plain)
	}
}

func TestFooterClipsLinesToWidth(t *testing.T) {
	st := newStyles()
	footer := footerState{
		cwd:      "/tmp/project",
		home:     "/tmp",
		model:    "deepseek/deepseek-chat",
		statuses: map[string]string{"run": strings.Repeat("x", 300)},
	}
	rendered := footer.render(testLayout(120, 40), st)
	lines := strings.Split(rendered, "\n")
	if len(lines) != 3 {
		t.Fatalf("footer lines = %d, want 3", len(lines))
	}
	for _, line := range lines {
		if width := common.VisualRows(line, 120); width != 1 {
			t.Fatalf("line = %q, width rows = %d", stripped(line), width)
		}
	}
	if !strings.Contains(stripped(lines[2]), "…") {
		t.Fatalf("status line = %q, want a clip marker", stripped(lines[2]))
	}
}

func TestFooterKeepsModelWhenStatsOverflow(t *testing.T) {
	st := newStyles()
	footer := footerState{
		model: "deepseek/deepseek-chat",
		usage: &usageData{Size: 1000, Used: 100, Meta: &usageMetaData{PromptTokens: 123456, CompletionTokens: 987654}},
	}
	plain := stripped(footer.statsLine(false, 40, st))
	if !strings.Contains(plain, "(deepseek) deepseek-chat") {
		t.Fatalf("stats line = %q, want the model label", plain)
	}
	if width := common.VisualRows(plain, 40); width != 1 {
		t.Fatalf("stats line rows = %d, want 1", width)
	}
}

func TestFooterMarksStageModel(t *testing.T) {
	st := newStyles()
	footer := footerState{model: "gemini-4-neon-high", primary: "gemini-4-neon-medium", driver: agyDriverName}
	plain := stripped(footer.statsLine(false, 120, st))
	if !strings.Contains(plain, "stage (antigravity) gemini-4-neon-high") {
		t.Fatalf("stats line = %q, want the stage marker", plain)
	}
	same := footerState{model: "gemini-4-neon-medium", primary: "gemini-4-neon-medium", driver: agyDriverName}
	if plain := stripped(same.statsLine(false, 120, st)); strings.Contains(plain, "stage ") {
		t.Fatalf("primary stats line = %q, want no stage marker", plain)
	}
}

func TestFooterClipsStageMarker(t *testing.T) {
	st := newStyles()
	footer := footerState{model: "gemini-4-neon-high", primary: "gemini-4-neon-medium", driver: agyDriverName}
	plain := stripped(footer.statsLine(false, 20, st))
	if width := common.VisualRows(plain, 20); width != 1 {
		t.Fatalf("stats line rows = %d, want 1", width)
	}
}
