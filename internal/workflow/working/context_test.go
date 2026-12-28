package working_test

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/working"
)

const title = "Corrections"

func corrections(count int) []string {
	items := make([]string, 0, count)
	for i := range count {
		items = append(items, fmt.Sprintf("correction %02d %s", i, strings.Repeat("x", 80)))
	}
	return items
}

func note(label string, attempt int, second int64, text string) string {
	return working.Correction{At: time.Unix(second, 0), Label: label, Attempt: attempt, Text: text}.Note()
}

func steered(attempt int, second int64, text string) working.Correction {
	return working.Correction{At: time.Unix(second, 0), Attempt: attempt, Text: text}
}

func TestBudgetStaysFullWhenTheRemainingTokensAreUnknown(t *testing.T) {
	if got := working.Budget(4000, 0); got != 4000 {
		t.Fatalf("budget = %d, want the full 4000 bytes because nothing says the window is short", got)
	}
}

func TestBudgetStaysFullWhenTheRemainingTokensHoldIt(t *testing.T) {
	if got := working.Budget(4000, 1001); got != 4000 {
		t.Fatalf("budget = %d, want the full 4000 bytes because 1001 tokens hold more than that", got)
	}
}

func TestBudgetShrinksToTheBytesTheRemainingTokensHold(t *testing.T) {
	if got := working.Budget(4000, 999); got != 3996 {
		t.Fatalf("budget = %d, want the 3996 bytes that 999 tokens hold", got)
	}
}

func TestBudgetNeverShrinksBelowHalf(t *testing.T) {
	if got := working.Budget(4000, 1); got != 2000 {
		t.Fatalf("budget = %d, want half of 4000 bytes as the floor", got)
	}
}

func TestRenderIsEmptyWhenNoSectionHasItems(t *testing.T) {
	if got := working.Render("run-a", "Plan", []working.Section{{Title: title, Limit: 100}}); got != "" {
		t.Fatalf("render = %q, want nothing to inject for a run without records", got)
	}
}

func TestRenderShowsASectionWithinItsLimitWhole(t *testing.T) {
	got := working.Render("run-a", "Plan", []working.Section{{Title: title, Items: []string{"one", "two"}, Limit: 100}})
	if !strings.Contains(got, title+":\n- one\n- two\n"+working.Close) {
		t.Fatalf("render = %q, want both items in order and no note of a cut", got)
	}
}

func TestRenderKeepsTheNewestCorrectionsAndAPathToTheRest(t *testing.T) {
	spill.Use(spill.Dir(t.TempDir()))
	items := corrections(20)
	got := working.Render("run-a", "Plan", []working.Section{{Title: title, Items: items, Limit: 300, LatestFirst: true}})
	if !strings.HasSuffix(got, items[19]+"\n"+working.Close) || strings.Contains(got, items[0]) {
		t.Fatalf("render = %q, want the newest correction last and whole, and the oldest left out", got)
	}
	saved := regexp.MustCompile(`all of them: (.+)\]`).FindStringSubmatch(got)
	if saved == nil {
		t.Fatalf("render = %q, want a path to every correction", got)
	}
	all, err := os.ReadFile(saved[1])
	if err != nil || !strings.Contains(string(all), items[0]) {
		t.Fatalf("%s = %q (error %v), want the corrections that were left out", saved[1], all, err)
	}
}

func TestRenderNamesTheRecordACutSectionComesFrom(t *testing.T) {
	got := working.Render("run-a", "Plan", []working.Section{{Title: title, Items: corrections(20), Source: "/run/plan.md", Limit: 300}})
	if !strings.Contains(got, "of 20 shown whole; all of them: /run/plan.md]") {
		t.Fatalf("render = %q, want the cut to name the record to read", got)
	}
}

func TestCorrectionsMergeSavedNotesAndSteeringInTheOrderSaid(t *testing.T) {
	saved := note("Design", 0, 10, "keep the API") + note("revise Design", 1, 30, "add a test")
	got := working.Corrections(saved, []working.Correction{steered(0, 20, "use spaces"), steered(1, 40, "use tabs")})
	want := []string{"(Design) keep the API", "use spaces", "(revise Design, attempt 2) add a test", "(attempt 2) use tabs"}
	if !slices.Equal(got, want) {
		t.Fatalf("corrections = %q, want %q: oldest first whichever record holds them", got, want)
	}
}

func TestCorrectionsKeepARepeatedMessageWhereItWasSaidLast(t *testing.T) {
	saved := note("Plan", 0, 30, "use tabs")
	got := working.Corrections(saved, []working.Correction{steered(0, 10, "use tabs"), steered(0, 20, "use spaces")})
	if want := []string{"use spaces", "(Plan) use tabs"}; !slices.Equal(got, want) {
		t.Fatalf("corrections = %q, want %q", got, want)
	}
}

func TestCorrectionsPutNotesWithoutATimeFirst(t *testing.T) {
	got := working.Corrections("- (Plan) keep the API\n- and its tests\n- (Plan) use tabs\n", []working.Correction{steered(0, 10, "use spaces")})
	if want := []string{"(Plan) keep the API\n- and its tests", "(Plan) use tabs", "use spaces"}; !slices.Equal(got, want) {
		t.Fatalf("corrections = %q, want %q", got, want)
	}
}

func TestEntriesJoinsContinuationLinesAndDropsNone(t *testing.T) {
	if got, want := working.Entries("- first\n  more\n2. second\n- None."), []string{"first\n  more", "second"}; !slices.Equal(got, want) {
		t.Fatalf("entries = %q, want %q", got, want)
	}
}

func TestContextAllocatesUnusedRoomByPriorityAndProtectsCorrections(t *testing.T) {
	long := strings.Repeat("x", 4096)
	for _, test := range []struct {
		remaining     int
		first, second int
	}{
		{3200, 2400, 800},
		{1200, 800, 400},
		{2400, 1600, 800},
		{1600, 800, 800},
	} {
		sections := []working.Section{
			{Title: "noise", Limit: 1600},
			{Title: "checks", Limit: 800, Items: []string{long}},
			{Title: title, Limit: 800, Items: []string{long}},
		}
		working.Allocate(sections, test.remaining, title, "checks")
		if got := sections[2].Limit; got != test.first {
			t.Errorf("remaining %d: corrections got %d, want %d", test.remaining, got, test.first)
		}
		if got := sections[1].Limit; got != test.second {
			t.Errorf("remaining %d: checks got %d, want %d", test.remaining, got, test.second)
		}
	}
}
