package adapter

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/contract"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/lease"
)

func TestFinishToolHandsBackOnce(t *testing.T) {
	var got []Finished
	tool := FinishTool("ops", contract.Schema{}, func(f Finished) { got = append(got, f) })
	for _, bad := range []string{`{"outcome":"maybe","report":"x"}`, `{"outcome":"done","report":"  "}`} {
		res, err := tool.Run(context.Background(), json.RawMessage(bad), nil)
		if err != nil || !res.IsError {
			t.Fatalf("%s: result %+v, %v; want a correctable error", bad, res, err)
		}
	}
	res, err := tool.Run(context.Background(), json.RawMessage(`{"outcome":"Done","report":"## Findings\nnginx restarted"}`), nil)
	if err != nil || res.IsError || !res.Terminate {
		t.Fatalf("result %+v, %v", res, err)
	}
	if len(got) != 1 || got[0].Workflow != "ops" || got[0].Outcome != OutcomeDone || !strings.Contains(got[0].Report, "nginx restarted") {
		t.Fatalf("finished = %+v", got)
	}
}

func TestFinishToolRefusesValueThatIsNotTheOutputSchema(t *testing.T) {
	output := contract.For[Remaining]()
	var got []Finished
	tool := FinishTool("coding", output, func(f Finished) { got = append(got, f) })
	res, err := tool.Run(context.Background(), json.RawMessage(`{"outcome":"done","report":"## Changes\nnone","value":{"remaining":"two"}}`), nil)
	if err != nil || !res.IsError || !strings.HasPrefix(res.Text, "/value: ") || !strings.Contains(res.Text, "/remaining") {
		t.Fatalf("result %+v, %v; want a correctable error that starts with /value: and names /remaining", res, err)
	}
	if len(got) != 0 {
		t.Fatalf("finished = %+v; want nothing handed back on a refused value", got)
	}
}

func TestFinishToolRefusesAMissingValueAndNamesIt(t *testing.T) {
	output := contract.For[Remaining]()
	var got []Finished
	tool := FinishTool("coding", output, func(f Finished) { got = append(got, f) })
	res, err := tool.Run(context.Background(), json.RawMessage(`{"outcome":"done","report":"## Changes\nnone"}`), nil)
	if err != nil || !res.IsError || !strings.HasPrefix(res.Text, "/value:") {
		t.Fatalf("result %+v, %v; want a correctable error that starts with /value:", res, err)
	}
	if len(got) != 0 {
		t.Fatalf("finished = %+v; want nothing handed back without a value", got)
	}
}

func TestFinishToolEndsBlockedOnARepeatedBadValue(t *testing.T) {
	output := contract.For[Remaining]()
	var got []Finished
	tool := FinishTool("coding", output, func(f Finished) { got = append(got, f) })
	bad := json.RawMessage(`{"outcome":"done","report":"## Changes\nnone","value":{"remaining":"two"}}`)
	if _, err := tool.Run(context.Background(), bad, nil); err != nil {
		t.Fatal(err)
	}
	res, err := tool.Run(context.Background(), bad, nil)
	if err != nil || res.IsError || !res.Terminate {
		t.Fatalf("result %+v, %v; want the run to end on the second identical refusal", res, err)
	}
	if len(got) != 1 || got[0].Outcome != OutcomeBlocked || got[0].Value != nil {
		t.Fatalf("finished = %+v; want one blocked finish without a value", got)
	}
	if !strings.Contains(got[0].Report, "/remaining") {
		t.Fatalf("report = %q; want the blocked report to name the refused value at /remaining", got[0].Report)
	}
}

func TestFinishToolRefusesANullValueAsNotTheOutputSchema(t *testing.T) {
	output := contract.For[Remaining]()
	var got []Finished
	tool := FinishTool("coding", output, func(f Finished) { got = append(got, f) })
	res, err := tool.Run(context.Background(), json.RawMessage(`{"outcome":"done","report":"## Changes\nnone","value":null}`), nil)
	if err != nil || !res.IsError || !strings.HasPrefix(res.Text, "/value: ") {
		t.Fatalf("result %+v, %v; want a correctable error that starts with /value: for a null value", res, err)
	}
	if len(got) != 0 {
		t.Fatalf("finished = %+v; want nothing handed back for a null value", got)
	}
}

