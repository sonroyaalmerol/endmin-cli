package tui

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

var updateGolden = flag.Bool("update", false, "rewrite golden files")

var goldenWidths = []int{120, 60, 40}

type goldenSize struct {
	W int
	H int
}

var goldenSizes = []goldenSize{{W: 120, H: 40}, {W: 60, H: 30}, {W: 40, H: 20}}

func goldenSizeName(base string, size goldenSize) string {
	return fmt.Sprintf("%s-%dx%d", base, size.W, size.H)
}

func fixedNow() time.Time {
	return time.Unix(1700000000, 0).UTC()
}

func goldenName(base string, width int) string {
	return fmt.Sprintf("%s-%d", base, width)
}

func checkGolden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", "golden", name+".golden")
	if *updateGolden {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatalf("write golden: %v", err)
		}
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s: %v (run with -update to create)", name, err)
	}
	want := string(raw)
	if got == want {
		return
	}
	gotLines := strings.Split(got, "\n")
	wantLines := strings.Split(want, "\n")
	for i := 0; i < len(gotLines) || i < len(wantLines); i++ {
		var gotLine, wantLine string
		if i < len(gotLines) {
			gotLine = gotLines[i]
		}
		if i < len(wantLines) {
			wantLine = wantLines[i]
		}
		if gotLine != wantLine {
			t.Fatalf("golden %s differs at line %d\n got: %q\nwant: %q", name, i+1, gotLine, wantLine)
		}
	}
	t.Fatalf("golden %s differs", name)
}

func newGoldenTranscript(width int) *testChat {
	tr := newTestTranscript()
	tr.setSize(width)
	tr.setOptions(renderOpts{now: fixedNow()})
	return tr
}

func goldenToolStart(at time.Time, call acp.ToolCallUpdate) core.Event {
	return core.Event{Type: eventToolCall, Time: at, Data: call}
}

func goldenToolUpdate(at time.Time, call acp.ToolCallUpdate) core.Event {
	return core.Event{Type: eventToolCallUpdate, Time: at, Data: call}
}

func goldenToolContent(lines int) []acp.ToolCallContent {
	body := make([]string, 0, lines)
	for i := 1; i <= lines; i++ {
		body = append(body, fmt.Sprintf("tool output line %02d with a little extra detail", i))
	}
	block := acp.TextBlock(strings.Join(body, "\n"))
	return []acp.ToolCallContent{{Type: "content", Content: &block}}
}

func TestGoldenLiveAssistant(t *testing.T) {
	for _, width := range goldenWidths {
		t.Run(goldenName("live-assistant", width), func(t *testing.T) {
			tr := newGoldenTranscript(width)
			tr.apply(messageChunk("The quick brown fox audits the repository and writes down what it finds. It keeps a careful record of every file and every symbol so the operator can follow along."))
			tr.tick()
			checkGolden(t, goldenName("live-assistant", width), tr.render())
		})
	}
}

func TestGoldenLiveThinking(t *testing.T) {
	for _, width := range goldenWidths {
		t.Run(goldenName("live-thinking", width), func(t *testing.T) {
			tr := newGoldenTranscript(width)
			tr.apply(thoughtChunk(strings.Repeat("THINK-ALPHA reasoning about the repository layout in detail. ", 4)))
			tr.tick()
			checkGolden(t, goldenName("live-thinking", width), tr.render())
		})
	}
}

func TestGoldenLiveThinkingHidden(t *testing.T) {
	for _, width := range goldenWidths {
		t.Run(goldenName("live-thinking-hidden", width), func(t *testing.T) {
			tr := newGoldenTranscript(width)
			tr.setOptions(renderOpts{hideThinking: true, now: fixedNow()})
			tr.apply(thoughtChunk(strings.Repeat("THINK-ALPHA reasoning about the repository layout in detail. ", 4)))
			tr.tick()
			checkGolden(t, goldenName("live-thinking-hidden", width), tr.render())
		})
	}
}

