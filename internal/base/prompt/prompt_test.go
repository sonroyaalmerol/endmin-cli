package prompt

import (
	"strings"
	"testing"
)

func TestRenderNamesRegisteredFacts(t *testing.T) {
	Tools("probe_tool")
	Value("ProbeCap", 3)
	got, err := New("probe", `Call {{tool "probe_tool"}} at most {{.ProbeCap}} times.`).Render()
	if err != nil {
		t.Fatal(err)
	}
	if got != "Call `probe_tool` at most 3 times." {
		t.Fatalf("rendered %q", got)
	}
}

func TestRenderRefusesWhatNobodyRegistered(t *testing.T) {
	for _, text := range []string{`{{tool "gone_tool"}}`, `{{.NoSuchValue}}`} {
		if _, err := New("probe", text).Render(); err == nil {
			t.Errorf("%s rendered", text)
		}
	}
}

func TestCheckRefusesFactsWrittenByHand(t *testing.T) {
	Tools("probe_tool", "read")
	for text, want := range map[string]string{
		"Call probe_tool first.":      "probe_tool",
		"Read with `read` first.":     "{{tool \"read\"}}",
		"At most 8 passes.":           `"8"`,
		"After two recovery passes.":  `"two"`,
		"Up to sixteen KiB, or 16KiB": `"16KiB"`,
	} {
		problems := New("probe", text).Check()
		if !strings.Contains(strings.Join(problems, "\n"), want) {
			t.Errorf("Check(%q) = %v, want it to name %s", text, problems, want)
		}
	}
}

func TestCheckLeavesNamedFactsAndProse(t *testing.T) {
	text := "1. Call {{tool \"probe_tool\"}} up to {{.ProbeCap}} times.\n2. Edit `known_hosts` as {{lit \"known_hosts\"}}, one step at a time."
	if problems := New("probe", strings.ReplaceAll(text, "`known_hosts`", "")).Check(); len(problems) > 0 {
		t.Fatalf("Check = %v", problems)
	}
}
