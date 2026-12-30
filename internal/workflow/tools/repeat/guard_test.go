package repeat

import (
	"strings"
	"testing"
)

var failedTest = observed{tool: "bash", args: `{"command":"go test ./x/..."}`, result: "FAIL: error x", failed: true}

func TestTheThirdIdenticalFailureIsCalledOut(t *testing.T) {
	g := new(Guard)
	for i := 1; i < repeatedFailures; i++ {
		if notes := observe(g, "s", failedTest); len(notes) != 0 {
			t.Fatalf("failure %d returned %q, want no note before the third", i, notes)
		}
	}
	if notes := observe(g, "s", failedTest); len(notes) != 1 || !strings.Contains(notes[0], "3 times") {
		t.Fatalf("third failure returned %q, want one note saying the call failed 3 times", notes)
	}
}

func TestASuccessOrAnotherFailureStartsTheCountOver(t *testing.T) {
	fixed, other := failedTest, failedTest
	fixed.result, fixed.failed = "ok", false
	other.result = "error: no space left"
	for name, between := range map[string]observed{"success": fixed, "other error": other} {
		t.Run(name, func(t *testing.T) {
			g := new(Guard)
			for _, call := range []observed{failedTest, failedTest, between, failedTest} {
				if notes := observe(g, "s", call); len(notes) != 0 {
					t.Fatalf("%+v returned %q, want no note", call, notes)
				}
			}
		})
	}
}

func TestASecretIsNeverRepeatedInANote(t *testing.T) {
	token := "ghp" + "_" + "aB3dE5fG7hJ9kL1mN3pQ5rS7tU9vW1xY3z45"
	inError, inCommand := failedTest, failedTest
	inError.result = "error: auth with " + token + " failed"
	inCommand.args = `{"command":"curl -H 'Authorization: Bearer ` + token + `' https://x"}`
	for name, call := range map[string]observed{"error": inError, "command": inCommand} {
		t.Run(name, func(t *testing.T) {
			g := new(Guard)
			for range repeatedFailures {
				if notes := observe(g, "s", call); len(notes) != 0 {
					t.Fatalf("returned %q, want no note", notes)
				}
			}
		})
	}
}

func TestAForgottenSessionStartsOver(t *testing.T) {
	g := new(Guard)
	observe(g, "s", absentGrep)
	g.Forget("s")
	if notes := observe(g, "s", absentGrep); len(notes) != 0 {
		t.Fatalf("returned %q, want no note after the session was forgotten", notes)
	}
}

func TestANilGuardWarnsOfNothing(t *testing.T) {
	var g *Guard
	if notes := observe(g, "s", failedTest); notes != nil {
		t.Fatalf("returned %q, want nothing", notes)
	}
	g.Forget("s")
}
