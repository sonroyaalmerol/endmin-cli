package spec

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

type Schema struct {
	Name            string
	File            string
	MaxBytes        int
	Headings        []string
	Outcomes        []Outcome
	OutcomeHeadings map[Outcome][]string
}

// oversizeFactor is how many times its limit an output may take and still be
// used; beyond it, whoever reads it next would drown in it.
const oversizeFactor = 4

// Over is what to tell a model whose output was longer than it should be, so
// that its next one is not; empty when it was not.
func (s Schema) Over(markdown string) string {
	if s.MaxBytes <= 0 || len(markdown) <= s.MaxBytes {
		return ""
	}
	return fmt.Sprintf("The last %s was %d bytes, over its limit of %d. It was used as it is, but the extra length was waste: keep the next one within the limit. Refer to files and symbols instead of quoting them, and leave out what its reader does not need.", s.Name, len(markdown), s.MaxBytes)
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
	// What is somewhat too long is paid for already: Over says so instead.
	if s.MaxBytes > 0 && len(markdown) > s.MaxBytes*oversizeFactor {
		violations = append(violations, Violation{
			Code:   ViolationOversize,
			Detail: fmt.Sprintf("output is %d bytes; the limit is %d, and more than %d cannot be used", len(markdown), s.MaxBytes, s.MaxBytes*oversizeFactor),
		})
	}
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
	return violations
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

const DefaultOutputMaxBytes = 16 * 1024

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
		Headings: []string{"Steps", "Verification", "Risks"},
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
		Name:     "discover",
		File:     "findings.md",
		MaxBytes: DefaultOutputMaxBytes,
		Headings: []string{"Findings", "Paths"},
		Outcomes: []Outcome{OutcomeAdvance, OutcomeBlocked},
	},
	StageReview: {
		Name:     "review",
		File:     "review.md",
		MaxBytes: DefaultOutputMaxBytes,
		Headings: []string{"Verdict", "Findings"},
		Outcomes: []Outcome{OutcomeApprove, OutcomeChanges, OutcomeBlocked},
	},
	StageImplement: {
		Name:     "implement",
		File:     "report.md",
		MaxBytes: DefaultOutputMaxBytes,
		Headings: []string{"Changes", "Checks"},
		Outcomes: []Outcome{OutcomeDone, OutcomeBlocked},
	},
	StageOperate: {
		Name:     "operate",
		File:     "operate.md",
		MaxBytes: DefaultOutputMaxBytes,
		Headings: []string{"Findings", "Changes", "Next"},
		Outcomes: []Outcome{OutcomeDone, OutcomeBlocked},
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
