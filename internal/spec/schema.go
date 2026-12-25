package spec

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/contract"
)

type Schema struct {
	Name            string
	File            string
	MaxBytes        int
	Headings        []string
	Outcomes        []Outcome
	OutcomeHeadings map[Outcome][]string
	Value           contract.Schema
	ValueRequired   []Outcome
}

type ReviewValue struct {
	Findings []ReviewFinding `json:"findings,omitempty" desc:"Each problem the review found in the change."`
}

type ReviewFinding struct {
	Path    string `json:"path" desc:"Repository-relative file of the problem."`
	Line    int    `json:"line,omitempty" desc:"Line of the problem, when one line holds it."`
	Problem string `json:"problem" desc:"What is wrong, and why it matters."`
}

type DiscoverValue struct {
	Paths []DiscoverPath `json:"paths" desc:"Each file that matters to the task."`
}

type DiscoverPath struct {
	Path  string `json:"path" desc:"Repository-relative file."`
	Lines string `json:"lines,omitempty" desc:"Line range that matters, such as 12-40."`
	Note  string `json:"note,omitempty" desc:"What the file holds for the task."`
}

type ImplementValue struct {
	Deviations []Deviation `json:"deviations,omitempty" desc:"Each change outside the plan, and why it was made."`
}

type Deviation struct {
	Path string `json:"path" desc:"Repository-relative file that changed outside the plan."`
	Why  string `json:"why" desc:"Why the change was needed."`
}

type OperateValue struct {
	Next []string `json:"next,omitempty" desc:"Each step that remains, with its evidence."`
}

// Over is what to tell a model whose output was longer than it should be, so
// that its next one is not; empty when it was not.
func (s Schema) Over(markdown string) string {
	if s.MaxBytes <= 0 || len(markdown) <= s.MaxBytes {
		return ""
	}
	return fmt.Sprintf("The last %s was %d bytes, over its limit of %d. It was accepted as it is: do not send it again, but keep the next one within the limit. Refer to files and symbols instead of quoting them, and leave out what its reader does not need.", s.Name, len(markdown), s.MaxBytes)
}

func (s Schema) Validate(o StageOutput) []Violation {
	markdown := o.Markdown
	if strings.TrimSpace(markdown) == "" {
		return []Violation{{Code: ViolationEmpty, Detail: "output is empty"}}
	}
	var violations []Violation
	if !utf8.ValidString(markdown) {
		violations = append(violations, Violation{
			Code:   ViolationUTF8,
			Detail: "output is not valid UTF-8",
		})
	}
	// Length is never a reason to refuse: Over warns instead.
	sections := parseSections(markdown)
	var bodies []string
	for _, heading := range s.Headings {
		body, ok := sections[normalizeHeading(heading)]
		if !ok {
			violations = append(violations, Violation{
				Code:   ViolationMissingHeading,
				Detail: fmt.Sprintf("missing heading %q", heading),
			})
			continue
		}
		if strings.TrimSpace(body) == "" {
			violations = append(violations, Violation{
				Code:   ViolationEmptySection,
				Detail: fmt.Sprintf("section %q is empty", heading),
			})
			continue
		}
		bodies = append(bodies, body)
	}
	for _, heading := range s.OutcomeHeadings[o.Outcome] {
		body, ok := sections[normalizeHeading(heading)]
		if !ok {
			violations = append(violations, Violation{
				Code:   ViolationMissingHeading,
				Detail: fmt.Sprintf("missing heading %q", heading),
			})
			continue
		}
		if strings.TrimSpace(body) == "" {
			violations = append(violations, Violation{
				Code:   ViolationEmptySection,
				Detail: fmt.Sprintf("section %q is empty", heading),
			})
		}
	}
	if !slices.Contains(s.Outcomes, o.Outcome) {
		violations = append(violations, Violation{
			Code:   ViolationOutcome,
			Detail: fmt.Sprintf("outcome %q not allowed in %s (allowed: %s)", o.Outcome, s.Name, strings.Join(s.OutcomeEnum(), ", ")),
		})
	}
	if len(s.Headings) > 0 && len(bodies) == len(s.Headings) && transcriptsOnly(bodies) {
		violations = append(violations, Violation{
			Code:   ViolationTranscript,
			Detail: "output contains only tool transcripts",
		})
	}
	if problems := garbled(markdown); len(problems) > 0 {
		violations = append(violations, Violation{
			Code:   ViolationGarbled,
			Detail: "output reads as garbled: " + strings.Join(problems, "; ") + ". Write it again from what was done, each fact once",
		})
	}
	return violations
}

