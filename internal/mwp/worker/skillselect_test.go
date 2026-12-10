package worker_test

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/snry-agy/internal/mwp/modelconfig"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/skills"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/worker"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/worker/workertest"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/workflow"
)

const skillBodySentinel = "MWP-SKILL-BODY-SENTINEL-4f19"

func (e *env) installAgentSkill(t *testing.T, name, description string) string {
	t.Helper()
	dir := filepath.Join(e.agentDir, "skills", name)
	write(t, filepath.Join(dir, "SKILL.md"), "---\nname: "+name+"\ndescription: "+description+"\n---\n"+skillBodySentinel+"\n")
	return dir
}

func (e *env) useConfig(models modelconfig.Config) {
	e.agy = worker.NewAgyWorker(e.deps(models, nil, nil))
	e.impl = worker.NewImplementWorker(e.deps(models, nil, nil))
}

func (e *env) assertNoSkillBodies(t *testing.T) {
	t.Helper()
	for _, call := range e.runner.Calls() {
		for _, arg := range append(slices.Clone(call.Args), call.Opts.Env...) {
			if strings.Contains(arg, skillBodySentinel) {
				t.Fatalf("%s received a skill body: %q", call.Name, arg)
			}
		}
	}
}

func printCall(e *env, name string) (workertest.Call, bool) {
	for _, call := range e.runner.Calls() {
		if call.Name == name && slices.Contains(call.Args, "--print") {
			return call, true
		}
	}
	return workertest.Call{}, false
}

func skillConfig(mode string) modelconfig.Config {
	cfg := testPrefs()
	cfg.Skills = &modelconfig.Skills{Mode: mode}
	return cfg
}

func TestSkillsReachTheScout(t *testing.T) {
	e := newEnv(t)
	dir := e.installAgentSkill(t, "golang", "Go style, modules and tests")
	ctx := context.Background()
	e.runner.Reset()

	result, err := e.agy.Execute(ctx, worker.AgyParams{Prompt: "Map the golang retry code"}, nil)
	must(t, err)
	if result.IsError {
		t.Fatalf("scout = %+v", result)
	}
	pi, ok := e.runner.Last()
	if !ok || pi.Name != "pi" {
		t.Fatalf("scout must run through pi: %v", e.runner.Names())
	}
	if !slices.Contains(pi.Args, worker.ScoutTools) || !strings.Contains(worker.ScoutTools, "scout_skill") {
		t.Fatalf("scout tools = %q", pi.Args)
	}
	task := pi.Args[len(pi.Args)-1]
	for _, want := range []string{skills.BlockScoutEntry, "- golang: Go style, modules and tests (" + filepath.Join(dir, "SKILL.md") + ")"} {
		if !strings.Contains(task, want) {
			t.Fatalf("scout task lacks %q:\n%s", want, task)
		}
	}
	if !slices.Contains(pi.Opts.Env, "SNRY_MWP_SKILL_ROOTS="+filepath.Join(e.agentDir, "skills")) {
		t.Fatalf("scout env = %q, want the skill roots", pi.Opts.Env)
	}
	if !slices.Contains(pi.Opts.Env, "SNRY_MWP_SKILLS=golang") {
		t.Fatalf("scout env = %q, want the matched allowlist", pi.Opts.Env)
	}
	for _, flag := range []string{"--no-skills"} {
		if !slices.Contains(pi.Args, flag) {
			t.Fatalf("scout argv = %q, want %s", pi.Args, flag)
		}
	}
	e.assertNoSkillBodies(t)
}

func TestSkillsReachThePiReviewerAndDiff(t *testing.T) {
	e := newEnv(t)
	e.installAgentSkill(t, "golang", "Go style, modules and tests")
	e.stagedRun(true)
	ctx := context.Background()
	e.runner.Reset()

	result, err := e.agy.Execute(ctx, worker.AgyParams{Prompt: "Review the golang retry change", Stage: "review", RunID: runID, ReviewPaths: []string{"retry.go"}}, nil)
	must(t, err)
	if result.IsError || result.Details["model"] != "zai/glm-5.4" {
		t.Fatalf("review = %+v", result)
	}
	pi, ok := e.runner.Last()
	if !ok || pi.Name != "pi" {
		t.Fatalf("review must run through the pi reviewer: %v", e.runner.Names())
	}
	if !slices.Contains(pi.Opts.Env, "SNRY_MWP_SKILLS=golang") {
		t.Fatalf("review env = %q", pi.Opts.Env)
	}
	task := pi.Args[len(pi.Args)-1]
	block := strings.Index(task, skills.BlockScoutEntry)
	diff := strings.Index(task, "Review only the following scoped diff")
	if block < 0 || diff < 0 || block > diff {
		t.Fatalf("the skills block must come before the scoped diff:\n%s", task)
	}
	if !strings.Contains(task, filepath.Join(e.agentDir, "skills", "golang", "SKILL.md")) {
		t.Fatalf("review task = %q", task)
	}
	e.assertNoSkillBodies(t)
}

