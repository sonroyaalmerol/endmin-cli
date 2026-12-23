package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/transcript"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/declarative/driver"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/declarative/registry"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/home"
)

func TestDeclarativeWorkflowDiscoveryStartsSuspendsResumesAndFinishes(t *testing.T) {
	const (
		promptText = "Confirm the release notes are ready."
		task       = "check the release"
		resumed    = "release verified"
	)
	projectDir := t.TempDir()
	workflowDir := filepath.Join(projectDir, ".endmin", "workflows")
	if err := os.MkdirAll(workflowDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workflowDir, "prompt.md"), []byte(promptText), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := `document:
  dsl: 1.0.0
  name: release-check
  title: Release check
  summary: Check release readiness
do:
  - prepare:
      call: endmin:stage
      with:
        export:
          as: prepared
  - verify:
      call: endmin:stage
      with:
        prompt: ./prompt.md
`
	if err := os.WriteFile(filepath.Join(workflowDir, "release-check.workflow.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}

	reached := make(chan driver.StepRequest, 1)
	release := make(chan struct{})
	firstRunner := func(ctx context.Context, req driver.StepRequest) (driver.StepOutput, error) {
		if req.Step.Name == "prepare" {
			return driver.StepOutput{Report: "prepared"}, nil
		}
		reached <- req
		select {
		case <-release:
			return driver.StepOutput{}, errors.New("suspended run abandoned")
		case <-ctx.Done():
			return driver.StepOutput{}, ctx.Err()
		}
	}
	discovered, errs := registry.DiscoverWithOptions([]driver.Option{driver.WithStepRunner(firstRunner)}, workflowDir)
	if len(errs) != 0 {
		t.Fatalf("DiscoverWithOptions errors = %v; want none", errs)
	}
	saved := builtinTypes
	builtinTypes = buildTypes(discovered...)
	t.Cleanup(func() { builtinTypes = saved })

	typ, err := LookupType("release-check")
	if err != nil {
		t.Fatalf("LookupType(release-check) error = %v; want a discovered workflow", err)
	}
	if typ.Title != "Release check" || !strings.HasPrefix(typ.Description, "Check release readiness") || typ.Lead != spec.Orchestrator {
		t.Fatalf("type title=%q description=%q lead=%q; want the manifest title, summary and default lead", typ.Title, typ.Description, typ.Lead)
	}
	entries := make([]string, 0, len(typ.Entries))
	for _, entry := range typ.Entries {
		entries = append(entries, entry.Name)
	}
	if strings.Join(entries, ",") != "prepare,verify" {
		t.Fatalf("entries = %v; want [prepare verify]", entries)
	}
	if !slices.ContainsFunc(Types(), func(t adapter.Type) bool { return t.Name == "release-check" }) {
		t.Fatal("Types() lacks release-check; want the discovered workflow listed")
	}
	const homeLine = "- release-check (Release check): Check release readiness"
	if text := home.Type(Workflows()).Prompt.String(); !strings.Contains(text, homeLine) || !strings.Contains(text, "Entries: prepare; verify.") {
		t.Fatalf("home's routing prompt lacks the workflow line %q with its entries:\n%s", homeLine, text)
	}

	f := newFixture(t, atHome)
	if err := f.host.Input(t.Context(), "/release-check "+task, DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	var verifyReq driver.StepRequest
	testkit.WaitFor(t, 5*time.Second, func() bool {
		select {
		case verifyReq = <-reached:
			return true
		default:
			return false
		}
	}, "release-check to reach verify")
	if got := f.stackNames(); got != "home>release-check" {
		t.Fatalf("stack = %q; want home>release-check", got)
	}
	if !strings.Contains(verifyReq.Prompt, promptText) || !strings.Contains(verifyReq.Prompt, task) || !strings.Contains(verifyReq.Prompt, "prepared") {
		t.Fatalf("verify prompt = %q; want the task, the relative prompt file and the exported variable", verifyReq.Prompt)
	}

	checkpoint, err := f.host.driver.Suspend(t.Context(), adapter.Call{Workflow: "other", Why: "test suspend"})
	if err != nil {
		t.Fatalf("Suspend error = %v; want a checkpoint", err)
	}
	if !json.Valid([]byte(checkpoint)) {
		t.Fatalf("checkpoint = %q; want valid JSON", checkpoint)
	}
	cp, err := driver.UnmarshalCheckpoint(checkpoint)
	if err != nil {
		t.Fatalf("UnmarshalCheckpoint error = %v; want a readable checkpoint", err)
	}
	if cp.StepIndex != 1 || cp.StepName != "verify" || cp.Vars["prepared"] != "prepared" {
		t.Fatalf("checkpoint = %+v; want position (1, verify) with prepared=prepared", cp)
	}

	var resumedSteps []string
	var resumedReq driver.StepRequest
	resumedRunner := func(_ context.Context, req driver.StepRequest) (driver.StepOutput, error) {
		resumedSteps = append(resumedSteps, req.Step.Name)
		resumedReq = req
		return driver.StepOutput{Report: resumed}, nil
	}
	resumedTypes, errs := registry.DiscoverWithOptions([]driver.Option{driver.WithStepRunner(resumedRunner)}, workflowDir)
	if len(errs) != 0 || len(resumedTypes) != 1 {
		t.Fatalf("resumed discovery = (%d types, %v); want one type and no errors", len(resumedTypes), errs)
	}
	resumedDriver, err := resumedTypes[0].New(f.host.deps())
	if err != nil {
		t.Fatalf("New resumed driver error = %v; want a driver", err)
	}
	if err := resumedDriver.Resume(t.Context(), adapter.Return{
		Workflow:   "release-check",
		Brief:      adapter.Brief{Task: task},
		Checkpoint: checkpoint,
		Call:       &adapter.Call{Workflow: "other", Why: "test suspend"},
		Result:     &adapter.Finished{Workflow: "other", Outcome: adapter.OutcomeDone, Report: "called report"},
	}); err != nil {
		t.Fatalf("Resume error = %v; want the workflow to carry on", err)
	}
	if strings.Join(resumedSteps, ",") != "verify" {
		t.Fatalf("resumed steps = %v; want only verify from the checkpoint", resumedSteps)
	}
	if resumedReq.Vars["prepared"] != "prepared" || resumedReq.Vars["result"] != "called report" {
		t.Fatalf("resumed vars = %v; want prepared and result from checkpoint and return", resumedReq.Vars)
	}
	if !strings.Contains(resumedReq.Prompt, promptText) || !strings.Contains(resumedReq.Prompt, "called report") {
		t.Fatalf("resumed prompt = %q; want the step prompt and the called workflow report", resumedReq.Prompt)
	}

	close(release)
	testkit.WaitFor(t, 5*time.Second, func() bool {
		return f.host.homeInFront() && f.stackNames() == "home" && !f.host.queue.Busy()
	}, "home in front after the resumed workflow finished")
	items := f.host.stack.log.Items()
	last := items[len(items)-1]
	if last.Kind != transcript.Ended || last.Workflow != "release-check" || last.Outcome != string(adapter.OutcomeDone) || last.Text != resumed {
		t.Fatalf("last transcript item = %+v; want release-check ended done with %q", last, resumed)
	}
}