func (s Schema) ValidateValue(o StageOutput) []Violation {
	if s.Value.IsZero() {
		return nil
	}
	value := bytes.TrimSpace(o.Value)
	if len(value) == 0 {
		if slices.Contains(s.ValueRequired, o.Outcome) {
			return []Violation{{Code: ViolationValue, Detail: fmt.Sprintf("value: missing; outcome %q needs a value", o.Outcome)}}
		}
		return nil
	}
	if err := s.Value.Validate(value); err != nil {
		return []Violation{{Code: ViolationValue, Detail: "value: " + err.Error()}}
	}
	if o.Stage == StageDiscover && o.Outcome == OutcomeAdvance && discoverPathsEmpty(value) {
		return []Violation{{Code: ViolationValue, Detail: `value: paths: no file is listed; outcome "advance" needs at least one path`}}
	}
	return nil
}

func discoverPathsEmpty(value json.RawMessage) bool {
	var discovery DiscoverValue
	return json.Unmarshal(value, &discovery) == nil && len(discovery.Paths) == 0
}

const (
	pathsHeading      = "Paths"
	citedHeading      = "Cited findings"
	deviationsHeading = "Deviations"
	nextHeading       = "Next"
)

func (o StageOutput) ReportText() (string, error) {
	markdown := strings.TrimSpace(o.Markdown)
	section, err := o.valueSection()
	if err != nil || section == "" {
		return markdown, err
	}
	return markdown + "\n\n" + section, nil
}

func (o StageOutput) valueSection() (string, error) {
	if len(o.Value) == 0 {
		return "", nil
	}
	var heading string
	var items []string
	switch o.Stage {
	case StageDiscover:
		var value DiscoverValue
		if err := json.Unmarshal(o.Value, &value); err != nil {
			return "", err
		}
		heading = pathsHeading
		for _, path := range value.Paths {
			location := path.Path
			if path.Lines != "" {
				location += ":" + path.Lines
			}
			items = append(items, bullet(location, path.Note))
		}
	case StageReview:
		var value ReviewValue
		if err := json.Unmarshal(o.Value, &value); err != nil {
			return "", err
		}
		heading = citedHeading
		for _, finding := range value.Findings {
			location := finding.Path
			if finding.Line > 0 {
				location = fmt.Sprintf("%s:%d", finding.Path, finding.Line)
			}
			items = append(items, bullet(location, finding.Problem))
		}
	case StageImplement:
		var value ImplementValue
		if err := json.Unmarshal(o.Value, &value); err != nil {
			return "", err
		}
		heading = deviationsHeading
		for _, deviation := range value.Deviations {
			items = append(items, bullet(deviation.Path+":", deviation.Why))
		}
	case StageOperate:
		var value OperateValue
		if err := json.Unmarshal(o.Value, &value); err != nil {
			return "", err
		}
		heading = nextHeading
		for _, next := range value.Next {
			items = append(items, "- "+next)
		}
	}
	if len(items) == 0 {
		return "", nil
	}
	return "## " + heading + "\n" + strings.Join(items, "\n"), nil
}

func bullet(head, tail string) string {
	if tail == "" {
		return "- " + head
	}
	return "- " + head + " " + tail
}

func (s Schema) OutcomeEnum() []string {
	enum := make([]string, len(s.Outcomes))
	for i, outcome := range s.Outcomes {
		enum[i] = string(outcome)
	}
	return enum
}

func normalizeHeading(heading string) string {
	return strings.ToLower(strings.TrimSpace(heading))
}

func parseSections(markdown string) map[string]string {
	sections := make(map[string]string)
	lines := strings.Split(markdown, "\n")
	var body []string
	current := ""
	inFence := false
	flush := func() {
		if current == "" {
			body = nil
			return
		}
		if _, exists := sections[current]; !exists {
			sections[current] = strings.Join(body, "\n")
		}
		body = nil
	}
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			if current != "" {
				body = append(body, line)
			}
			continue
		}
		if !inFence {
			if heading, ok := headingText(trimmed); ok {
				flush()
				current = heading
				continue
			}
		}
		if current != "" {
			body = append(body, line)
		}
	}
	flush()
	return sections
}

func headingText(line string) (string, bool) {
	if !strings.HasPrefix(line, "##") {
		return "", false
	}
	rest := line[2:]
	if rest == "" || (rest[0] != ' ' && rest[0] != '\t') {
		return "", false
	}
	text := strings.TrimSpace(rest)
	if text == "" {
		return "", false
	}
	return normalizeHeading(text), true
}

