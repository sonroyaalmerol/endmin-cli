package views

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/a-h/templ"
)

func TestModeSelectOptionsMarkCurrentMode(t *testing.T) {
	for _, mode := range []string{"steer", "followUp"} {
		options := ModeSelectOptions(Composer{Mode: mode})
		for _, option := range options {
			if option.Selected != (option.Value == mode) {
				t.Fatalf("mode %q selected %q = %v", mode, option.Value, option.Selected)
			}
		}
	}
	options := ModeSelectOptions(Composer{})
	if len(options) != 2 || !options[0].Selected || options[0].Value != "steer" {
		t.Fatalf("default mode options = %+v", options)
	}
}

func TestToolKindLabelFallsBackToToolName(t *testing.T) {
	if got := ToolKindLabel("read", "read_file", "Read file"); got != "read" {
		t.Fatalf("label = %q", got)
	}
	if got := ToolKindLabel("other", "discover_worker", "Discover"); got != "discover_worker" {
		t.Fatalf("label = %q", got)
	}
	if got := ToolKindLabel("", "", "Discover"); got != "Discover" {
		t.Fatalf("label = %q", got)
	}
}

func TestStatusViewStateHelpers(t *testing.T) {
	running := StatusView{Status: "running"}
	if !running.Live() || !running.IsRunning() || !running.CanAbort() {
		t.Fatalf("running helpers = live %v running %v abort %v", running.Live(), running.IsRunning(), running.CanAbort())
	}
	waiting := StatusView{Status: "running", Pending: 1}
	if !waiting.Live() || waiting.IsRunning() || !waiting.CanAbort() {
		t.Fatalf("waiting helpers = live %v running %v abort %v", waiting.Live(), waiting.IsRunning(), waiting.CanAbort())
	}
	idle := StatusView{Status: "idle"}
	if !idle.Live() || idle.CanAbort() {
		t.Fatalf("idle helpers = live %v abort %v", idle.Live(), idle.CanAbort())
	}
	ended := StatusView{Status: "closed", EndedOK: true}
	if ended.Live() || ended.CanAbort() {
		t.Fatalf("ended helpers = live %v abort %v", ended.Live(), ended.CanAbort())
	}
}

func renderToString(t *testing.T, component templ.Component) string {
	t.Helper()
	var buf bytes.Buffer
	if err := component.Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	return buf.String()
}

func TestRunStateRendersTheSameEverywhere(t *testing.T) {
	cases := []StatusView{
		{Status: "running", Pending: 0},
		{Status: "running", Pending: 2},
		{Status: "idle"},
		{Status: "closed", EndedOK: true},
		{Status: "failed", EndedOK: true},
	}
	for _, status := range cases {
		state := status.State()
		chrome := Chrome{RunID: "run-1", Task: "task", Status: status}
		runs := []RunLink{{ID: "run-1", Task: "task", Status: state.Key, Ended: status.Ended, Anchor: "run-1"}}
		components := map[string]templ.Component{
			"run-status": RunStatus(status, "run-1"),
			"header":     ConversationHeader(chrome),
			"overview":   Overview(chrome),
			"sidebar":    ConversationList(runs, "run-1"),
		}
		for name, component := range components {
			html := renderToString(t, component)
			if !strings.Contains(html, state.Label) {
				t.Fatalf("%s for %s missing label %q: %s", name, state.Key, state.Label, html)
			}
			if !strings.Contains(html, state.DotClass) {
				t.Fatalf("%s for %s missing dot class %q: %s", name, state.Key, state.DotClass, html)
			}
		}
	}
}