func TestSkillsReachTheAntigravityReviewer(t *testing.T) {
	e := newEnv(t)
	dir := e.installAgentSkill(t, "golang", "Go style, modules and tests")
	e.set(func() { e.geminiRemaining = 0.8 })
	ctx := context.Background()
	e.runner.Reset()

	result, err := e.agy.Execute(ctx, worker.AgyParams{Prompt: "Review the golang change", Model: "gemini-4-hydrogen-low", ReviewPaths: []string{"retry.go"}}, nil)
	must(t, err)
	if result.IsError {
		t.Fatalf("review = %+v", result)
	}
	agy, ok := e.runner.Last()
	if !ok || agy.Name != "agy" {
		t.Fatalf("antigravity review expected: %v", e.runner.Names())
	}
	prompt := agy.Args[len(agy.Args)-1]
	block := strings.Index(prompt, skills.BlockReadEntry)
	diff := strings.Index(prompt, "Review only the following scoped diff")
	if block < 0 || diff < 0 || block > diff {
		t.Fatalf("the skills block must come before the scoped diff:\n%s", prompt)
	}
	if !strings.Contains(prompt, filepath.Join(dir, "SKILL.md")) {
		t.Fatalf("review prompt = %q", prompt)
	}
	if !strings.Contains(prompt, "except scout_skill to read the listed skills") {
		t.Fatalf("scoped review must allow reading the listed skills: %q", prompt)
	}
	for _, arg := range append(agy.Args, agy.Opts.Env...) {
		if strings.Contains(arg, skillBodySentinel) {
			t.Fatalf("antigravity reviewer received a skill body: %q", arg)
		}
	}
}

func TestSkillsReachThePiImplementer(t *testing.T) {
	e := newEnv(t)
	dir := e.installAgentSkill(t, "golang", "Go style, modules and tests")
	store := workflow.New(e.agentDir)
	run := store.RunDir("run-skill1")
	write(t, filepath.Join(run, "cwd.txt"), e.repo+"\n")
	write(t, filepath.Join(run, "task.md"), "Fix the golang retry\n")
	e.set(func() {
		e.geminiRemaining = 0
		e.zaiUsed = 50
		e.piResponse = `{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"Done."}]}}`
	})
	e.runner.Handler = func(call workertest.Call) (worker.Result, error) {
		if len(call.Args) > 0 && call.Args[0] == "status" {
			return workertest.OK(""), nil
		}
		return e.exec(call)
	}
	e.runner.Reset()

	done, err := e.impl.Execute(context.Background(), worker.ImplementParams{Prompt: "Fix the retry", RunID: "run-skill1"}, nil)
	must(t, err)
	if done.IsError || done.Details["model"] != "zai/glm-5.4" {
		t.Fatalf("implementer = %+v", done)
	}
	pi, ok := printCall(e, "pi")
	if !ok {
		t.Fatalf("pi implementer expected: %v", e.runner.Names())
	}
	prompt := pi.Args[len(pi.Args)-1]
	if !strings.Contains(prompt, skills.BlockReadEntry) || !strings.Contains(prompt, filepath.Join(dir, "SKILL.md")) {
		t.Fatalf("implementer prompt = %q", prompt)
	}
	if !slices.Contains(pi.Args, "--no-skills") {
		t.Fatalf("pi argv = %q", pi.Args)
	}
	e.assertNoSkillBodies(t)
}