func transcriptsOnly(bodies []string) bool {
	for _, body := range bodies {
		if !isTranscript(body) {
			return false
		}
	}
	return true
}

func isTranscript(body string) bool {
	var lines []string
	for line := range strings.SplitSeq(body, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	if len(lines) == 0 {
		return false
	}
	allJSON := true
	for _, line := range lines {
		if !isToolJSON(line) {
			allJSON = false
			break
		}
	}
	if allJSON {
		return true
	}
	return fencesOnly(lines)
}

func isToolJSON(line string) bool {
	if !strings.HasPrefix(line, "{") {
		return false
	}
	var object map[string]any
	if err := json.Unmarshal([]byte(line), &object); err != nil {
		return false
	}
	_, hasTool := object["tool"]
	_, hasName := object["name"]
	return hasTool || hasName
}

func fencesOnly(lines []string) bool {
	seenFence := false
	inFence := false
	for _, line := range lines {
		if strings.HasPrefix(line, "```") {
			seenFence = true
			inFence = !inFence
			continue
		}
		if !inFence {
			return false
		}
	}
	return seenFence
}

const (
	DefaultOutputMaxBytes = 16 * 1024
	findingsHeading       = "Findings"
	changesHeading        = "Changes"
)

type Schemas map[StageID]Schema

var defaultSchemas = Schemas{
	StageResearch: {
		Name:     "research",
		File:     "research.md",
		MaxBytes: DefaultOutputMaxBytes,
		Headings: []string{"Findings", "Evidence", "Open questions"},
		Outcomes: []Outcome{OutcomeAdvance, OutcomeFast, OutcomeDone, OutcomeBlocked},
		OutcomeHeadings: map[Outcome][]string{
			OutcomeFast: {"Plan"},
		},
	},
	StageDesign: {
		Name:     "design",
		File:     "design.md",
		MaxBytes: DefaultOutputMaxBytes,
		Headings: []string{"Approach", "Decisions", "Alternatives", "Risks", "Acceptance criteria"},
		Outcomes: []Outcome{OutcomeAdvance, OutcomeBlocked},
	},
	StagePlan: {
		Name:     "plan",
		File:     "plan.md",
		MaxBytes: DefaultOutputMaxBytes,
		Headings: []string{StepsHeading, "Verification", "Risks"},
		Outcomes: []Outcome{OutcomeAdvance, OutcomeBlocked},
	},
	StageExecute: {
		Name:     "execute",
		File:     "execution.md",
		MaxBytes: DefaultOutputMaxBytes,
		Headings: []string{"Changes", "Checks", "Deviations", "Remaining risks"},
		Outcomes: []Outcome{OutcomeDone, OutcomeBlocked},
	},
	StageDiscover: {
		Name:          "discover",
		File:          "findings.md",
		MaxBytes:      DefaultOutputMaxBytes,
		Headings:      []string{findingsHeading},
		Outcomes:      []Outcome{OutcomeAdvance, OutcomeBlocked},
		Value:         contract.For[DiscoverValue](),
		ValueRequired: []Outcome{OutcomeAdvance},
	},
	StageReview: {
		Name:     "review",
		File:     "review.md",
		MaxBytes: DefaultOutputMaxBytes,
		Headings: []string{"Verdict", findingsHeading},
		Outcomes: []Outcome{OutcomeApprove, OutcomeChanges, OutcomeBlocked},
		Value:    contract.For[ReviewValue](),
	},
	StageImplement: {
		Name:     "implement",
		File:     "report.md",
		MaxBytes: DefaultOutputMaxBytes,
		Headings: []string{changesHeading, "Checks"},
		Outcomes: []Outcome{OutcomeDone, OutcomeBlocked},
		Value:    contract.For[ImplementValue](),
	},
	StageOperate: {
		Name:     "operate",
		File:     "operate.md",
		MaxBytes: DefaultOutputMaxBytes,
		Headings: []string{findingsHeading, changesHeading},
		Outcomes: []Outcome{OutcomeDone, OutcomeBlocked},
		Value:    contract.For[OperateValue](),
	},
	StageBrief: {
		Name:     "brief",
		File:     "brief.md",
		MaxBytes: DefaultOutputMaxBytes,
		Outcomes: []Outcome{OutcomeAdvance},
	},
}

func LookupSchema(stage StageID) (Schema, bool) {
	schema, ok := defaultSchemas[stage]
	return schema, ok
}
