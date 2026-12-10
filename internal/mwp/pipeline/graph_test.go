package pipeline

import (
	"errors"
	"testing"
)

type acceptKey struct {
	from    StageID
	outcome Outcome
}

func TestMainGraphRoutesEveryVerdictAndOutcome(t *testing.T) {
	graph := MainGraph()
	accept := map[acceptKey]StageID{
		{StageResearch, OutcomeAdvance}: StageDesign,
		{StageResearch, OutcomeDone}:    stageEnd,
		{StageResearch, OutcomeBlocked}: StageResearch,
		{StageDesign, OutcomeAdvance}:   StagePlan,
		{StageDesign, OutcomeBlocked}:   StageResearch,
		{StagePlan, OutcomeAdvance}:     StageExecute,
		{StagePlan, OutcomeBlocked}:     StageResearch,
		{StageExecute, OutcomeDone}:     stageEnd,
		{StageExecute, OutcomeBlocked}:  StageResearch,
	}
	if len(accept) != len(graph.Edges) {
		t.Fatalf("accept table has %d routes but the graph has %d edges", len(accept), len(graph.Edges))
	}
	for _, edge := range graph.Edges {
		if target, ok := accept[acceptKey{edge.From, edge.On}]; !ok || target != edge.To {
			t.Fatalf("graph edge %+v is not in the expectation table", edge)
		}
	}
	if graph.Recovery != StageResearch {
		t.Fatalf("main recovery = %q, want %q", graph.Recovery, StageResearch)
	}
	for _, stage := range []StageID{StageResearch, StageDesign, StagePlan, StageExecute} {
		for _, verdict := range []Verdict{VerdictAccept, VerdictRevise, VerdictRecover, VerdictHalt} {
			for _, outcome := range []Outcome{OutcomeAdvance, OutcomeDone, OutcomeBlocked, OutcomeApprove, OutcomeChanges} {
				want, wantErr := expectedMainRoute(graph, accept, stage, verdict, outcome)
				got, err := graph.Next(stage, verdict, outcome)
				assertRoute(t, stage, verdict, outcome, got, err, want, wantErr)
			}
		}
	}
}

func expectedMainRoute(graph Graph, accept map[acceptKey]StageID, from StageID, verdict Verdict, outcome Outcome) (StageID, error) {
	switch verdict {
	case VerdictAccept:
		if target, ok := accept[acceptKey{from, outcome}]; ok {
			return target, nil
		}
		return "", ErrUnknownOutcome
	case VerdictRevise:
		return from, nil
	case VerdictRecover:
		return graph.Recovery, nil
	case VerdictHalt:
		return stageEnd, nil
	}
	return "", ErrUnknownVerdict
}

func TestExecuteGraphRoutesEveryVerdictAndOutcome(t *testing.T) {
	graph := ExecuteGraph()
	accept := map[acceptKey]StageID{
		{StageDiscover, OutcomeAdvance}:  StageImplement,
		{StageDiscover, OutcomeBlocked}:  stageEnd,
		{StageImplement, OutcomeDone}:    StageReview,
		{StageImplement, OutcomeBlocked}: stageEnd,
		{StageReview, OutcomeApprove}:    stageEnd,
		{StageReview, OutcomeChanges}:    StageImplement,
		{StageReview, OutcomeBlocked}:    stageEnd,
	}
	if len(accept) != len(graph.Edges) {
		t.Fatalf("accept table has %d routes but the graph has %d edges", len(accept), len(graph.Edges))
	}
	for _, edge := range graph.Edges {
		if target, ok := accept[acceptKey{edge.From, edge.On}]; !ok || target != edge.To {
			t.Fatalf("graph edge %+v is not in the expectation table", edge)
		}
	}
	if graph.Recovery != stageEnd {
		t.Fatalf("execute recovery = %q, want the empty stage", graph.Recovery)
	}
	for _, stage := range []StageID{StageDiscover, StageImplement, StageReview} {
		for _, verdict := range []Verdict{VerdictAccept, VerdictRevise, VerdictRecover, VerdictHalt} {
			for _, outcome := range []Outcome{OutcomeAdvance, OutcomeDone, OutcomeBlocked, OutcomeApprove, OutcomeChanges} {
				want, wantErr := expectedMainRoute(graph, accept, stage, verdict, outcome)
				got, err := graph.Next(stage, verdict, outcome)
				assertRoute(t, stage, verdict, outcome, got, err, want, wantErr)
			}
		}
	}
}

