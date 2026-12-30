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
	"sync/atomic"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/transcript"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/call"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/declared"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/home"
)

const releaseCheck = `document:
  dsl: 2.0.0
  name: release-check
  title: Release check
  summary: Check that a release is ready.
prompt: ./prompt.md
stages:
  - name: prepare
    starts: nobody listed what the release holds
    contract: List what the release holds.
    routes: {advance: verify, blocked: recover}
    handoff: {headings: [Contents]}
    tools: [read_file]
  - name: verify
    contract: Confirm that the release is ready.
    routes: {done: end, blocked: recover}
    handoff: {headings: [Verdict]}
    tools: [read_file, run_program]
`

func writeReleaseCheck(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"release-check.workflow.yaml": releaseCheck, "prompt.md": "Trust no changelog."} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAUsersWorkflowRunsThroughItsStagesAndHandsBack(t *testing.T) {
	dir := t.TempDir()
	writeReleaseCheck(t, dir)
	found, errs := declared.Discover(dir)
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	saved := builtinTypes
	builtinTypes = buildTypes(found...)
	t.Cleanup(func() { builtinTypes = saved })
	const homeLine = "- release-check (Release check): Check that a release is ready."
	if text := home.Type(Workflows()).Prompt.String(); !strings.Contains(text, homeLine) || !strings.Contains(text, "Entries: prepare, when nobody listed what the release holds; verify.") {
		t.Fatalf("home's prompt lacks %q with its entries:\n%s", homeLine, text)
	}

	f := newFixture(t, atHome)
	host := f.host
	var calls atomic.Int32
	f.fake.SetScript(testkit.Script{Delay: 5 * time.Millisecond, PromptHook: func(ctx context.Context, _ acp.PromptParams) {
		marker, ok := workflow.StageMarker(host)
		if !ok || marker.Workflow != "release-check" || host.homeInFront() {
			return
		}
		calls.Add(1)
		markdown, outcome := "## Contents\n\nOne fix.\n", "advance"
		if marker.Stage == 1 {
			markdown, outcome = "## Verdict\n\nReady to ship.\n", "done"
		}
		result, err := testkit.CallBridge(ctx, host.bridge.Path, host.bridge.Token, "workflow_handoff", map[string]any{"markdown": markdown, "outcome": outcome})
		if err == nil && result.IsError {
			err = errors.New(result.Text)
		}
		f.errs.Add(err)
	}})
	if err := host.Input(t.Context(), "/release-check check the release", DeliverAsFollowUp); err != nil {
		t.Fatal(err)
	}
	testkit.WaitFor(t, 10*time.Second, func() bool {
		return f.errs.First() != nil || calls.Load() == 2 && host.homeInFront() && !host.queue.Busy()
	}, "the workflow to end and home to take over")
	if err := f.errs.First(); err != nil {
		t.Fatal(err)
	}
	items := host.stack.log.Items()
	last := items[len(items)-1]
	if last.Kind != transcript.Ended || last.Workflow != "release-check" || last.Outcome != string(adapter.OutcomeDone) || !strings.Contains(last.Text, "Ready to ship.") {
		t.Fatalf("last transcript item = %+v, want release-check done with its last handoff", last)
	}
	prompts := strings.Join(testkit.PromptTexts(f.fake.Prompts()), "\n")
	for _, want := range []string{"List what the release holds.", "Confirm that the release is ready.", "One fix.", "check the release"} {
		if !strings.Contains(prompts, want) {
			t.Fatalf("the stages were not told %q:\n%s", want, prompts)
		}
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
	if err := os.MkdirAll(driverDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeReleaseCheck(t, workflowDir)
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
	found, err := run.host.LookupType(declaredName)
	if err != nil {
		t.Fatalf("LookupType(%s) error = %v; want the project's workflow", declaredName, err)
	}
	if found.Title != declaredTitle {
		t.Fatalf("LookupType(%s).Title = %q; want %q", declaredName, found.Title, declaredTitle)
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
	if err := os.MkdirAll(driverDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeReleaseCheck(t, workflowDir)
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
	found, err := run.host.LookupType(declaredName)
	if err != nil {
		t.Fatalf("LookupType(%s) error = %v; want the project's workflow", declaredName, err)
	}
	if found.Title != declaredTitle {
		t.Fatalf("LookupType(%s).Title = %q; want %q", declaredName, found.Title, declaredTitle)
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
	if err := os.MkdirAll(driverDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeReleaseCheck(t, workflowDir)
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