func TestGoldenLiveTail(t *testing.T) {
	for _, width := range goldenWidths {
		t.Run(goldenName("live-tail", width), func(t *testing.T) {
			tr := newGoldenTranscript(width)
			var builder strings.Builder
			builder.WriteString("# First paragraph\n\n")
			for builder.Len() <= 8*1024+1024 {
				builder.WriteString("body text that pads the assistant message out.\n\n")
			}
			tr.apply(messageChunk(builder.String()))
			tr.revealAll()
			checkGolden(t, goldenName("live-tail", width), tr.render())
		})
	}
}

func TestGoldenToolRunning(t *testing.T) {
	for _, width := range goldenWidths {
		t.Run(goldenName("tool-running", width), func(t *testing.T) {
			tr := newGoldenTranscript(width)
			tr.apply(goldenToolStart(fixedNow(), acp.ToolCallUpdate{
				ToolCallID: "tc-1",
				Title:      "Run mcp_workflow_workflow_read",
				Status:     acp.ToolStatusInProgress,
				RawInput:   json.RawMessage(`{"path":"README.md"}`),
			}))
			checkGolden(t, goldenName("tool-running", width), tr.render())
		})
	}
}

func TestGoldenToolDone(t *testing.T) {
	for _, width := range goldenWidths {
		t.Run(goldenName("tool-done", width), func(t *testing.T) {
			tr := newGoldenTranscript(width)
			start := fixedNow()
			tr.apply(goldenToolStart(start, acp.ToolCallUpdate{
				ToolCallID: "tc-1",
				Title:      "Run mcp_workflow_workflow_read",
				Status:     acp.ToolStatusInProgress,
				RawInput:   json.RawMessage(`{"path":"README.md"}`),
			}))
			tr.apply(goldenToolUpdate(start.Add(3400*time.Millisecond), acp.ToolCallUpdate{
				ToolCallID: "tc-1",
				Status:     acp.ToolStatusCompleted,
				Content:    goldenToolContent(8),
			}))
			checkGolden(t, goldenName("tool-done", width), tr.render())
		})
	}
}

func TestGoldenToolFailed(t *testing.T) {
	for _, width := range goldenWidths {
		t.Run(goldenName("tool-failed", width), func(t *testing.T) {
			tr := newGoldenTranscript(width)
			tr.apply(goldenToolStart(fixedNow(), acp.ToolCallUpdate{
				ToolCallID: "tc-2",
				Title:      "Run mcp_workflow_workflow_read",
				Status:     acp.ToolStatusFailed,
				RawInput:   json.RawMessage(`{"path":"missing.md"}`),
				Content:    goldenToolContent(2),
			}))
			checkGolden(t, goldenName("tool-failed", width), tr.render())
		})
	}
}

func TestGoldenToolExpanded(t *testing.T) {
	for _, width := range goldenWidths {
		t.Run(goldenName("tool-expanded", width), func(t *testing.T) {
			tr := newGoldenTranscript(width)
			tr.setOptions(renderOpts{expandTools: true, now: fixedNow()})
			start := fixedNow()
			tr.apply(goldenToolStart(start, acp.ToolCallUpdate{
				ToolCallID: "tc-1",
				Title:      "Run mcp_workflow_workflow_read",
				Status:     acp.ToolStatusInProgress,
				RawInput:   json.RawMessage(`{"path":"README.md"}`),
			}))
			tr.apply(goldenToolUpdate(start.Add(1200*time.Millisecond), acp.ToolCallUpdate{
				ToolCallID: "tc-1",
				Status:     acp.ToolStatusCompleted,
				Content:    goldenToolContent(8),
			}))
			checkGolden(t, goldenName("tool-expanded", width), tr.render())
		})
	}
}

func TestGoldenToolMerge(t *testing.T) {
	for _, width := range goldenWidths {
		t.Run(goldenName("tool-merge", width), func(t *testing.T) {
			tr := newGoldenTranscript(width)
			start := fixedNow()
			tr.apply(goldenToolStart(start, acp.ToolCallUpdate{
				Title:    "Run mcp_workflow_workflow_read",
				Status:   acp.ToolStatusPending,
				RawInput: json.RawMessage(`{"path":"README.md"}`),
			}))
			tr.apply(goldenToolUpdate(start.Add(2500*time.Millisecond), acp.ToolCallUpdate{
				ToolCallID: "tc-9",
				Status:     acp.ToolStatusCompleted,
				Content:    goldenToolContent(2),
			}))
			checkGolden(t, goldenName("tool-merge", width), tr.render())
		})
	}
}

