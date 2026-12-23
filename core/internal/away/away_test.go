package away

import (
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
)

func TestEndsWithQuestion(t *testing.T) {
	for text, want := range map[string]bool{"Done.": false, "Shall I?": true, "**Shall I?**\n": true, "Why? Because.": false, "": false} {
		if EndsWithQuestion(text) != want {
			t.Errorf("%q: want %v", text, want)
		}
	}
}

func TestTakeNudgeNeedsAToolSinceTheLastNudge(t *testing.T) {
	var s State
	s.Set(true, risk.High)
	if !s.TakeNudge() {
		t.Fatal("first nudge was refused")
	}
	if s.TakeNudge() {
		t.Fatal("a second nudge was allowed without a tool call since the last one")
	}
	s.ToolRan()
	if !s.TakeNudge() {
		t.Fatal("a nudge was refused after a tool ran")
	}
	if s.TakeNudge() {
		t.Fatal("a nudge was allowed again without another tool call")
	}
	s.Set(false, risk.High)
	s.Set(true, risk.High)
	if !s.TakeNudge() {
		t.Fatal("a new absence refused the first nudge")
	}
	s.Set(false, risk.High)
	if s.TakeNudge() {
		t.Fatal("a nudge was allowed while the user is present")
	}
}

func TestMissedIsReportedOnce(t *testing.T) {
	var s State
	s.Set(true, risk.High)
	first := s.Missed("db_password: needs a secret")
	second := s.Missed("db_password: needs a secret")
	if !first || second {
		t.Fatalf("Missed = %v then %v, want true then false for the same item", first, second)
	}
	back := s.Set(false, risk.High)
	if got := strings.Count(Report(back.Decided, back.Missed, back.Hidden, "secrets"), "db_password"); got != 1 {
		t.Fatalf("report mentions the missed item %d times, want 1", got)
	}
}
