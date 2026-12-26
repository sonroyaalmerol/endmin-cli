package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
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
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/call"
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

const allowProjectDriversEnv = "ENDMIN_ALLOW_PROJECT_DRIVERS"

func TestProjectManifestsLoadForTheSessionDirectory(t *testing.T) {
	const (
		declaredName  = "release-check"
		declaredTitle = "Release check"
		driverName    = "deploy"
		driverTitle   = "Deploy"
	)
	t.Setenv("HOME", t.TempDir())
	t.Setenv(allowProjectDriversEnv, "1")
	project := t.TempDir()
	workflowDir := filepath.Join(project, ".endmin", "workflows")
	driverDir := filepath.Join(project, ".endmin", "drivers")
	if err := os.MkdirAll(workflowDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(driverDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "document:\n  dsl: 1.0.0\n  name: release-check\n  title: Release check\ndo:\n  - verify:\n      call: endmin:stage\n"
	if err := os.WriteFile(filepath.Join(workflowDir, "release-check.workflow.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	driver := "name: deploy\ntitle: Deploy\ncommand: echo\n"
	if err := os.WriteFile(filepath.Join(driverDir, "deploy.driver.yaml"), []byte(driver), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	c, _ := newScratchCore(t)
	run, err := c.StartRun(t.Context(), Task{Text: "check the release", Cwd: project})
	if err != nil {
		t.Fatalf("StartRun error = %v; want a run whose session cwd is %s", err, project)
	}
	declared, err := run.host.LookupType(declaredName)
	if err != nil {
		t.Fatalf("LookupType(%s) error = %v; want the project's declarative workflow", declaredName, err)
	}
	if declared.Title != declaredTitle {
		t.Fatalf("LookupType(%s).Title = %q; want %q", declaredName, declared.Title, declaredTitle)
	}
	external, err := run.host.LookupType(driverName)
	if err != nil {
		t.Fatalf("LookupType(%s) error = %v; want the project's driver", driverName, err)
	}
	if external.Title != driverTitle {
		t.Fatalf("LookupType(%s).Title = %q; want %q", driverName, external.Title, driverTitle)
	}
	enum := workflowStartEnum(t, run.host)
	for _, name := range []string{declaredName, driverName} {
		if !slices.Contains(enum, name) {
			t.Fatalf("workflow_start enum = %v; want it to list %q", enum, name)
		}
	}
}

func TestProjectDriverIsIgnoredWithoutOptIn(t *testing.T) {
	const (
		declaredName  = "release-check"
		declaredTitle = "Release check"
		driverName    = "deploy"
	)
	t.Setenv("HOME", t.TempDir())
	t.Setenv(allowProjectDriversEnv, "")
	project := t.TempDir()
	workflowDir := filepath.Join(project, ".endmin", "workflows")
	driverDir := filepath.Join(project, ".endmin", "drivers")
	if err := os.MkdirAll(workflowDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(driverDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "document:\n  dsl: 1.0.0\n  name: release-check\n  title: Release check\ndo:\n  - verify:\n      call: endmin:stage\n"
	if err := os.WriteFile(filepath.Join(workflowDir, "release-check.workflow.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	driver := "name: deploy\ntitle: Deploy\ncommand: echo\n"
	if err := os.WriteFile(filepath.Join(driverDir, "deploy.driver.yaml"), []byte(driver), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	c, _ := newScratchCore(t)
	run, err := c.StartRun(t.Context(), Task{Text: "check the release", Cwd: project})
	if err != nil {
		t.Fatalf("StartRun error = %v; want a run whose session cwd is %s", err, project)
	}
	declared, err := run.host.LookupType(declaredName)
	if err != nil {
		t.Fatalf("LookupType(%s) error = %v; want the project's declarative workflow", declaredName, err)
	}
	if declared.Title != declaredTitle {
		t.Fatalf("LookupType(%s).Title = %q; want %q", declaredName, declared.Title, declaredTitle)
	}
	if _, err := run.host.LookupType(driverName); !errors.Is(err, ErrUnknownType) {
		t.Fatalf("LookupType(%s) error = %v; want %v when %s is unset", driverName, err, ErrUnknownType, allowProjectDriversEnv)
	}
	enum := workflowStartEnum(t, run.host)
	if !slices.Contains(enum, declaredName) || slices.Contains(enum, driverName) {
		t.Fatalf("workflow_start enum = %v; want %q listed and %q absent when %s is unset", enum, declaredName, driverName, allowProjectDriversEnv)
	}
}

func TestDaemonCwdProjectManifestsStayOutOfOtherSessions(t *testing.T) {
	const (
		declaredName = "release-check"
		driverName   = "deploy"
	)
	t.Setenv("HOME", t.TempDir())
	t.Setenv(allowProjectDriversEnv, "1")
	project := t.TempDir()
	workflowDir := filepath.Join(project, ".endmin", "workflows")
	driverDir := filepath.Join(project, ".endmin", "drivers")
	if err := os.MkdirAll(workflowDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(driverDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "document:\n  dsl: 1.0.0\n  name: release-check\n  title: Release check\ndo:\n  - verify:\n      call: endmin:stage\n"
	if err := os.WriteFile(filepath.Join(workflowDir, "release-check.workflow.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	driver := "name: deploy\ntitle: Deploy\ncommand: echo\n"
	if err := os.WriteFile(filepath.Join(driverDir, "deploy.driver.yaml"), []byte(driver), 0o600); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	t.Chdir(project)
	saved := builtinTypes
	builtinTypes = discoverBuiltins()
	t.Cleanup(func() { builtinTypes = saved })
	c, _ := newScratchCore(t)
	elsewhere, err := c.StartRun(t.Context(), Task{Text: "check the release", Cwd: other})
	if err != nil {
		t.Fatalf("StartRun error = %v; want a session in %s", err, other)
	}
	for _, name := range []string{declaredName, driverName} {
		if _, err := elsewhere.host.LookupType(name); !errors.Is(err, ErrUnknownType) {
			t.Fatalf("LookupType(%s) error = %v; want %v in a session outside the daemon's project directory", name, err, ErrUnknownType)
		}
	}
	inside, err := c.StartRun(t.Context(), Task{Text: "check the release", Cwd: project})
	if err != nil {
		t.Fatalf("StartRun error = %v; want a session in %s", err, project)
	}
	for _, name := range []string{declaredName, driverName} {
		if _, err := inside.host.LookupType(name); err != nil {
			t.Fatalf("LookupType(%s) error = %v; want the project's %s", name, err, name)
		}
	}
}

func TestInvalidManifestIsLoggedOnStartRun(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	broken := filepath.Join(home, ".endmin-cli", "workflows", "broken.workflow.yaml")
	if err := os.MkdirAll(filepath.Dir(broken), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(broken, []byte("document: [unclosed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	var logged bytes.Buffer
	c, _ := newScratchCore(t, WithLogger(slog.New(slog.NewTextHandler(&logged, nil))))
	if _, err := c.StartRun(t.Context(), Task{Text: "check the release", Cwd: t.TempDir()}); err != nil {
		t.Fatalf("StartRun error = %v; want a run that logs the broken manifest", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := c.Close(ctx); err != nil {
		t.Fatalf("Close error = %v; want nil", err)
	}
	if !strings.Contains(logged.String(), filepath.Base(broken)) {
		t.Fatalf("logs = %q; want the broken manifest %q logged", logged.String(), filepath.Base(broken))
	}
}

func workflowStartEnum(t *testing.T, h *Host) []string {
	t.Helper()
	for _, tool := range h.describe().Tools {
		if tool.Name != call.Name {
			continue
		}
		var schema struct {
			Properties struct {
				Workflow struct {
					Enum []string `json:"enum"`
				} `json:"workflow"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(tool.Parameters, &schema); err != nil {
			t.Fatalf("workflow_start schema: %v", err)
		}
		return schema.Properties.Workflow.Enum
	}
	t.Fatalf("home's tools lack %s", call.Name)
	return nil
}