func TestGoldenNotice(t *testing.T) {
	for _, width := range goldenWidths {
		t.Run(goldenName("notice", width), func(t *testing.T) {
			tr := newGoldenTranscript(width)
			tr.pushNotice("warning", "operator guidance needed before the workflow continues because the stage needs a handoff")
			checkGolden(t, goldenName("notice", width), tr.render())
		})
	}
}

func TestGoldenBanner(t *testing.T) {
	for _, width := range goldenWidths {
		t.Run(goldenName("banner", width), func(t *testing.T) {
			tr := newGoldenTranscript(width)
			tr.setModelContext("test/one", "test/one")
			tr.pushBanner("research")
			checkGolden(t, goldenName("banner", width), tr.render())
		})
	}
}

func TestGoldenBannerModel(t *testing.T) {
	for _, width := range goldenWidths {
		t.Run(goldenName("banner-model", width), func(t *testing.T) {
			tr := newGoldenTranscript(width)
			tr.setModelContext("antigravity/gemini-4-neon-high", "antigravity/gemini-4-neon-medium")
			tr.pushBanner("research")
			checkGolden(t, goldenName("banner-model", width), tr.render())
		})
	}
}

func TestGoldenModelLabelAcrossCommit(t *testing.T) {
	for _, width := range goldenWidths {
		t.Run(goldenName("model-label", width), func(t *testing.T) {
			tr := newGoldenTranscript(width)
			tr.setModelContext("antigravity/gemini-4-neon-high", "antigravity/gemini-4-neon-medium")
			tr.apply(thoughtChunk("THINK-ALPHA reasoning about the repository layout in detail."))
			tr.revealAll()
			tr.apply(messageChunk("The stage answer arrives here."))
			tr.revealAll()
			tr.finishTurn()
			first, ok := tr.commitPrefix()
			if !ok {
				t.Fatal("expected the first commit")
			}
			tr.apply(messageChunk("A second answer in the same model group."))
			tr.revealAll()
			tr.finishTurn()
			second, ok := tr.commitPrefix()
			if !ok {
				t.Fatal("expected the second commit")
			}
			if strings.Count(first, "◆") != 1 {
				t.Fatalf("first commit labels = %d, want 1", strings.Count(first, "◆"))
			}
			if strings.Contains(second, "◆") {
				t.Fatalf("second commit repeated the label: %q", second)
			}
			checkGolden(t, goldenName("model-label", width), first+"\n"+second)
		})
	}
}

func TestGoldenRuleWorking(t *testing.T) {
	for _, width := range goldenWidths {
		t.Run(goldenName("rule-working", width), func(t *testing.T) {
			m, _, _ := newTestApp(t)
			m.resize(width)
			m.now = func() time.Time { return fixedNow() }
			m.workStart = fixedNow().Add(-5 * time.Second)
			m.startPend = true
			m.run = newFakeRun()
			checkGolden(t, goldenName("rule-working", width), m.rule())
		})
	}
}

func TestGoldenRuleIdle(t *testing.T) {
	for _, width := range goldenWidths {
		t.Run(goldenName("rule-idle", width), func(t *testing.T) {
			m, _, _ := newTestApp(t)
			m.resize(width)
			m.now = func() time.Time { return fixedNow() }
			checkGolden(t, goldenName("rule-idle", width), m.rule())
		})
	}
}

func TestGoldenFooterAPI(t *testing.T) {
	for _, width := range goldenWidths {
		t.Run(goldenName("footer-api", width), func(t *testing.T) {
			footer := footerState{
				cwd:     "/home/tester/project",
				home:    "/home/tester",
				branch:  "main",
				model:   "deepseek/deepseek-chat",
				effort:  "medium",
				usage:   &usageData{Used: 42000, Size: 128000, Meta: &usageMetaData{PromptTokens: 12345, CompletionTokens: 6789}},
				primary: "deepseek/deepseek-chat",
			}
			checkGolden(t, goldenName("footer-api", width), footer.render(testLayout(width, 40), newStyles()))
		})
	}
}

