package prosecheck

import (
	"slices"
	"strings"
	"testing"
)

func rulesOf(found []Finding) []int {
	var out []int
	for _, f := range found {
		out = append(out, f.Rule)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func TestCheckTextFindsEachRule(t *testing.T) {
	cases := map[int]string{
		3:  "The cache keeps the last reply, ensuring fast answers.",
		5:  "Experts believe the cache is fast.",
		7:  "This is a crucial step.",
		8:  "The file serves as the index.",
		9:  "It is not just a cache, but a store.",
		13: "The cache — the one on disk — is fast.",
		15: "Use **Go** with **Rust** here.",
		16: "**Performance:** Performance improved by half.",
		17: "## Getting Started With The Daemon",
		18: "Done ✅",
		19: "It is “fast”.",
		20: "I hope this helps!",
		22: "Great question! The cache is fast.",
		23: "Run it in order to build.",
		24: "It may possibly be slow.",
		25: "Overall, the cache is fast.",
		26: "The cache is the substrate of the app.",
		28: strings.Repeat("word ", 45) + "end.",
		29: "The file was written by the daemon.",
		30: "The cache is very fast.",
		31: "We utilize the cache.",
		33: "Start the daemon -> open the app.",
	}
	for rule, text := range cases {
		if got := rulesOf(CheckText(text)); !slices.Contains(got, rule) {
			t.Errorf("rule %d: %q found %v", rule, text, got)
		}
	}
}

func TestCheckTextLeavesPlainProseAlone(t *testing.T) {
	plain := []string{
		"The daemon writes each run to disk. A client reads it back.",
		"Run `go test ./...` to check the change.",
		"See [the guide](https://example.com/a-b--c) for more.",
		"## Getting started",
		"- **Fast.** Replies come from the cache in under a second.",
		"The well-known flag sets the time-out.",
		"```\nwe utilize -> crucial\n```",
	}
	for _, text := range plain {
		if found := CheckText(text); len(found) > 0 {
			t.Errorf("%q: %v", text, found)
		}
	}
}

func TestCheckCountsOnlyAddedLines(t *testing.T) {
	before := "# Notes\n\nThis is crucial.\n"
	after := before + "\nThe cache is fast.\n\nIt is very fast.\n"
	found := Check("docs/notes.md", before, after)
	if len(found) != 1 || found[0].Rule != 30 || found[0].Line != 7 {
		t.Fatalf("found %v", found)
	}
	if got := Check("main.go", "", "// crucial\n"); got != nil {
		t.Fatalf("code was checked as prose: %v", got)
	}
}

func TestCheckSkipsFrontMatter(t *testing.T) {
	text := "---\ndescription: a crucial skill\n---\n\nPlain words.\n"
	if found := Check("SKILL.md", "", text); len(found) > 0 {
		t.Fatalf("found %v", found)
	}
}

func TestFixText(t *testing.T) {
	cases := map[string]string{
		"In order to build, run it.":                         "To build, run it.",
		"It is important to note that the cache is fast.":    "The cache is fast.",
		"We utilize `utilize()` to “build”.":                 "We use `utilize()` to \"build\".",
		"Due to the fact that it is slow, we made use of X.": "Because it is slow, we used X.",
	}
	for in, want := range cases {
		if got := FixText(in); got != want {
			t.Errorf("FixText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFixLeavesOldLines(t *testing.T) {
	before := "We utilize it.\n"
	after := before + "We utilize this too.\n"
	if got, want := Fix("a.md", before, after), "We utilize it.\nWe use this too.\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestPassagesAndApply(t *testing.T) {
	before := "# Notes\n\nOld text.\n"
	after := before + "\nThe cache is very fast.\nIt keeps replies.\n\nPlain line.\n"
	passages := Passages("a.md", before, after)
	if len(passages) != 1 || passages[0].Text != "The cache is very fast.\nIt keeps replies." {
		t.Fatalf("passages %+v", passages)
	}
	got := Apply(after, passages, []string{"The cache answers in 2 ms.\nIt keeps replies."})
	if !strings.Contains(got, "The cache answers in 2 ms.\nIt keeps replies.\n\nPlain line.") || !strings.HasPrefix(got, before) {
		t.Fatalf("applied %q", got)
	}
}

func TestKept(t *testing.T) {
	old := "- Run `make` in order to build version 2, which is very fast."
	if err := Kept(old, "- Run `make` to build version 2, which takes a second."); err != nil {
		t.Fatalf("a good rewrite was refused: %v", err)
	}
	refused := map[string]string{
		"drops code":     "- Run make to build version 2.",
		"drops a number": "- Run `make` to build the new version.",
		"drops the item": "Run `make` to build version 2.",
		"breaks a rule":  "- Run `make` to build version 2 — it is fast.",
		"fixes nothing":  old,
	}
	for name, rewritten := range refused {
		if Kept(old, rewritten) == nil {
			t.Errorf("%s: %q was kept", name, rewritten)
		}
	}
	if !Unchanged(Kept(old, old)) {
		t.Error("an unchanged passage is not reported as unchanged")
	}
}

func TestEveryDetectedRuleIsStated(t *testing.T) {
	for _, p := range patterns {
		if ruleText[p.rule] == "" {
			t.Errorf("rule %d is checked but not in rules.md", p.rule)
		}
	}
	for _, rule := range []int{16, 17, 24, 28} {
		if ruleText[rule] == "" {
			t.Errorf("rule %d is checked but not in rules.md", rule)
		}
	}
}

func TestFindingsQuoteTheWordsAsWritten(t *testing.T) {
	found := CheckText("Run `make` and [the docs][ref] in order to build.")
	if len(found) != 1 || found[0].Match != "in order to" {
		t.Fatalf("found %v", found)
	}
	found = CheckText("Call `x` -> then `y`.")
	if len(found) != 1 || found[0].Match != "->" {
		t.Fatalf("found %v", found)
	}
}
