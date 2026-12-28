// Package working renders where a workflow run stands, within a byte limit per section.
package working

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/contextbudget"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const (
	Open  = contextbudget.WorkingContextOpen
	Close = "</working-context>"

	headFmt = Open + " run=\"%s\" stage=\"%s\">\nWhere the work stands, taken from the run's records. Go on from it instead of starting over.\n"

	shortestItem = 80

	restFmt     = "- [%d of %d shown whole; all of them: %s]\n"
	restLostFmt = "- [%d of %d shown whole; the rest could not be saved: %v]\n"
)

var (
	blockedHeadings = []string{"Remaining risks", "Deviations", "Risks", "Open questions"}

	entryStart = regexp.MustCompile(`^(?:[-*+]|\d+[.)])\s+`)
	noteStart  = regexp.MustCompile(`^- \(([^,()]*)(?:, attempt (\d+), ([^,()]+))?\) `)
)

type Section struct {
	Title       string
	Items       []string
	Source      string
	Limit       int
	LatestFirst bool
	InKickoff   bool
}

type Input struct {
	Steered         []Correction
	RemainingTokens int64
	CheckSummary    func([]byte) []string
}

type Correction struct {
	At      time.Time
	Label   string
	Attempt int
	Text    string
}

func (c Correction) Note() string {
	return fmt.Sprintf("- (%s, attempt %d, %s) %s\n", c.Label, c.Attempt+1, c.At.UTC().Format(time.RFC3339Nano), c.Text)
}

func (c Correction) item() string {
	var tags []string
	if c.Label != "" {
		tags = append(tags, c.Label)
	}
	if c.Attempt > 0 {
		tags = append(tags, "attempt "+strconv.Itoa(c.Attempt+1))
	}
	if len(tags) == 0 {
		return c.Text
	}
	return "(" + strings.Join(tags, ", ") + ") " + c.Text
}

type Finding struct {
	Format string
	Value  string
}

func Budget(full int, remainingTokens int64) int {
	if remainingTokens > 0 && remainingTokens < contextbudget.Tokens(full) {
		return max(full/2, int(remainingTokens)*contextbudget.BytesPerToken)
	}
	return full
}

func Blockers(recovery string) []string {
	for _, heading := range blockedHeadings {
		body, _ := spec.Section(recovery, heading)
		if entries := Entries(body); len(entries) > 0 {
			return entries
		}
	}
	return Entries(recovery)
}

func Pending(steps []string, approved func(step int) bool) []string {
	var pending []string
	for i, step := range steps {
		if approved(i + 1) {
			continue
		}
		title := strings.TrimLeft(base.FirstLine(strings.TrimSpace(step)), "#-*+ ")
		pending = append(pending, fmt.Sprintf("step %d of %d: %s", i+1, len(steps), title))
	}
	return pending
}

func Unresolved(reviewPending string, findings ...Finding) []string {
	items := Entries(reviewPending)
	for _, finding := range findings {
		if finding.Value != "" {
			items = append(items, fmt.Sprintf(finding.Format, finding.Value))
		}
	}
	return items
}

func Allocate(sections []Section, budget int, priorities ...string) {
	var total, reserved int
	needs := make([]int, len(sections))
	for i := range sections {
		s := &sections[i]
		for _, item := range s.Items {
			needs[i] += len("- ") + len(base.OneLine(item)) + 1
			if needs[i] >= budget {
				break
			}
		}
		s.Limit = min(s.Limit, needs[i])
		total += s.Limit
		if len(priorities) > 0 && s.Title == priorities[0] {
			reserved = s.Limit
		}
	}
	free := max(budget, reserved)
	for i := range sections {
		s := &sections[i]
		if total > budget && total > reserved && (len(priorities) == 0 || s.Title != priorities[0]) {
			s.Limit = s.Limit * max(0, budget-reserved) / (total - reserved)
		}
		free -= s.Limit
	}
	grow := func(i int) {
		extra := min(free, needs[i]-sections[i].Limit)
		sections[i].Limit += extra
		free -= extra
	}
	for _, title := range priorities {
		for i := range sections {
			if sections[i].Title == title {
				grow(i)
			}
		}
	}
	for i := range sections {
		grow(i)
	}
}

func Render(run, stage string, sections []Section) string {
	var body base.TextBuffer
	for _, section := range sections {
		if len(section.Items) > 0 {
			body.Add(section.render())
		}
	}
	text := body.String()
	if text == "" {
		return ""
	}
	return fmt.Sprintf(headFmt, run, stage) + text + Close
}

func (s Section) render() string {
	items := slices.Clone(s.Items)
	if s.LatestFirst {
		slices.Reverse(items)
	}
	var lines []string
	whole, room := 0, s.Limit
	for _, item := range items {
		line := "- " + base.OneLine(item)
		if len(line)+1 > room {
			if room >= shortestItem {
				lines = append(lines, base.ClipBytes(line, room-1)+"\n")
			}
			break
		}
		lines = append(lines, line+"\n")
		room -= len(line) + 1
		whole++
	}
	if whole < len(items) {
		lines = append(lines, s.rest(whole))
	}
	if s.LatestFirst {
		slices.Reverse(lines)
	}
	return "\n" + s.Title + ":\n" + strings.Join(lines, "")
}

func (s Section) rest(whole int) string {
	source := s.Source
	if source == "" {
		path, err := spill.Keep(strings.Join(s.Items, "\n\n"))
		if err != nil {
			return fmt.Sprintf(restLostFmt, whole, len(s.Items), err)
		}
		source = path
	}
	return fmt.Sprintf(restFmt, whole, len(s.Items), source)
}

func Entries(markdown string) []string {
	var entries []string
	for line := range strings.SplitSeq(markdown, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if marker := entryStart.FindString(line); marker != "" || len(entries) == 0 {
			entries = append(entries, strings.TrimSpace(line[len(marker):]))
			continue
		}
		entries[len(entries)-1] += "\n" + line
	}
	return slices.DeleteFunc(entries, func(entry string) bool {
		return entry == "" || strings.EqualFold(strings.TrimSuffix(entry, "."), "none")
	})
}

func Corrections(overrides string, steered []Correction) []string {
	said := append(parseNotes(overrides), steered...)
	slices.SortStableFunc(said, func(a, b Correction) int { return a.At.Compare(b.At) })
	seen := make(map[string]bool, len(said))
	items := make([]string, 0, len(said))
	for _, correction := range slices.Backward(said) {
		key := base.OneLine(correction.Text)
		if !seen[key] {
			seen[key] = true
			items = append(items, correction.item())
		}
	}
	slices.Reverse(items)
	return items
}

func parseNotes(overrides string) []Correction {
	var notes []Correction
	for line := range strings.SplitSeq(strings.TrimSpace(overrides), "\n") {
		head := noteStart.FindStringSubmatch(line)
		switch {
		case head != nil:
			note := Correction{Label: head[1], Text: line[len(head[0]):]}
			attempt, attemptErr := strconv.Atoi(head[2])
			at, timeErr := time.Parse(time.RFC3339Nano, head[3])
			if attemptErr == nil && timeErr == nil {
				note.Attempt, note.At = attempt-1, at
			}
			notes = append(notes, note)
		case len(notes) > 0:
			notes[len(notes)-1].Text += "\n" + line
		case line != "":
			notes = append(notes, Correction{Text: strings.TrimPrefix(line, "- ")})
		}
	}
	return notes
}