func TestGoldenFooterAgy(t *testing.T) {
	for _, width := range goldenWidths {
		t.Run(goldenName("footer-agy", width), func(t *testing.T) {
			footer := footerState{
				cwd:     "/home/tester/project",
				home:    "/home/tester",
				branch:  "main",
				model:   "antigravity/gemini-4-neon-medium",
				primary: "antigravity/gemini-4-neon-medium",
			}
			checkGolden(t, goldenName("footer-agy", width), footer.render(testLayout(width, 40), newStyles()))
		})
	}
}

func TestGoldenFooterStage(t *testing.T) {
	for _, width := range goldenWidths {
		t.Run(goldenName("footer-stage", width), func(t *testing.T) {
			footer := footerState{
				cwd:     "/home/tester/project",
				home:    "/home/tester",
				branch:  "main",
				model:   "antigravity/gemini-4-neon-high",
				primary: "antigravity/gemini-4-neon-medium",
				effort:  "high",
				usage:   &usageData{Used: 100, Size: 1000},
			}
			checkGolden(t, goldenName("footer-stage", width), footer.render(testLayout(width, 40), newStyles()))
		})
	}
}

func TestGoldenFooterRun(t *testing.T) {
	for _, width := range goldenWidths {
		t.Run(goldenName("footer-run", width), func(t *testing.T) {
			footer := footerState{
				cwd:      "/home/tester/project",
				home:     "/home/tester",
				branch:   "main",
				stage:    "research",
				model:    "deepseek/deepseek-chat",
				effort:   "medium",
				statuses: map[string]string{"run": "Endmin run-1234: Research"},
			}
			checkGolden(t, goldenName("footer-run", width), footer.render(testLayout(width, 40), newStyles()))
		})
	}
}

func TestGoldenModelSelector(t *testing.T) {
	for _, size := range goldenSizes {
		t.Run(goldenSizeName("model-selector", size), func(t *testing.T) {
			m, _, _ := newTestApp(t)
			m.resize(size.W)
			m.height = size.H
			m.relayout()
			m.now = func() time.Time { return fixedNow() }
			m.models = []core.Model{{ID: "test/one", Name: "One"}, {ID: "test/two", Name: "Two"}}
			m.openModelSelector()
			checkGolden(t, goldenSizeName("model-selector", size), m.content())
		})
	}
}

func TestGoldenAskDialog(t *testing.T) {
	for _, size := range goldenSizes {
		t.Run(goldenSizeName("ask-dialog", size), func(t *testing.T) {
			m, _, _ := newTestApp(t)
			m.resize(size.W)
			m.height = size.H
			m.relayout()
			m.now = func() time.Time { return fixedNow() }
			m.ask("Branch name", false, "feature/refactor", func(string) tea.Cmd { return nil })
			checkGolden(t, goldenSizeName("ask-dialog", size), m.content())
		})
	}
}

func busyApp(t *testing.T, size goldenSize) Model {
	t.Helper()
	m, _, _ := newTestApp(t)
	m.resize(size.W)
	m.height = size.H
	m.relayout()
	m.now = func() time.Time { return fixedNow() }
	m.startPend = true
	m.activeRun = true
	m.workStart = fixedNow().Add(-3 * time.Second)
	m.run = newFakeRun()
	applyEvent(m.tr, messageChunk("Streaming the answer while the frame stays pinned to the bottom."))
	m.tr.RevealAll()
	return m
}

func TestGoldenViewIdle(t *testing.T) {
	for _, size := range goldenSizes {
		t.Run(goldenSizeName("view-idle", size), func(t *testing.T) {
			m, _, _ := newTestApp(t)
			m.resize(size.W)
			m.height = size.H
			m.relayout()
			m.now = func() time.Time { return fixedNow() }
			checkGolden(t, goldenSizeName("view-idle", size), m.View().Content)
		})
	}
}

func TestGoldenViewBusy(t *testing.T) {
	for _, size := range goldenSizes {
		t.Run(goldenSizeName("view-busy", size), func(t *testing.T) {
			m := busyApp(t, size)
			checkGolden(t, goldenSizeName("view-busy", size), m.View().Content)
		})
	}
}

