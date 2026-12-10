package agyhost_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/agyhost"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/assets"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker/workertest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/mcp"
)

const (
	startPrompt     = "Refactor the scheduler to inject a clock and add deterministic tests."
	scoutReceiptID  = "0e9a3e8c-c353-4848-9ac6-72f61b9c3079"
	instructionsSep = "\n\n" + agyhost.InstructionsHeading + "\n\n"
)

type fixture struct {
	t        *testing.T
	ctx      context.Context
	stateDir string
	repo     string
	roots    map[string]string
	runner   *workertest.Runner
	log      *bytes.Buffer
	store    workflow.Store
}

type savedSession struct {
	SessionID string         `json:"sessionId"`
	Cwd       string         `json:"cwd"`
	Entries   []ports.Entry  `json:"entries"`
	Nudges    map[string]int `json:"nudges"`
	Active    []string       `json:"active"`
}

func handoffDoc(stage int, body string) string {
	parts := []string{}
	for _, heading := range handoffHeadings(stage) {
		parts = append(parts, "## "+heading+"\n"+body)
	}
	return strings.Join(parts, "\n\n")
}

func handoffHeadings(stage int) []string {
	switch stage {
	case workflow.StageResearch:
		return []string{"Findings", "Evidence", "Open questions"}
	case workflow.StageDesign:
		return []string{"Approach", "Alternatives", "Risks", "Acceptance criteria"}
	case workflow.StagePlan:
		return []string{"Steps", "Verification", "Risks"}
	case workflow.StageExecute:
		return []string{"Changes", "Checks", "Deviations", "Remaining risks"}
	}
	return nil
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	stateDir := t.TempDir()
	sub, err := fs.Sub(assets.Files(), "workflows/endmin")
	must(t, err)
	must(t, os.CopyFS(filepath.Join(stateDir, "workflows", "workflow"), sub))
	repo := initRepo(t)
	f := &fixture{t: t, ctx: context.Background(), stateDir: stateDir, repo: repo, roots: map[string]string{repo: repo}, runner: &workertest.Runner{}, log: &bytes.Buffer{}, store: workflow.New(stateDir)}
	f.runner.Handler = f.route
	return f
}

func (f *fixture) route(call workertest.Call) (worker.Result, error) {
	switch {
	case call.Name == "git" && slices.Equal(call.Args, []string{"rev-parse", "--show-toplevel"}):
		if root := f.toplevel(call.Opts.Cwd); root != "" {
			return workertest.OK(root), nil
		}
		return worker.Result{Code: 1, Stderr: "not a git repository: " + call.Opts.Cwd}, nil
	case call.Name == "git" && slices.Equal(call.Args, []string{"rev-parse", "--verify", "HEAD"}):
		return workertest.OK(""), nil
	}
	return worker.Result{Code: 1, Stderr: "unexpected " + call.Name}, nil
}

func (f *fixture) toplevel(cwd string) string {
	for dir := cwd; ; dir = filepath.Dir(dir) {
		if root := f.roots[dir]; root != "" {
			return root
		}
		if filepath.Dir(dir) == dir {
			return ""
		}
	}
}

func (f *fixture) options(cwd string) agyhost.Options {
	return agyhost.Options{
		StateDir: f.stateDir,
		Cwd:      cwd,
		Home:     f.stateDir,
		Getenv:   func(string) string { return "" },
		Runner:   f.runner,
		Doer:     failDoer{},
		Log:      f.log,
	}
}

func (f *fixture) host(cwd string) (*agyhost.Host, *agyhost.Handler) {
	f.t.Helper()
	host, err := agyhost.NewEngine(f.ctx, f.options(cwd))
	must(f.t, err)
	host.Engine.OnSessionStart(f.ctx)
	return host, agyhost.NewHandler(host, host.Engine)
}

func (f *fixture) start() (*agyhost.Host, *agyhost.Handler) {
	f.t.Helper()
	return f.host(f.repo)
}

func (f *fixture) call(h mcp.Handler, tool, params string) (string, bool) {
	f.t.Helper()
	res, err := h.Call(f.ctx, tool, json.RawMessage(params), nil)
	must(f.t, err)
	return res.Text, res.IsError
}

