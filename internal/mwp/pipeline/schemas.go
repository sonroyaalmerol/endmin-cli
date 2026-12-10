package pipeline

const DefaultMaxBytes = 16 * 1024

type Schemas map[StageID]Schema

var defaultSchemas = Schemas{
	StageResearch: {
		Name:     "research",
		File:     "research.md",
		MaxBytes: DefaultMaxBytes,
		Headings: []string{"Findings", "Evidence", "Open questions"},
		Outcomes: []Outcome{OutcomeAdvance, OutcomeDone, OutcomeBlocked},
	},
	StageDesign: {
		Name:     "design",
		File:     "design.md",
		MaxBytes: DefaultMaxBytes,
		Headings: []string{"Approach", "Alternatives", "Risks", "Acceptance criteria"},
		Outcomes: []Outcome{OutcomeAdvance, OutcomeBlocked},
	},
	StagePlan: {
		Name:     "plan",
		File:     "plan.md",
		MaxBytes: DefaultMaxBytes,
		Headings: []string{"Steps", "Verification", "Risks"},
		Outcomes: []Outcome{OutcomeAdvance, OutcomeBlocked},
	},
	StageExecute: {
		Name:     "execute",
		File:     "execution.md",
		MaxBytes: DefaultMaxBytes,
		Headings: []string{"Changes", "Checks", "Deviations", "Remaining risks"},
		Outcomes: []Outcome{OutcomeDone, OutcomeBlocked},
	},
	StageDiscover: {
		Name:     "discover",
		File:     "findings.md",
		MaxBytes: DefaultMaxBytes,
		Headings: []string{"Findings", "Paths"},
		Outcomes: []Outcome{OutcomeAdvance, OutcomeBlocked},
	},
	StageReview: {
		Name:     "review",
		File:     "review.md",
		MaxBytes: DefaultMaxBytes,
		Headings: []string{"Verdict", "Findings"},
		Outcomes: []Outcome{OutcomeApprove, OutcomeChanges, OutcomeBlocked},
	},
	StageImplement: {
		Name:     "implement",
		File:     "report.md",
		MaxBytes: DefaultMaxBytes,
		Headings: []string{"Changes", "Checks"},
		Outcomes: []Outcome{OutcomeDone, OutcomeBlocked},
	},
	StageBrief: {
		Name:     "brief",
		File:     "brief.md",
		MaxBytes: DefaultMaxBytes,
		Outcomes: []Outcome{OutcomeAdvance},
	},
}

func Lookup(stage StageID) (Schema, bool) {
	schema, ok := defaultSchemas[stage]
	return schema, ok
}

func AllStages() []StageID {
	return []StageID{
		StageResearch,
		StageDesign,
		StagePlan,
		StageExecute,
		StageDiscover,
		StageImplement,
		StageReview,
		StageBrief,
	}
}