func TestFinishToolHandsBackAValueThatMatchesTheOutputSchema(t *testing.T) {
	output := contract.For[Remaining]()
	var got []Finished
	tool := FinishTool("coding", output, func(f Finished) { got = append(got, f) })
	res, err := tool.Run(context.Background(), json.RawMessage(`{"outcome":"done","report":"## Changes\nnone","value":{"remaining":["retry the push"]}}`), nil)
	if err != nil || res.IsError {
		t.Fatalf("result %+v, %v", res, err)
	}
	if len(got) != 1 || string(got[0].Value) != `{"remaining":["retry the push"]}` {
		t.Fatalf("finished = %+v; want the value handed back as sent", got)
	}
}

func TestResultTextCarriesTheValueAndTheChecksOfTheCalledRun(t *testing.T) {
	result := &Finished{
		Workflow: "ops", Outcome: OutcomeDone, Report: "## Changes\nnginx reloaded",
		Value:  json.RawMessage(`{"next":["watch the logs"]}`),
		Checks: []Check{{Command: "go test ./...", Passed: true}, {Command: "go vet ./...", Passed: false}},
	}
	text := Return{Result: result}.ResultText()
	for _, want := range []string{`{"next":["watch the logs"]}`, "go test ./... (passed)", "go vet ./... (failed)"} {
		if !strings.Contains(text, want) {
			t.Errorf("result text lacks %q:\n%s", want, text)
		}
	}
}

func TestResultTextOmitsValueAndChecksWhenTheRunHasNone(t *testing.T) {
	text := Return{Result: &Finished{Workflow: "ops", Outcome: OutcomeDone, Report: "done"}}.ResultText()
	if strings.Contains(text, "value") || strings.Contains(text, "Checks it ran") {
		t.Fatalf("result text = %q; want no value or checks lines when the run has none", text)
	}
}

func TestBriefTextCarriesThePriorReportWhole(t *testing.T) {
	text := Brief{
		Task:    "Restart nginx on web1.",
		Context: "Only web1.",
		Prior:   &Finished{Workflow: "coding", RunID: "run-a", Outcome: OutcomeDone, Report: "## Changes\nnew config"},
		Project: "Branch main, clean.",
	}.Text()
	for _, want := range []string{"Restart nginx on web1.", "Only web1.", "run run-a of the coding workflow", "## Changes\nnew config", "Branch main, clean."} {
		if !strings.Contains(text, want) {
			t.Fatalf("brief text lacks %q:\n%s", want, text)
		}
	}
}

func TestReturnTextCarriesTheRunOnWithHowTheCallEnded(t *testing.T) {
	call := &Call{Workflow: "coding", Why: "the loader panics", Brief: Brief{Task: "fix the loader"}}
	ret := Return{
		Workflow: "ops", RunID: "ops-1",
		Brief:        Brief{Task: "fix the crash on empty config"},
		Checkpoint:   "Systems worked on: staging.",
		Conversation: "<run-so-far>\nUser: it is the staging box\n</run-so-far>",
		Call:         call,
		Result:       &Finished{Workflow: "coding", RunID: "c1", Outcome: OutcomeDone, Report: "## Changes\nloader.go", Changed: []string{"loader.go"}},
		Held:         []lease.Lease{{ID: "lease-1", Spec: lease.Spec{What: "namespace pr-1", Target: "staging"}}},
	}
	text := ret.Text()
	for _, want := range []string{"run ops-1 of the ops workflow", "fix the crash on empty config", "it is the staging box", "## Changes\nloader.go", "loader.go.", "lease-1: namespace pr-1, on staging.", "Carry on from where you called it"} {
		if !strings.Contains(text, want) {
			t.Errorf("return text lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Systems worked on") {
		t.Errorf("the checkpoint is repeated beside the conversation that holds it:\n%s", text)
	}
	lost := Return{Workflow: "ops", RunID: "ops-1", Brief: ret.Brief, Checkpoint: "Systems worked on: staging.", Call: call, Interrupted: true}.Text()
	for _, want := range []string{"daemon stopped", "Systems worked on: staging.", "call it again"} {
		if !strings.Contains(lost, want) {
			t.Errorf("a return after a restart lacks %q:\n%s", want, lost)
		}
	}
}