func (f *fixture) startResearch(h *agyhost.Handler) string {
	f.t.Helper()
	text, isError := f.call(h, "workflow_start", fmt.Sprintf(`{"task":%q}`, startPrompt))
	if isError {
		f.t.Fatalf("workflow_start failed: %s", text)
	}
	id := f.runID()
	want := "Opening a fresh Research session when this turn settles." + instructionsSep + f.kickoff(id, workflow.StageResearch)
	if text != want {
		f.t.Fatalf("workflow_start text = %q\nwant %q", text, want)
	}
	return id
}

func (f *fixture) kickoff(id string, stage int) string {
	paths := []string{"01_research/CONTEXT.md", "02_design/CONTEXT.md", "03_plan/CONTEXT.md", "04_execute/CONTEXT.md"}
	prior := ""
	if stage > 0 {
		prior = "; previous handoff: " + f.store.ArtifactPath(id, stage-1)
	}
	knowledge := ""
	if stage >= workflow.StageDesign {
		index := filepath.Join(f.store.RunDir(id), "knowledge", "index.md")
		if _, err := f.store.Stat(index); err == nil {
			knowledge = fmt.Sprintf(workflow.KickoffKnowledgeFmt, index) + " "
		}
	}
	return fmt.Sprintf("Endmin %s (%s). Read this stage contract: %s. Task: %s%s. %s%s",
		workflow.Stages[stage].Label, id,
		filepath.Join(f.stateDir, "workflows", "workflow", "stages", paths[stage]),
		filepath.Join(f.store.RunDir(id), "task.md"),
		prior,
		knowledge,
		fmt.Sprintf(workflow.KickoffStoreFmt, filepath.Join(f.stateDir, "workflows", "workflow"))+" "+workflow.KickoffTail+" "+strings.Join(modelconfig.Config{}.PresetFor("antigravity", "gemini").KickoffExtra, " "),
	)
}

func taskJSON(task string) string {
	return fmt.Sprintf(`{"task":%q}`, task)
}

func replyPausing(stage string) string {
	return fmt.Sprintf(engine.ReplyPausingFmt, stage)
}

func (f *fixture) runID() string {
	f.t.Helper()
	runs, err := f.store.ReadDir(f.store.RunsDir())
	must(f.t, err)
	if len(runs) != 1 {
		f.t.Fatalf("runs = %v, want exactly one", runs)
	}
	return runs[0].Name()
}

func (f *fixture) receipt(host *agyhost.Host, id, stage, artifact string) {
	f.t.Helper()
	host.AppendEntry(workflow.WorkerReceiptType, map[string]any{"runId": id, "stage": stage, "artifact": artifact, "model": "zai/glm-5.3-flash"})
}

func (f *fixture) discover(host *agyhost.Host, id string) {
	f.t.Helper()
	dir := f.store.StageOutput(id, workflow.StageResearch)
	artifact := filepath.Join(dir, "scout-"+scoutReceiptID+".md")
	must(f.t, f.store.WriteFile(artifact, []byte("# Scout\n"), 0o600))
	f.receipt(host, id, "discover", artifact)
}

func (f *fixture) state(id string) workflow.State {
	f.t.Helper()
	st, err := f.store.ReadState(id)
	must(f.t, err)
	return st
}

func (f *fixture) saved(host *agyhost.Host) savedSession {
	f.t.Helper()
	data, err := os.ReadFile(host.SessionPath())
	must(f.t, err)
	var st savedSession
	must(f.t, json.Unmarshal(data, &st))
	return st
}

func (f *fixture) expectActive(host *agyhost.Host, want ...string) {
	f.t.Helper()
	if got := host.Active(); !slices.Equal(got, want) {
		f.t.Fatalf("active tools = %q, want %q", got, want)
	}
}

func (f *fixture) expectStatus(host *agyhost.Host, text string) {
	f.t.Helper()
	statuses := host.Statuses()
	if len(statuses) == 0 || statuses[len(statuses)-1] != (agyhost.Status{Key: workflow.StatusKey, Text: text}) {
		f.t.Fatalf("last status = %+v, want %q", statuses, text)
	}
}

func (f *fixture) expectFile(path, content string) {
	f.t.Helper()
	data, err := f.store.ReadFile(path)
	must(f.t, err)
	if string(data) != content {
		f.t.Fatalf("%s = %q, want %q", filepath.Base(path), data, content)
	}
}

type failDoer struct{}

func (failDoer) Do(*http.Request) (*http.Response, error) {
	return nil, errors.New("network is unavailable in tests")
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func initRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	must(t, os.WriteFile(filepath.Join(repo, "retry.go"), []byte("package retry\n"), 0o600))
	git(t, repo, "add", "-A")
	git(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "init")
	return repo
}