func TestSkillsReachTheAntigravityImplementer(t *testing.T) {
	e := newEnv(t)
	dir := e.installAgentSkill(t, "golang", "Go style, modules and tests")
	store := workflow.New(e.agentDir)
	run := store.RunDir("run-skill2")
	write(t, filepath.Join(run, "cwd.txt"), e.repo+"\n")
	write(t, filepath.Join(run, "task.md"), "Fix the golang retry\n")
	e.set(func() { e.geminiRemaining = 0.8 })
	e.runner.Handler = func(call workertest.Call) (worker.Result, error) {
		if len(call.Args) > 0 && call.Args[0] == "status" {
			return workertest.OK(""), nil
		}
		return e.exec(call)
	}
	e.runner.Reset()

	done, err := e.impl.Execute(context.Background(), worker.ImplementParams{Prompt: "Fix the retry", RunID: "run-skill2"}, nil)
	must(t, err)
	if done.IsError || done.Details["model"] != "antigravity/gemini-4-carbon-medium" {
		t.Fatalf("implementer = %+v", done)
	}
	agy, ok := printCall(e, "agy")
	if !ok {
		t.Fatalf("antigravity implementer expected: %v", e.runner.Names())
	}
	prompt := agy.Args[len(agy.Args)-1]
	if !strings.Contains(prompt, skills.BlockReadEntry) || !strings.Contains(prompt, filepath.Join(dir, "SKILL.md")) {
		t.Fatalf("implementer prompt = %q", prompt)
	}
	e.assertNoSkillBodies(t)
}

func TestSkillsFullIndexWhenNothingMatches(t *testing.T) {
	e := newEnv(t)
	dir := e.installAgentSkill(t, "golang", "Go style, modules and tests")
	ctx := context.Background()
	e.runner.Reset()

	_, err := e.agy.Execute(ctx, worker.AgyParams{Prompt: "Map the parser"}, nil)
	must(t, err)
	pi, ok := e.runner.Last()
	if !ok || pi.Name != "pi" {
		t.Fatalf("scout expected: %v", e.runner.Names())
	}
	task := pi.Args[len(pi.Args)-1]
	if !strings.Contains(task, skills.IndexScoutEntry) || !strings.Contains(task, "- golang ("+filepath.Join(dir, "SKILL.md")+")") {
		t.Fatalf("full index task = %q", task)
	}
	if slices.ContainsFunc(pi.Opts.Env, func(env string) bool { return strings.HasPrefix(env, "SNRY_MWP_SKILLS=") }) {
		t.Fatalf("a full selection must not narrow the allowlist: %q", pi.Opts.Env)
	}
}

func TestSkillsOffInjectsNothing(t *testing.T) {
	e := newEnv(t)
	e.installAgentSkill(t, "golang", "Go style, modules and tests")
	e.useConfig(skillConfig(modelconfig.SkillsOff))
	ctx := context.Background()
	e.runner.Reset()

	_, err := e.agy.Execute(ctx, worker.AgyParams{Prompt: "Map the golang parser"}, nil)
	must(t, err)
	pi, ok := e.runner.Last()
	if !ok || pi.Name != "pi" {
		t.Fatalf("scout expected: %v", e.runner.Names())
	}
	if task := pi.Args[len(pi.Args)-1]; strings.Contains(task, "Skills are installed") || strings.Contains(task, "scout_skill") {
		t.Fatalf("mode off must inject nothing: %q", task)
	}
	if slices.ContainsFunc(pi.Opts.Env, func(env string) bool {
		return strings.HasPrefix(env, "SNRY_MWP_SKILLS=") || strings.HasPrefix(env, "SNRY_MWP_SKILL_ROOTS=")
	}) {
		t.Fatalf("mode off must export no skill env: %q", pi.Opts.Env)
	}
}

func TestSkillsKeepTheSameModel(t *testing.T) {
	pick := func(t *testing.T, mode string) (string, bool) {
		t.Helper()
		e := newEnv(t)
		e.installAgentSkill(t, "golang", "Go style, modules and tests")
		e.useConfig(skillConfig(mode))
		e.set(func() {
			e.geminiRemaining = 0
			e.zaiUsed = 50
			e.piResponse = `{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"Done."}]}}`
		})
		e.runner.Handler = func(call workertest.Call) (worker.Result, error) {
			if len(call.Args) > 0 && call.Args[0] == "status" {
				return workertest.OK(""), nil
			}
			return e.exec(call)
		}
		store := workflow.New(e.agentDir)
		run := store.RunDir("run-model1")
		write(t, filepath.Join(run, "cwd.txt"), e.repo+"\n")
		write(t, filepath.Join(run, "task.md"), "Fix the golang retry\n")
		e.runner.Reset()
		done, err := e.impl.Execute(context.Background(), worker.ImplementParams{Prompt: "Fix the retry", RunID: "run-model1"}, nil)
		must(t, err)
		model, _ := done.Details["model"].(string)
		return model, done.IsError
	}
	auto, autoFailed := pick(t, modelconfig.SkillsAuto)
	off, offFailed := pick(t, modelconfig.SkillsOff)
	if auto == "" || autoFailed != offFailed || auto != off {
		t.Fatalf("model selection changed with skills: auto = %q (%v), off = %q (%v)", auto, autoFailed, off, offFailed)
	}
}
