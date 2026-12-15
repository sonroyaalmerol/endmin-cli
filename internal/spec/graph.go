package spec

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

type StageEdge struct {
	From StageID
	On   Outcome
	To   StageID
}

type StageGraph struct {
	Edges    []StageEdge
	Recovery StageID
}

func (g StageGraph) Next(from StageID, verdict Verdict, outcome Outcome) (StageID, error) {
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

func MainStageGraph() StageGraph {
	return StageGraph{
		Edges: []StageEdge{
			{From: StageResearch, On: OutcomeAdvance, To: StageDesign},
			{From: StageResearch, On: OutcomeFast, To: StageExecute},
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
