package lease

import (
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

func TestASpecIsCheckedBeforeAnythingRuns(t *testing.T) {
	good := Spec{What: "postgres for the tests", Start: "docker run -d --name pg postgres", Stop: "docker rm -f pg"}
	must.OK(t, good.Check())
	for name, bad := range map[string]Spec{
		"no what": {Start: "a", Stop: "b"},
		"no stop": {What: "x", Start: "a"},
		"same":    {What: "x", Start: "a", Stop: "a"},
		"kind":    {What: "x", Start: "a", Stop: "b", Until: []Condition{{Kind: "never"}}},
		"run":     {What: "x", Start: "a", Stop: "b", Until: []Condition{{Kind: RunEnds}}},
		"minutes": {What: "x", Start: "a", Stop: "b", Until: []Condition{{Kind: After}}},
	} {
		if bad.Check() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// self and caller become runs; a condition on home, which ends no run,
// holds when the conversation closes; no condition ends with the run the
// lease is for.
func TestResolveNamesTheRuns(t *testing.T) {
	spec := Spec{What: "x", Start: "a", Stop: "b"}
	if got := spec.Resolve("ops-1", "coding-1", true); got.Until[0] != (Condition{Kind: RunEnds, Run: "coding-1"}) || got.Target != "local" {
		t.Fatalf("called, no condition: %+v", got)
	}
	if got := spec.Resolve("coding-1", "", false); got.Until[0] != (Condition{Kind: RunEnds, Run: "coding-1"}) {
		t.Fatalf("not called, no condition: %+v", got.Until)
	}
	spec.StopWhen = "once the tests pass"
	spec.Until = []Condition{{Kind: After, Minutes: 30}}
	if got := spec.Resolve("ops-1", "coding-1", true); len(got.Until) != 2 || got.Until[1] != (Condition{Kind: RunEnds, Run: "coding-1"}) {
		t.Fatalf("stop_when without a fallback on the holder's run: %+v", got.Until)
	}
	spec.StopWhen = ""
	spec.Until = []Condition{{Kind: RunEnds, Run: Caller}, {Kind: After, Minutes: 30}}
	if got := spec.Resolve("ops-1", "", false); got.Until[0].Kind != ConversationCloses || got.Until[1].Minutes != 30 {
		t.Fatalf("caller home: %+v", got.Until)
	}
}

func TestEventsEndTheLeasesTheyMatch(t *testing.T) {
	start := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	l := Lease{Started: start, Spec: Spec{Until: []Condition{{Kind: RunEnds, Run: "coding-1"}, {Kind: After, Minutes: 60}}}}
	for name, tc := range map[string]struct {
		ev   Event
		ends bool
	}{
		"its run":     {Event{Kind: RunEnds, Run: "coding-1"}, true},
		"another run": {Event{Kind: RunEnds, Run: "ops-1"}, false},
		"home":        {Event{Kind: Home}, false},
		"too early":   {Event{Kind: After, Now: start.Add(59 * time.Minute)}, false},
		"time is up":  {Event{Kind: After, Now: start.Add(time.Hour)}, true},
	} {
		if _, ends := l.EndsOn(tc.ev); ends != tc.ends {
			t.Errorf("%s: ends = %v", name, ends)
		}
	}
	if at, ok := l.Deadline(); !ok || !at.Equal(start.Add(time.Hour)) {
		t.Fatalf("deadline = %v, %v", at, ok)
	}
	if !l.Holds("coding-1") || l.Holds("ops-1") || !strings.Contains(l.Ends(), "60 minutes") {
		t.Fatalf("holds or ends: %s", l.Ends())
	}
}
