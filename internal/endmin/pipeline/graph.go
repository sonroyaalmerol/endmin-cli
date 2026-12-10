package pipeline

import (
	"errors"
	"fmt"
	"strings"
)

type Verdict string

const (
	VerdictAccept  Verdict = "accept"
	VerdictRevise  Verdict = "revise"
	VerdictRecover Verdict = "recover"
	VerdictHalt    Verdict = "halt"
)

var (
	ErrUnknownVerdict = errors.New("pipeline: unknown verdict")
	ErrUnknownOutcome = errors.New("pipeline: unknown outcome")
)

func ParseVerdict(s string) (Verdict, error) {
	verdict := Verdict(strings.ToLower(strings.TrimSpace(s)))
	switch verdict {
	case VerdictAccept, VerdictRevise, VerdictRecover, VerdictHalt:
		return verdict, nil
	}
	return "", fmt.Errorf("%w: %q", ErrUnknownVerdict, s)
}

type Edge struct {
	From StageID
	On   Outcome
	To   StageID
}

type Graph struct {
	Edges    []Edge
	Recovery StageID
}

func (g Graph) Next(from StageID, verdict Verdict, outcome Outcome) (StageID, error) {
	switch verdict {
	case VerdictAccept:
		for _, edge := range g.Edges {
			if edge.From == from && edge.On == outcome {
				return edge.To, nil
			}
		}
		return "", fmt.Errorf("%w: stage %q has no %q edge", ErrUnknownOutcome, from, outcome)
	case VerdictRevise:
		return from, nil
	case VerdictRecover:
		return g.Recovery, nil
	case VerdictHalt:
		return "", nil
	}
	return "", fmt.Errorf("%w: %q", ErrUnknownVerdict, string(verdict))
}

const stageEnd = StageID("")

func MainGraph() Graph {
	return Graph{
		Edges: []Edge{
			{From: StageResearch, On: OutcomeAdvance, To: StageDesign},
			{From: StageResearch, On: OutcomeDone, To: stageEnd},
			{From: StageResearch, On: OutcomeBlocked, To: StageResearch},
			{From: StageDesign, On: OutcomeAdvance, To: StagePlan},
			{From: StageDesign, On: OutcomeBlocked, To: StageResearch},
			{From: StagePlan, On: OutcomeAdvance, To: StageExecute},
			{From: StagePlan, On: OutcomeBlocked, To: StageResearch},
			{From: StageExecute, On: OutcomeDone, To: stageEnd},
			{From: StageExecute, On: OutcomeBlocked, To: StageResearch},
		},
		Recovery: StageResearch,
	}
}

func ExecuteGraph() Graph {
	return Graph{
		Edges: []Edge{
			{From: StageDiscover, On: OutcomeAdvance, To: StageImplement},
			{From: StageDiscover, On: OutcomeBlocked, To: stageEnd},
			{From: StageImplement, On: OutcomeDone, To: StageReview},
			{From: StageImplement, On: OutcomeBlocked, To: stageEnd},
			{From: StageReview, On: OutcomeApprove, To: stageEnd},
			{From: StageReview, On: OutcomeChanges, To: StageImplement},
			{From: StageReview, On: OutcomeBlocked, To: stageEnd},
		},
		Recovery: stageEnd,
	}
}
