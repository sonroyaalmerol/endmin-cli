package spec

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
		Headings: []string{"Approach", "Alternatives", "Risks", "Acceptance criteria"},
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
