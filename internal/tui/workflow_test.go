package tui

import (
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/core"
)

func TestTheFooterAlwaysNamesTheWorkflow(t *testing.T) {
	m, _, _ := newTestApp(t)
	if view := stripped(m.View().Content); !strings.Contains(view, "◆ Coding") {
		t.Fatalf("idle view does not name the workflow:\n%s", view)
	}
	m = startTestRun(t, m)
	m = step(t, m, eventMsg{ev: core.Event{Type: eventStageUpdate, Data: stageUpdateData{Name: "research"}}})
	m = step(t, m, eventMsg{ev: core.Event{Type: eventWorkflowUpdate, Data: core.WorkflowInfo{Name: "ops", Title: "Ops"}}})
	view := stripped(m.View().Content)
	if !strings.Contains(view, "◆ Ops") || strings.Contains(view, "◆ Coding") {
		t.Fatalf("view after the switch:\n%s", view)
	}
	if m.stage != "" {
		t.Fatalf("stage %q of the coding run is still shown", m.stage)
	}
}

func TestPickingAWorkflowBeforeTheFirstMessage(t *testing.T) {
	m, backend, _ := newTestApp(t)
	m.ed.setValue("/switch-workflow")
	m = step(t, m, enterKey())
	if view := stripped(m.View().Content); !strings.Contains(view, "Coding (current)") || !strings.Contains(view, "Ops: Operating live systems") {
		t.Fatalf("picker:\n%s", view)
	}
	m = typeText(t, m, "2")
	if view := stripped(m.View().Content); !strings.Contains(view, "◆ Ops") {
		t.Fatalf("the footer does not show the pick:\n%s", view)
	}
	m.ed.setValue("check the disks")
	step(t, m, enterKey())
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if len(backend.startCalls) != 1 || backend.startCalls[0].WorkflowType != "ops" || !backend.startCalls[0].Interactive {
		t.Fatalf("started %+v, want an interactive ops session", backend.startCalls)
	}
}
