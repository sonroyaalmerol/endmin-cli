package prompt

import (
	"encoding/json"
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
		"Open it with the Read tool.": "\"Read tool\"",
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

func TestWithFillsTheKeysOfOneUse(t *testing.T) {
	source := New("probe-with", "Up to {{.Limit}} risk; call {{tool \"probe_tool\"}}.", "Limit")
	Tools("probe_tool")
	if got := source.With(map[string]any{"Limit": "high"}).String(); got != "Up to high risk; call `probe_tool`." {
		t.Fatalf("With = %q", got)
	}
	if _, err := source.Render(); err != nil {
		t.Fatalf("a source with keys must render for the checks: %v", err)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("Text of a source with keys must panic")
		}
	}()
	_ = source.Text()
}

func TestContentPassesOnWhatTheHarnessDidNotWrite(t *testing.T) {
	text := Join(New("probe-head", "Remembered:").Text(), Content("use 8 spaces in my_file"), Text{})
	if got := text.String(); got != "Remembered:\n\nuse 8 spaces in my_file" {
		t.Fatalf("Join = %q", got)
	}
	if !Content("  ").Empty() || text.Empty() {
		t.Fatal("Empty is wrong")
	}
}

func TestToolsAreTheToolsASourceNames(t *testing.T) {
	Tools("probe_tool", "read")
	source := New("probe-tools", "Use {{tool \"read\"}}, then {{tool \"probe_tool\"}}, then {{tool \"read\"}} again; the read tool in prose is not one.")
	if got := source.Tools(); strings.Join(got, ",") != "read,probe_tool" {
		t.Fatalf("Tools = %v", got)
	}
}

func TestArgNamesAnArgumentOfARegisteredTool(t *testing.T) {
	Tools("probe_tool")
	source := New("probe-args", `Call {{tool "probe_tool"}} with {{arg "probe_tool" "scope" "all"}} and {{arg "probe_tool" "deep" true}}, or {{arg "probe_tool" "focus"}}; {{val "probe_tool" "scope" "all"}} is one.`)
	got, err := source.Render()
	if err != nil {
		t.Fatal(err)
	}
	if got != "Call `probe_tool` with `scope: \"all\"` and `deep: true`, or `focus`; `all` is one." {
		t.Fatalf("rendered %q", got)
	}
	want := []Arg{{"probe_tool", "scope", json.RawMessage(`"all"`)}, {"probe_tool", "deep", json.RawMessage(`true`)}, {"probe_tool", "focus", nil}, {"probe_tool", "scope", json.RawMessage(`"all"`)}}
	args := source.Args()
	if len(args) != len(want) {
		t.Fatalf("Args = %v", args)
	}
	for i := range want {
		if args[i].Tool != want[i].Tool || args[i].Name != want[i].Name || string(args[i].Value) != string(want[i].Value) {
			t.Errorf("Args[%d] = %+v, want %+v", i, args[i], want[i])
		}
	}
	if _, err := New("probe-args-gone", `{{arg "gone_tool" "scope"}}`).Render(); err == nil {
		t.Error("an argument of an unregistered tool rendered")
	}
}
