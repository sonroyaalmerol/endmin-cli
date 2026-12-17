package core

import "testing"

func TestAMessageThatOnlyNamesAWorkflowSwitches(t *testing.T) {
	for _, text := range []string{"ops workflow", "switch to the ops workflow", "Use ops mode."} {
		if name, ok := workflowAsked(text); !ok || name != "ops" {
			t.Errorf("%q: %q %v", text, name, ok)
		}
	}
	for _, text := range []string{"deploy it with the ops workflow", "cooking workflow", "fix the workflow mode bug"} {
		if name, ok := workflowAsked(text); ok {
			t.Errorf("%q switched to %q", text, name)
		}
	}
}