func assertRoute(t *testing.T, from StageID, verdict Verdict, outcome Outcome, got StageID, err error, want StageID, wantErr error) {
	t.Helper()
	if wantErr != nil {
		if !errors.Is(err, wantErr) {
			t.Fatalf("%s/%s/%s: error = %v, want %v", from, verdict, outcome, err, wantErr)
		}
		return
	}
	if err != nil {
		t.Fatalf("%s/%s/%s: unexpected error %v", from, verdict, outcome, err)
	}
	if got != want {
		t.Fatalf("%s/%s/%s: next = %q, want %q", from, verdict, outcome, got, want)
	}
}

func TestGraphRejectsUnknownVerdictAndOutcome(t *testing.T) {
	graph := MainGraph()
	if _, err := graph.Next(StageResearch, Verdict("bogus"), OutcomeAdvance); !errors.Is(err, ErrUnknownVerdict) {
		t.Fatalf("unknown verdict error = %v, want %v", err, ErrUnknownVerdict)
	}
	if _, err := graph.Next(StageDesign, VerdictAccept, OutcomeDone); !errors.Is(err, ErrUnknownOutcome) {
		t.Fatalf("design/done error = %v, want %v", err, ErrUnknownOutcome)
	}
	if _, err := graph.Next(StageExecute, VerdictAccept, OutcomeAdvance); !errors.Is(err, ErrUnknownOutcome) {
		t.Fatalf("execute/advance error = %v, want %v", err, ErrUnknownOutcome)
	}
	if _, err := graph.Next(StagePlan, VerdictAccept, OutcomeApprove); !errors.Is(err, ErrUnknownOutcome) {
		t.Fatalf("plan/approve error = %v, want %v", err, ErrUnknownOutcome)
	}
	if _, err := ExecuteGraph().Next(StageReview, VerdictAccept, OutcomeAdvance); !errors.Is(err, ErrUnknownOutcome) {
		t.Fatalf("review/advance error = %v, want %v", err, ErrUnknownOutcome)
	}
	if _, err := graph.Next(StageID("nope"), VerdictAccept, OutcomeAdvance); !errors.Is(err, ErrUnknownOutcome) {
		t.Fatalf("unknown stage error = %v, want %v", err, ErrUnknownOutcome)
	}
}

func TestParseVerdict(t *testing.T) {
	cases := []struct {
		in      string
		want    Verdict
		wantErr error
	}{
		{"accept", VerdictAccept, nil},
		{" revise ", VerdictRevise, nil},
		{"RECOVER", VerdictRecover, nil},
		{"halt", VerdictHalt, nil},
		{"", "", ErrUnknownVerdict},
		{"advance", "", ErrUnknownVerdict},
	}
	for _, tc := range cases {
		got, err := ParseVerdict(tc.in)
		if tc.wantErr != nil {
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("ParseVerdict(%q) error = %v, want %v", tc.in, err, tc.wantErr)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("ParseVerdict(%q) = %q, %v, want %q", tc.in, got, err, tc.want)
		}
	}
}

func TestGraphsAllowExactlyTheSchemaOutcomes(t *testing.T) {
	graphs := map[StageID]Graph{
		StageResearch:  MainGraph(),
		StageDesign:    MainGraph(),
		StagePlan:      MainGraph(),
		StageExecute:   MainGraph(),
		StageDiscover:  ExecuteGraph(),
		StageImplement: ExecuteGraph(),
		StageReview:    ExecuteGraph(),
	}
	for stage, graph := range graphs {
		schema, ok := Lookup(stage)
		if !ok {
			t.Fatalf("Lookup(%q) missing", stage)
		}
		for _, outcome := range schema.Outcomes {
			if _, err := graph.Next(stage, VerdictAccept, outcome); err != nil {
				t.Errorf("%s accepts %q in its schema but the graph returns %v", stage, outcome, err)
			}
		}
		for _, edge := range graph.Edges {
			if edge.From != stage {
				continue
			}
			allowed := false
			for _, outcome := range schema.Outcomes {
				if outcome == edge.On {
					allowed = true
					break
				}
			}
			if !allowed {
				t.Errorf("%s has a %q edge but its schema does not allow that outcome", stage, edge.On)
			}
		}
	}
}
