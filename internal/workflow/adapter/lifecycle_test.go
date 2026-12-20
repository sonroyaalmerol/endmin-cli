package adapter

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestFinishToolHandsBackOnce(t *testing.T) {
	var got []Finished
	tool := FinishTool("ops", func(f Finished) { got = append(got, f) })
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
