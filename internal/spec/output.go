package spec

type StageID string

const (
	StageResearch  StageID = "research"
	StageDesign    StageID = "design"
	StagePlan      StageID = "plan"
	StageExecute   StageID = "execute"
	StageDiscover  StageID = "discover"
	StageImplement StageID = "implement"
	StageReview    StageID = "review"
	StageBrief     StageID = "brief"
)

type Outcome string

const (
	OutcomeAdvance Outcome = "advance"
	OutcomeFast    Outcome = "fast"
	OutcomeDone    Outcome = "done"
	OutcomeBlocked Outcome = "blocked"
	OutcomeApprove Outcome = "approve"
	OutcomeChanges Outcome = "changes"
)

type StageOutput struct {
	Stage    StageID
	Outcome  Outcome
	Markdown string
}

type ViolationCode string

const (
	ViolationEmpty          ViolationCode = "empty"
	ViolationUTF8           ViolationCode = "utf8"
	ViolationOversize       ViolationCode = "oversize"
	ViolationMissingHeading ViolationCode = "missing_heading"
	ViolationEmptySection   ViolationCode = "empty_section"
	ViolationOutcome        ViolationCode = "outcome"
	ViolationTranscript     ViolationCode = "transcript"
)

type Violation struct {
	Code   ViolationCode
	Detail string
}

func (v Violation) String() string {
	return v.Detail
}
