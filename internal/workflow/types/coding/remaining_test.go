package coding

import "testing"

func TestRemainingValueListsTheRemainingRisksOfTheReport(t *testing.T) {
	report := "## Changes\nnone\n\n## Remaining risks\n- the push needs approval\n- retry the cache\n\n## Commits\n- x\n"
	got := string(remainingValue(report))
	if got != `{"remaining":["the push needs approval","retry the cache"]}` {
		t.Fatalf("remainingValue = %s; want the two risks as a list, the next section left out", got)
	}
}

func TestRemainingValueIsEmptyWhenTheReportSaysNone(t *testing.T) {
	got := string(remainingValue("## Remaining risks\nNone.\n"))
	if got != `{"remaining":[]}` {
		t.Fatalf("remainingValue = %s; want an empty list for a report that says none", got)
	}
}

func TestRemainingValueReadsNumberedAndStarredItems(t *testing.T) {
	report := "## Remaining risks\n1. the push needs approval\n* retry the cache\n+ rotate the key\n"
	got := string(remainingValue(report))
	if got != `{"remaining":["the push needs approval","retry the cache","rotate the key"]}` {
		t.Fatalf("remainingValue = %s; want numbered, starred and plus items as separate entries", got)
	}
}

func TestRemainingValueJoinsWrappedLinesIntoTheItemBeforeThem(t *testing.T) {
	report := "## Remaining risks\n- the push needs approval\n  from the release owner\n- retry the cache\n"
	got := string(remainingValue(report))
	if got != `{"remaining":["the push needs approval\nfrom the release owner","retry the cache"]}` {
		t.Fatalf("remainingValue = %s; want the wrapped line kept with its item", got)
	}
}

func TestRemainingValueKeepsTheIndentationOfALineInsideAFence(t *testing.T) {
	report := "## Remaining risks\n- run the migration:\n```sh\n  - keep this indent\n```\n"
	got := string(remainingValue(report))
	if got != "{\"remaining\":[\"run the migration:\\n```sh\\n  - keep this indent\\n```\"]}" {
		t.Fatalf("remainingValue = %s; want the indented line inside the fence kept as it was written", got)
	}
}

func TestRemainingValueKeepsBlankLinesAndTrailingSpacesInsideAFence(t *testing.T) {
	report := "## Remaining risks\n- run the migration:\n```sh\n  - keep this indent  \n\n  - and this\n```\n"
	got := string(remainingValue(report))
	if got != "{\"remaining\":[\"run the migration:\\n```sh\\n  - keep this indent  \\n\\n  - and this\\n```\"]}" {
		t.Fatalf("remainingValue = %s; want the blank line and trailing spaces inside the fence kept as written", got)
	}
}

func TestRemainingValueKeepsABulletInsideAFenceAsText(t *testing.T) {
	report := "## Remaining risks\n- run the migration:\n```sh\n- not an item\n```\n"
	got := string(remainingValue(report))
	if got != "{\"remaining\":[\"run the migration:\\n```sh\\n- not an item\\n```\"]}" {
		t.Fatalf("remainingValue = %s; want a bullet inside a fence kept with its item", got)
	}
}