func TestGoldenJournalFixture(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "journal-v1.jsonl"))
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
	for _, width := range goldenWidths {
		t.Run(goldenName("journal", width), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "journal-v1.jsonl")
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatalf("write fixture: %v", err)
			}
			m, _, _ := newPersistApp(t, Options{Sessions: &settings.SessionStore{Dir: t.TempDir()}})
			m.resize(width)
			m.now = func() time.Time { return fixedNow() }
			m.resumeFrom(path)
			if m.journal == nil {
				t.Fatal("resume did not reopen the journal")
			}
			items := m.ui.tr.Items()
			if len(items) > 0 && itemKind(items[0]) == kindHeader {
				items = items[1:]
			}
			body := m.ui.tr.RenderItems(items, width)
			if body == "" {
				t.Fatal("resume did not restore the scrollback")
			}
			checkGolden(t, goldenName("journal", width), body)
		})
	}
}

func TestGoldenToolDiff(t *testing.T) {
	diff := "--- /home/tester/project/retry.go\n+++ /home/tester/project/retry.go\n@@ -12,4 +12,5 @@\n \tif ctx.Err() != nil {\n-\t\treturn err\n+\t\t// stop retrying\n+\t\treturn ctx.Err()\n \t}\n@@ -40,2 +41,2 @@\n-\tconst limit = 3\n+\tconst limit = 5\n \treturn nil\nreplaced 1 occurrence(s)"
	raw, _ := json.Marshal(diff)
	for _, width := range goldenWidths {
		t.Run(goldenName("tool-diff", width), func(t *testing.T) {
			tr := newGoldenTranscript(width)
			start := fixedNow()
			tr.apply(goldenToolStart(start, acp.ToolCallUpdate{
				ToolCallID: "tc-1",
				Title:      "edit_file",
				Status:     acp.ToolStatusInProgress,
				RawInput:   json.RawMessage(`{"path":"retry.go"}`),
			}))
			tr.apply(goldenToolUpdate(start.Add(time.Second), acp.ToolCallUpdate{
				ToolCallID: "tc-1",
				Status:     acp.ToolStatusCompleted,
				RawOutput:  raw,
			}))
			checkGolden(t, goldenName("tool-diff", width), tr.render())
		})
	}
}

func TestGoldenWorker(t *testing.T) {
	steps := []coding.WorkerActivity{
		{LoopEvent: llm.LoopEvent{Kind: llm.LoopThinking, Text: "Find where the retry loop checks the context."}},
		{LoopEvent: llm.LoopEvent{Kind: llm.LoopToolStart, ID: "1", Name: "scout_read", Text: `{"path":"retry.go"}`}},
		{LoopEvent: llm.LoopEvent{Kind: llm.LoopToolResult, ID: "1", Text: "package retry\n\nfunc Do(ctx context.Context) error {\n\treturn nil\n}"}},
		{LoopEvent: llm.LoopEvent{Kind: llm.LoopText, Text: "The loop never checks **ctx**."}},
		{LoopEvent: llm.LoopEvent{Kind: llm.LoopToolStart, ID: "2", Name: "scout_search", Text: `{"query":"ctx.Err"}`}},
	}
	for _, done := range []bool{false, true} {
		name := map[bool]string{false: "worker-live", true: "worker-done"}[done]
		for _, width := range goldenWidths {
			t.Run(goldenName(name, width), func(t *testing.T) {
				tr := newGoldenTranscript(width)
				at := fixedNow()
				events := slices.Clone(steps)
				if done {
					events = append(events, coding.WorkerActivity{Done: true, Summary: "failed: out of turns", LoopEvent: llm.LoopEvent{Failed: true}})
				}
				for _, step := range events {
					step.Worker, step.Label = "scout-1", "Scout glm-5.3"
					at = at.Add(time.Second)
					tr.apply(core.Event{Type: eventWorkerActivity, Time: at, Data: step})
				}
				checkGolden(t, goldenName(name, width), tr.render())
			})
		}
	}
}
