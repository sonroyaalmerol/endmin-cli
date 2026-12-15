package spec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type memFiles struct {
	mu    sync.Mutex
	files map[string][]byte
	modes map[string]fs.FileMode
}

func newMemFiles() *memFiles {
	return &memFiles{files: map[string][]byte{}, modes: map[string]fs.FileMode{}}
}

func (m *memFiles) ReadFile(path string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.files[path]
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
	}
	return bytes.Clone(data), nil
}

func (m *memFiles) WriteFile(path string, data []byte, perm fs.FileMode) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files[path] = bytes.Clone(data)
	m.modes[path] = perm
	return nil
}

func (m *memFiles) Stat(path string) (fs.FileInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.files[path]
	if !ok {
		return nil, &fs.PathError{Op: "stat", Path: path, Err: fs.ErrNotExist}
	}
	return memInfo{name: filepath.Base(path), size: int64(len(data)), mode: m.modes[path]}, nil
}

func (m *memFiles) content(path string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.files[path]
	return string(data), ok
}

type memInfo struct {
	name string
	size int64
	mode fs.FileMode
}

func (i memInfo) Name() string       { return i.name }
func (i memInfo) Size() int64        { return i.size }
func (i memInfo) Mode() fs.FileMode  { return i.mode }
func (i memInfo) ModTime() time.Time { return time.Time{} }
func (i memInfo) IsDir() bool        { return false }
func (i memInfo) Sys() any           { return nil }

func TestAcceptAndLoadThroughInjectedFiles(t *testing.T) {
	files := newMemFiles()
	run := &StageRun{Dir: t.TempDir(), Graph: MainStageGraph(), Files: files}
	schema := mustSchema(t, StageResearch)
	markdown := validMarkdown(schema)
	violations, path, err := run.Accept(StageOutput{Stage: StageResearch, Outcome: OutcomeAdvance, Markdown: markdown})
	if err != nil {
		t.Fatal(err)
	}
	if len(violations) != 0 {
		t.Fatalf("violations = %+v", violations)
	}
	wantPath := filepath.Join(run.Dir, "01_research", "output", "research.md")
	if path != wantPath {
		t.Fatalf("path = %q, want %q", path, wantPath)
	}
	body, ok := files.content(wantPath)
	if !ok {
		t.Fatal("accepted output was not written through the injected files")
	}
	if body != strings.TrimSpace(markdown)+"\n" {
		t.Fatalf("body = %q", body)
	}
	outcome, ok := files.content(wantPath + outcomeFileSuffix)
	if !ok || outcome != string(OutcomeAdvance)+"\n" {
		t.Fatalf("outcome sidecar = %q, %v", outcome, ok)
	}
	loaded, err := run.Load(StageResearch)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Stage != StageResearch || loaded.Outcome != OutcomeAdvance {
		t.Fatalf("loaded = %+v", loaded)
	}
	if loaded.Markdown != body {
		t.Fatalf("markdown = %q, want %q", loaded.Markdown, body)
	}
	if _, err := os.Stat(filepath.Join(run.Dir, "01_research")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("injected writes reached the operating system: %v", err)
	}
}

func TestInjectedFilesMissingOutput(t *testing.T) {
	files := newMemFiles()
	run := &StageRun{Dir: t.TempDir(), Graph: MainStageGraph(), Files: files}
	if _, err := run.Load(StageResearch); !errors.Is(err, ErrMissingOutput) {
		t.Fatalf("error = %v, want %v", err, ErrMissingOutput)
	}
	path, err := run.OutputPath(StageResearch)
	if err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile(path, []byte("## Evidence\n\nProse.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run.Load(StageResearch); !errors.Is(err, ErrInvalidOutput) {
		t.Fatalf("no sidecar: error = %v, want %v", err, ErrInvalidOutput)
	}
	if err := files.WriteFile(path+outcomeFileSuffix, []byte("advance\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run.Load(StageResearch); !errors.Is(err, ErrInvalidOutput) {
		t.Fatalf("missing headings: error = %v, want %v", err, ErrInvalidOutput)
	}
}

func TestInputStringGolden(t *testing.T) {
	in := StageInput{
		Task: "  rewrite the retry loop  ",
		Prev: []StageRef{
			{Stage: StageResearch, Path: "/runs/run-a/01_research/output/research.md"},
			{Stage: StageDesign, Path: "/runs/run-a/02_design/output/design.md"},
		},
		Notes:     []string{" add retry tests ", "", "  "},
		Overrides: "  no commits  ",
	}
	want := strings.Join([]string{
		"Task: rewrite the retry loop",
		"Previous outputs:",
		"- research: /runs/run-a/01_research/output/research.md",
		"- design: /runs/run-a/02_design/output/design.md",
		"Notes:",
		"- add retry tests",
		"Overrides:",
		"no commits",
	}, "\n")
	if got := in.String(); got != want {
		t.Fatalf("String() mismatch\ngot:  %q\nwant: %q", got, want)
	}
	if again := in.String(); again != want {
		t.Fatalf("String() is not deterministic: %q", again)
	}
}

func TestInputStringOmitsEmptySections(t *testing.T) {
	want := "Task: audit the scheduler"
	if got := (StageInput{Task: " audit the scheduler "}).String(); got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
	in := StageInput{Task: "x", Notes: []string{"  ", ""}, Overrides: " \t\n"}
	if got := in.String(); got != "Task: x" {
		t.Fatalf("String() = %q, want %q", got, "Task: x")
	}
}

func TestInputStringListsPathsOnly(t *testing.T) {
	in := StageInput{
		Task: "continue",
		Prev: []StageRef{{Stage: StagePlan, Path: "/runs/run-b/03_plan/output/plan.md"}},
	}
	got := in.String()
	if strings.Contains(got, "##") || strings.Contains(got, "Steps") {
		t.Fatalf("String() leaked handoff content: %q", got)
	}
	if !strings.Contains(got, "/runs/run-b/03_plan/output/plan.md") {
		t.Fatalf("String() dropped the previous output path: %q", got)
	}
}

type acceptKey struct {
	from    StageID
	outcome Outcome
}

func TestMainGraphRoutesEveryVerdictAndOutcome(t *testing.T) {
	graph := MainStageGraph()
	accept := map[acceptKey]StageID{
		{StageResearch, OutcomeAdvance}: StageDesign,
		{StageResearch, OutcomeFast}:    StageExecute,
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
			for _, outcome := range []Outcome{OutcomeAdvance, OutcomeFast, OutcomeDone, OutcomeBlocked, OutcomeApprove, OutcomeChanges} {
				want, wantErr := expectedMainRoute(graph, accept, stage, verdict, outcome)
				got, err := graph.Next(stage, verdict, outcome)
				assertRoute(t, stage, verdict, outcome, got, err, want, wantErr)
			}
		}
	}
}

func expectedMainRoute(graph StageGraph, accept map[acceptKey]StageID, from StageID, verdict Verdict, outcome Outcome) (StageID, error) {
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
	graph := MainStageGraph()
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
	graphs := map[StageID]StageGraph{
		StageResearch: MainStageGraph(),
		StageDesign:   MainStageGraph(),
		StagePlan:     MainStageGraph(),
		StageExecute:  MainStageGraph(),
	}
	for stage, graph := range graphs {
		schema, ok := LookupSchema(stage)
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
			allowed := slices.Contains(schema.Outcomes, edge.On)
			if !allowed {
				t.Errorf("%s has a %q edge but its schema does not allow that outcome", stage, edge.On)
			}
		}
	}
}

type plainModels struct{}

func (plainModels) Current() *Current { return nil }

func (plainModels) Find(provider, id string) (ModelRef, bool) { return ModelRef{}, false }

func (plainModels) SetModel(ModelRef) bool { return false }

func (plainModels) SetThinking(string) {}

func (plainModels) APIKey(context.Context, string) (string, error) { return "", nil }

func (plainModels) Available(context.Context) ([]Model, error) { return nil, nil }

func (plainModels) Complete(context.Context, CompleteRequest) (CompleteResponse, error) {
	return CompleteResponse{}, nil
}

type infoModels struct {
	plainModels
	info func() (ModelInfo, bool)
}

func (m infoModels) Info(string, string) (ModelInfo, bool) { return m.info() }

var (
	_ Models      = plainModels{}
	_ Models      = infoModels{}
	_ ModelInfoer = infoModels{}
)

func TestCapMaxTokens(t *testing.T) {
	var plain Models = plainModels{}
	if _, ok := plain.(ModelInfoer); ok {
		t.Fatal("plainModels must not implement ModelInfoer")
	}
	report := func(info ModelInfo, ok bool) Models {
		return infoModels{info: func() (ModelInfo, bool) { return info, ok }}
	}
	for _, tc := range []struct {
		name   string
		models Models
		want   int
	}{
		{"nil models", nil, 6144},
		{"no info", plain, 6144},
		{"info not ok", report(ModelInfo{MaxTokens: 1000}, false), 6144},
		{"zero limit", report(ModelInfo{}, true), 6144},
		{"smaller limit", report(ModelInfo{MaxTokens: 1000}, true), 1000},
		{"larger limit", report(ModelInfo{MaxTokens: 100000}, true), 6144},
		{"context window smaller", report(ModelInfo{ContextWindow: 2048}, true), 2048},
		{"context window larger", report(ModelInfo{ContextWindow: 200000}, true), 6144},
		{"zero max tokens keeps the window", report(ModelInfo{MaxTokens: 0, ContextWindow: 4096}, true), 4096},
		{"both bounds apply", report(ModelInfo{MaxTokens: 12000, ContextWindow: 4096}, true), 4096},
		{"negative bounds are ignored", report(ModelInfo{MaxTokens: -1, ContextWindow: -1}, true), 6144},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ref := ModelRef{Provider: "zai", ID: "glm-5.4"}
			if got := CapMaxTokens(tc.models, ref, 6144); got != tc.want {
				t.Fatalf("CapMaxTokens(%T) = %d, want %d", tc.models, got, tc.want)
			}
		})
	}
}

func TestEstimateCost(t *testing.T) {
	info := ModelInfo{CostIn: 3, CostOut: 15, CacheRead: 0.3, CacheWrite: 3.75}
	for _, tc := range []struct {
		name                            string
		prompt, completion, read, write int64
		info                            ModelInfo
		want                            float64
	}{
		{name: "uncached prompt and completion", prompt: 1_000_000, completion: 1_000_000, info: info, want: 3 + 15},
		{name: "cache read is billed at its own rate", prompt: 1_000_000, read: 1_000_000, info: info, want: 0.3},
		{name: "cache write is billed at its own rate", prompt: 1_000_000, write: 1_000_000, info: info, want: 3.75},
		{name: "mixed prompt", prompt: 1_000_000, read: 400_000, write: 100_000, completion: 1_000, info: info,
			want: 0.5*3 + 0.4*0.3 + 0.1*3.75 + 0.001*15},
		{name: "a write rate of zero falls back to the input rate", prompt: 1_000_000, write: 1_000_000,
			info: ModelInfo{CostIn: 2, CostOut: 8}, want: 2},
		{name: "cache counts above the prompt are clamped", prompt: 100, read: 500, write: 500, info: info,
			want: 0.0001 * 0.3},
		{name: "negative counts are clamped to zero", prompt: -5, completion: -1, read: -9, info: info, want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.info.EstimateCost(tc.prompt, tc.completion, tc.read, tc.write)
			if diff := got - tc.want; diff > 1e-9 || diff < -1e-9 {
				t.Fatalf("EstimateCost = %v, want %v", got, tc.want)
			}
		})
	}
}

func selectFixtures() []Skill {
	return []Skill{
		{Name: "golang", Description: "Go style, modules and tests", Path: "/skills/golang/SKILL.md", Dir: "/skills/golang"},
		{Name: "react", Description: "React components and hooks", Path: "/skills/react/SKILL.md", Dir: "/skills/react"},
		{Name: "sql-schema", Description: "SQL tables and migrations", Path: "/skills/sql-schema/SKILL.md", Dir: "/skills/sql-schema"},
	}
}

func TestSelectRanksLexicallyInEveryMode(t *testing.T) {
	all := selectFixtures()
	prompt := "golang react sql schema work"
	cands := SkillLexical(prompt, all, selectCandidates)
	if len(cands) < 2 {
		t.Fatalf("fixtures must match the prompt: %v", names(cands))
	}
	for _, mode := range []string{"", SkillsAuto, SkillsLexical} {
		sel := SkillSelect(prompt, all, SkillsConfig{Mode: mode, Max: 2})
		if sel.Source != SkillSourceFallback || sel.Full {
			t.Fatalf("mode %q selection = %+v", mode, sel)
		}
		if len(sel.Skills) != 2 || sel.Skills[0].Name != cands[0].Name || sel.Skills[1].Name != cands[1].Name {
			t.Fatalf("mode %q skills = %v, want %v", mode, names(sel.Skills), names(cands[:2]))
		}
	}
	sel := SkillSelect(prompt, all, SkillsConfig{Mode: SkillsAuto, Max: 5})
	if len(sel.Skills) != len(cands) {
		t.Fatalf("skills = %v, want %v", names(sel.Skills), names(cands))
	}
}

func TestSelectOffAndEmpty(t *testing.T) {
	all := selectFixtures()
	off := SkillSelect("golang work", all, SkillsConfig{Mode: SkillsOff, Max: 5})
	if off.Source != SkillSourceOff || off.Full || len(off.Skills) != 0 {
		t.Fatalf("off = %+v", off)
	}
	empty := SkillSelect("work", nil, SkillsConfig{Mode: SkillsAuto, Max: 5})
	if empty.Source != SkillSourceOff || empty.Full || len(empty.Skills) != 0 {
		t.Fatalf("no installed skills = %+v", empty)
	}
}

func TestSelectFullIndexWithoutMatches(t *testing.T) {
	all := selectFixtures()
	full := SkillSelect("zzz qqq", all, SkillsConfig{Mode: SkillsAuto, Max: 5})
	if full.Source != SkillSourceFallback || !full.Full || len(full.Skills) != len(all) {
		t.Fatalf("a prompt without matches gets the full index: %+v", full)
	}
}

func TestSelectHonorsTheMax(t *testing.T) {
	all := selectFixtures()
	sel := SkillSelect("golang react sql schema work", all, SkillsConfig{Mode: SkillsAuto, Max: 1})
	if len(sel.Skills) != 1 {
		t.Fatalf("max=1 skills = %v", names(sel.Skills))
	}
	sel = SkillSelect("golang react sql schema work", all, SkillsConfig{Mode: SkillsAuto, Max: 0})
	if len(sel.Skills) != len(SkillLexical("golang react sql schema work", all, selectCandidates)) {
		t.Fatalf("max=0 skills = %v, want no cap", names(sel.Skills))
	}
}

const agyListing = "gemini-4-hydrogen-low\tGemini 4 Hydrogen (Low)\ngemini-4-carbon-medium\tGemini 4 Carbon (Medium)\n"

type agyRunner struct {
	calls int
	out   CommandOutput
	err   error
}

func (r *agyRunner) RunCommand(ctx context.Context, name string, args []string) (CommandOutput, error) {
	r.calls++
	if err := ctx.Err(); err != nil {
		return CommandOutput{}, err
	}
	if name != "agy" || !slices.Equal(args, []string{"models"}) {
		return CommandOutput{}, errors.New("unexpected command " + name)
	}
	return r.out, r.err
}

func TestParseAgyModelsReadsTabSeparatedLines(t *testing.T) {
	stdout := "Fetching available models...\n" + agyListing + "\r\n  \t  \n" +
		"gemini-4-carbon-medium\tGemini 4 Carbon (Medium) again\r\n" +
		"no tab here\n" +
		"\tMissing id\n" +
		"has space\tName\n" +
		"gemini-pro-orchestrator\t  Orchestrator (Carbon)  \n"
	got := ParseAgyModels(stdout)
	want := []Model{
		{Provider: DriverProvider, ID: "gemini-4-hydrogen-low", Name: "Gemini 4 Hydrogen (Low)", ProviderName: AgyProviderName},
		{Provider: DriverProvider, ID: "gemini-4-carbon-medium", Name: "Gemini 4 Carbon (Medium)", ProviderName: AgyProviderName},
		{Provider: DriverProvider, ID: "gemini-pro-orchestrator", Name: "Orchestrator (Carbon)", ProviderName: AgyProviderName},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("ParseAgyModels = %+v\nwant %+v", got, want)
	}
	if got := ParseAgyModels(""); got != nil {
		t.Fatalf("ParseAgyModels(empty) = %+v, want nil", got)
	}
	if got := ParseAgyModels("name-only"); got != nil {
		t.Fatalf("a line without a tab is not a model: %+v", got)
	}
}

func TestAgyModelsRunsTheCommandOnce(t *testing.T) {
	runner := &agyRunner{out: CommandOutput{Stdout: agyListing}}
	models, err := AgyModels(context.Background(), runner)
	if err != nil || len(models) != 2 || models[0].Key() != "antigravity/gemini-4-hydrogen-low" || models[1].ID != "gemini-4-carbon-medium" {
		t.Fatalf("AgyModels = (%+v, %v)", models, err)
	}
	if runner.calls != 1 {
		t.Fatalf("calls = %d, want 1", runner.calls)
	}

	if _, err = AgyModels(context.Background(), nil); err == nil || err.Error() != "agy models: the agy CLI runner is not available here" {
		t.Fatalf("without a runner: %v", err)
	}

	failed := &agyRunner{out: CommandOutput{Code: 1, Stderr: "Fetching available models...\n" + strings.Repeat("x", 300) + "\nlast line\n"}}
	_, err = AgyModels(context.Background(), failed)
	if err == nil || !strings.HasPrefix(err.Error(), "agy models: exited with code 1: last line") {
		t.Fatalf("a non-zero exit names the last stderr line: %v", err)
	}
	long := &agyRunner{out: CommandOutput{Code: 7, Stderr: strings.Repeat("é", 300)}}
	_, err = AgyModels(context.Background(), long)
	if err == nil || !strings.HasPrefix(err.Error(), "agy models: exited with code 7: ") || len([]rune(strings.TrimPrefix(err.Error(), "agy models: exited with code 7: "))) != agyDiagnostic {
		t.Fatalf("the stderr tail is capped at %d runes: %v", agyDiagnostic, err)
	}
	quiet := &agyRunner{out: CommandOutput{Code: 2}}
	if _, err = AgyModels(context.Background(), quiet); err == nil || err.Error() != "agy models: exited with code 2" {
		t.Fatalf("a non-zero exit without stderr: %v", err)
	}
	partial := &agyRunner{out: CommandOutput{Code: 1, Stdout: agyListing, Stderr: "warning: telemetry failed"}}
	models, err = AgyModels(context.Background(), partial)
	if err != nil || len(models) != 2 {
		t.Fatalf("models on stdout win over the exit code: (%+v, %v)", models, err)
	}
	empty := &agyRunner{}
	if _, err = AgyModels(context.Background(), empty); !errors.Is(err, ErrNoAgyModels) {
		t.Fatalf("no models: %v", err)
	}

	broken := &agyRunner{err: errors.New("exec: agy: not found")}
	if _, err = AgyModels(context.Background(), broken); err == nil || err.Error() != "agy models: exec: agy: not found" {
		t.Fatalf("a runner error: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cancelled := &agyRunner{err: errors.New("signal: killed")}
	if _, err = AgyModels(ctx, cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled context wins over the runner error: %v", err)
	}
	if _, err = AgyModels(ctx, runner); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled context must not run the command: %v", err)
	}
	if runner.calls != 1 {
		t.Fatalf("the cancelled call must not reach the runner: %d calls", runner.calls)
	}
}

func TestAgyCatalogCachesModelsAndErrors(t *testing.T) {
	var nilCatalog *AgyCatalog
	if _, err := nilCatalog.Models(context.Background()); err == nil || err.Error() != "the Antigravity inventory is not available here" {
		t.Fatalf("a nil catalog: %v", err)
	}

	now := time.Unix(0, 0)
	runner := &agyRunner{out: CommandOutput{Stdout: agyListing}}
	catalog := NewAgyCatalog(runner)
	catalog.SetNow(func() time.Time { return now })
	called := 0
	inner := CommandFunc(func(ctx context.Context, name string, args []string) (CommandOutput, error) {
		called++
		return runner.RunCommand(ctx, name, args)
	})
	catalog = NewAgyCatalog(inner)
	catalog.SetNow(func() time.Time { return now })

	for range 3 {
		models, err := catalog.Models(context.Background())
		if err != nil || len(models) != 2 {
			t.Fatalf("Models = (%+v, %v)", models, err)
		}
		models[0].ID = "mutated"
	}
	if called != 1 {
		t.Fatalf("a fresh catalog must not re-run `agy models`: %d calls", called)
	}
	now = now.Add(AgyCatalogTTL - time.Second)
	if _, err := catalog.Models(context.Background()); err != nil || called != 1 {
		t.Fatalf("within the TTL the cache holds: %d calls (%v)", called, err)
	}
	now = now.Add(2 * time.Second)
	if _, err := catalog.Models(context.Background()); err != nil || called != 2 {
		t.Fatalf("after the TTL the catalog refreshes: %d calls (%v)", called, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	defer cancel()
	if _, err := catalog.Models(ctx); !errors.Is(err, context.Canceled) || called != 2 {
		t.Fatalf("a cancelled context must not refresh: %d calls (%v)", called, err)
	}

	runner.out, runner.err = CommandOutput{}, errors.New("agy: offline")
	now = now.Add(AgyCatalogTTL)
	if models, err := catalog.Models(context.Background()); err == nil || err.Error() != "agy models: agy: offline" || models != nil {
		t.Fatalf("a failed refresh is reported: (%+v, %v)", models, err)
	}
	if called != 3 {
		t.Fatalf("calls = %d", called)
	}
	now = now.Add(AgyErrorTTL - time.Second)
	if _, err := catalog.Models(context.Background()); err == nil || err.Error() != "agy models: agy: offline" || called != 3 {
		t.Fatalf("a failure is remembered briefly: %d calls (%v)", called, err)
	}
	runner.err = nil
	runner.out = CommandOutput{Stdout: "gemini-9-ogre-low\tOgre"}
	now = now.Add(2 * time.Second)
	if models, err := catalog.Models(context.Background()); err != nil || len(models) != 1 || models[0].ID != "gemini-9-ogre-low" || called != 4 {
		t.Fatalf("after the error TTL the catalog retries: (%+v, %d calls, %v)", models, called, err)
	}
}

func newRun(t *testing.T, graph StageGraph) *StageRun {
	t.Helper()
	return &StageRun{Dir: t.TempDir(), Graph: graph}
}

func acceptStage(t *testing.T, run *StageRun, stage StageID, outcome Outcome) string {
	t.Helper()
	schema, err := run.Schema(stage)
	if err != nil {
		t.Fatal(err)
	}
	violations, path, err := run.Accept(StageOutput{Stage: stage, Outcome: outcome, Markdown: validMarkdown(schema)})
	if err != nil {
		t.Fatal(err)
	}
	if len(violations) != 0 {
		t.Fatalf("%s/%s: violations = %+v", stage, outcome, violations)
	}
	return path
}

func TestAcceptWritesAtomicallyAndLoadRoundTrips(t *testing.T) {
	run := newRun(t, MainStageGraph())
	schema, err := run.Schema(StageResearch)
	if err != nil {
		t.Fatal(err)
	}
	markdown := validMarkdown(schema) + "\nTrailing prose."
	wantPath := filepath.Join(run.Dir, "01_research", "output", "research.md")
	violations, path, err := run.Accept(StageOutput{Stage: StageResearch, Outcome: OutcomeAdvance, Markdown: markdown})
	if err != nil {
		t.Fatal(err)
	}
	if len(violations) != 0 {
		t.Fatalf("violations = %+v", violations)
	}
	if path != wantPath {
		t.Fatalf("path = %q, want %q", path, wantPath)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o600 {
		t.Fatalf("mode = %v, want 0600", perm)
	}
	loaded, err := run.Load(StageResearch)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Stage != StageResearch || loaded.Outcome != OutcomeAdvance {
		t.Fatalf("loaded = %+v", loaded)
	}
	if loaded.Markdown != strings.TrimSpace(markdown)+"\n" {
		t.Fatalf("markdown = %q", loaded.Markdown)
	}
	leftovers, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".*.tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Fatalf("temporary files left behind: %v", leftovers)
	}
}

func TestAcceptReturnsViolationsWithoutWriting(t *testing.T) {
	run := newRun(t, MainStageGraph())
	path, err := run.OutputPath(StageDesign)
	if err != nil {
		t.Fatal(err)
	}
	violations, gotPath, err := run.Accept(StageOutput{Stage: StageDesign, Outcome: OutcomeAdvance, Markdown: "## Risks\n\nProse.\n"})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCode(violations, ViolationMissingHeading) {
		t.Fatalf("violations = %+v, want a missing heading", violations)
	}
	if gotPath != "" {
		t.Fatalf("path = %q, want none", gotPath)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat = %v, want not exist", err)
	}
}

func TestAdvanceRequiresAStoredOutput(t *testing.T) {
	run := newRun(t, MainStageGraph())
	if _, err := run.Advance(StageResearch, VerdictAccept); !errors.Is(err, ErrMissingOutput) {
		t.Fatalf("missing output error = %v, want %v", err, ErrMissingOutput)
	}
	acceptStage(t, run, StageResearch, OutcomeAdvance)
	if next, err := run.Advance(StageResearch, VerdictAccept); err != nil || next != StageDesign {
		t.Fatalf("advance = %q, %v, want %q", next, err, StageDesign)
	}
	if next, err := run.Advance(StageDesign, VerdictAccept); !errors.Is(err, ErrMissingOutput) {
		t.Fatalf("design before its output: next = %q, err = %v, want %v", next, err, ErrMissingOutput)
	}
}

func TestAdvanceRejectsCorruptStoredOutput(t *testing.T) {
	run := newRun(t, MainStageGraph())
	path, err := run.OutputPath(StageResearch)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("## Evidence\n\nProse.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run.Advance(StageResearch, VerdictAccept); !errors.Is(err, ErrInvalidOutput) {
		t.Fatalf("no outcome sidecar: error = %v, want %v", err, ErrInvalidOutput)
	}
	if err := os.WriteFile(path+outcomeFileSuffix, []byte("advance\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run.Advance(StageResearch, VerdictAccept); !errors.Is(err, ErrInvalidOutput) {
		t.Fatalf("missing heading: error = %v, want %v", err, ErrInvalidOutput)
	}
	if err := os.WriteFile(path, []byte("# Findings\n\n## Findings\n\nProse.\n\n## Evidence\n\nProse.\n\n## Open questions\n\nProse.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+outcomeFileSuffix, []byte("changes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run.Advance(StageResearch, VerdictAccept); !errors.Is(err, ErrInvalidOutput) {
		t.Fatalf("invalid outcome: error = %v, want %v", err, ErrInvalidOutput)
	}
	if _, err := run.Load(StageResearch); !errors.Is(err, ErrInvalidOutput) {
		t.Fatalf("Load error = %v, want %v", err, ErrInvalidOutput)
	}
}

func TestAdvanceRoutesTheOutcomeRoute(t *testing.T) {
	run := newRun(t, MainStageGraph())
	acceptStage(t, run, StageResearch, OutcomeDone)
	if next, err := run.Advance(StageResearch, VerdictAccept); err != nil || next != stageEnd {
		t.Fatalf("research done = %q, %v, want the end", next, err)
	}
	acceptStage(t, run, StagePlan, OutcomeBlocked)
	if next, err := run.Advance(StagePlan, VerdictAccept); err != nil || next != StageResearch {
		t.Fatalf("plan blocked = %q, %v, want research", next, err)
	}
	acceptStage(t, run, StageDesign, OutcomeAdvance)
	if next, err := run.Advance(StageDesign, VerdictRecover); err != nil || next != StageResearch {
		t.Fatalf("recover = %q, %v, want research", next, err)
	}
	if next, err := run.Advance(StageDesign, VerdictHalt); err != nil || next != stageEnd {
		t.Fatalf("halt = %q, %v, want the end", next, err)
	}
}

func TestAdvanceCapsRevisionsAndFallsBackToTheOutcome(t *testing.T) {
	run := newRun(t, MainStageGraph())
	acceptStage(t, run, StageResearch, OutcomeAdvance)
	for i := 1; i <= ReviseCap; i++ {
		next, err := run.Advance(StageResearch, VerdictRevise)
		if err != nil || next != StageResearch {
			t.Fatalf("revision %d = %q, %v, want %q", i, next, err, StageResearch)
		}
		if got := run.ReviseCount(StageResearch); got != i {
			t.Fatalf("revision %d count = %d", i, got)
		}
	}
	next, err := run.Advance(StageResearch, VerdictRevise)
	if err != nil || next != StageDesign {
		t.Fatalf("over-cap revision = %q, %v, want %q", next, err, StageDesign)
	}
	if got := run.ReviseCount(StageResearch); got != 0 {
		t.Fatalf("revision count after leaving the stage = %d, want 0", got)
	}
}

func TestAdvanceCappedRevisionUsesTheDoneOutcome(t *testing.T) {
	run := newRun(t, MainStageGraph())
	acceptStage(t, run, StageResearch, OutcomeDone)
	for range ReviseCap {
		if next, err := run.Advance(StageResearch, VerdictRevise); err != nil || next != StageResearch {
			t.Fatalf("revision = %q, %v, want %q", next, err, StageResearch)
		}
	}
	next, err := run.Advance(StageResearch, VerdictRevise)
	if err != nil || next != stageEnd {
		t.Fatalf("over-cap revision = %q, %v, want the end", next, err)
	}
}

func TestAdvanceRejectsUnknownVerdictBeforeReadingTheOutput(t *testing.T) {
	run := newRun(t, MainStageGraph())
	if _, err := run.Advance(StageResearch, Verdict("bogus")); !errors.Is(err, ErrUnknownVerdict) {
		t.Fatalf("error = %v, want %v", err, ErrUnknownVerdict)
	}
}

func TestRunRejectsUnknownStagesAndMissingDir(t *testing.T) {
	run := newRun(t, MainStageGraph())
	if _, err := run.Load(StageID("nope")); !errors.Is(err, ErrUnknownStage) {
		t.Fatalf("Load error = %v, want %v", err, ErrUnknownStage)
	}
	if _, err := run.OutputPath(StageID("nope")); !errors.Is(err, ErrUnknownStage) {
		t.Fatalf("OutputPath error = %v, want %v", err, ErrUnknownStage)
	}
	if _, _, err := run.Accept(StageOutput{Stage: StageID("nope"), Outcome: OutcomeAdvance, Markdown: "x"}); !errors.Is(err, ErrUnknownStage) {
		t.Fatalf("Accept error = %v, want %v", err, ErrUnknownStage)
	}
	schema, ok := LookupSchema(StageResearch)
	if !ok {
		t.Fatal("research schema missing")
	}
	bare := &StageRun{}
	if _, _, err := bare.Accept(StageOutput{Stage: StageResearch, Outcome: OutcomeAdvance, Markdown: validMarkdown(schema)}); !errors.Is(err, ErrNoDir) {
		t.Fatalf("Accept without a dir error = %v, want %v", err, ErrNoDir)
	}
}

func TestRunUsesCustomSchemas(t *testing.T) {
	run := &StageRun{
		Dir: t.TempDir(),
		Schemas: Schemas{
			StageBrief: {
				Name:     "brief",
				File:     "brief.md",
				MaxBytes: 4,
				Outcomes: []Outcome{OutcomeAdvance},
			},
		},
		Graph: MainStageGraph(),
	}
	violations, path, err := run.Accept(StageOutput{Stage: StageBrief, Outcome: OutcomeAdvance, Markdown: "too long"})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCode(violations, ViolationOversize) || path != "" {
		t.Fatalf("violations = %+v, path = %q", violations, path)
	}
	if _, _, err := run.Accept(StageOutput{Stage: StageResearch, Outcome: OutcomeAdvance, Markdown: validMarkdown(mustSchema(t, StageResearch))}); err != nil {
		t.Fatalf("research fell through to the default schema: %v", err)
	}
}

func mustSchema(t *testing.T, stage StageID) Schema {
	t.Helper()
	schema, ok := LookupSchema(stage)
	if !ok {
		t.Fatalf("Lookup(%q) missing", stage)
	}
	return schema
}

func TestRunHandlesConcurrentRevisions(t *testing.T) {
	run := newRun(t, MainStageGraph())
	acceptStage(t, run, StageResearch, OutcomeAdvance)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			next, err := run.Advance(StageResearch, VerdictRevise)
			if err != nil {
				t.Errorf("Advance error = %v", err)
			}
			if next != StageResearch && next != StageDesign {
				t.Errorf("Advance next = %q, want %q or %q", next, StageResearch, StageDesign)
			}
			if count := run.ReviseCount(StageResearch); count > ReviseCap {
				t.Errorf("revision count = %d, want at most %d", count, ReviseCap)
			}
		})
	}
	wg.Wait()
}

func TestValidateOutcomeHeadings(t *testing.T) {
	research, ok := LookupSchema(StageResearch)
	if !ok {
		t.Fatal("research schema missing")
	}
	base := "## Findings\n\nProse.\n\n## Evidence\n\nProse.\n\n## Open questions\n\nProse.\n"
	cases := []struct {
		name     string
		schema   Schema
		outcome  Outcome
		markdown string
		want     ViolationCode
	}{
		{
			name:     "research fast with plan",
			schema:   research,
			outcome:  OutcomeFast,
			markdown: base + "\n## Plan\n\nChange retry.go:44 to 45, then go test ./....\n",
		},
		{
			name:     "research fast without plan",
			schema:   research,
			outcome:  OutcomeFast,
			markdown: base,
			want:     ViolationMissingHeading,
		},
		{
			name:     "research fast with empty plan",
			schema:   research,
			outcome:  OutcomeFast,
			markdown: base + "\n## Plan\n\n \n",
			want:     ViolationEmptySection,
		},
		{
			name:     "research advance without plan",
			schema:   research,
			outcome:  OutcomeAdvance,
			markdown: base,
		},
		{
			name:     "design fast",
			schema:   mustLookup(t, StageDesign),
			outcome:  OutcomeFast,
			markdown: validMarkdown(mustLookup(t, StageDesign)),
			want:     ViolationOutcome,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.schema.Validate(StageOutput{Stage: StageID(tc.schema.Name), Outcome: tc.outcome, Markdown: tc.markdown})
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("violations = %+v, want none", got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("violations = %+v, want exactly %q", got, tc.want)
			}
			if got[0].Code != tc.want {
				t.Fatalf("violation = %+v, want code %q", got[0], tc.want)
			}
		})
	}
}

func TestValidateOutcomeHeadingDetail(t *testing.T) {
	research, ok := LookupSchema(StageResearch)
	if !ok {
		t.Fatal("research schema missing")
	}
	base := "## Findings\n\nProse.\n\n## Evidence\n\nProse.\n\n## Open questions\n\nProse.\n"
	got := research.Validate(StageOutput{Stage: StageResearch, Outcome: OutcomeFast, Markdown: base})
	if len(got) != 1 || got[0].Detail != `missing heading "Plan"` {
		t.Fatalf("violations = %+v", got)
	}
	got = research.Validate(StageOutput{Stage: StageResearch, Outcome: OutcomeFast, Markdown: base + "\n## Plan\n\n"})
	if len(got) != 1 || !strings.Contains(got[0].Detail, `section "Plan" is empty`) {
		t.Fatalf("violations = %+v", got)
	}
}

func mustLookup(t *testing.T, stage StageID) Schema {
	t.Helper()
	schema, ok := LookupSchema(stage)
	if !ok {
		t.Fatalf("Lookup(%q) missing", stage)
	}
	return schema
}

func validMarkdown(schema Schema) string {
	headings := slices.Clone(schema.Headings)
	for _, outcome := range slices.Sorted(maps.Keys(schema.OutcomeHeadings)) {
		for _, heading := range schema.OutcomeHeadings[outcome] {
			if !slices.Contains(headings, heading) {
				headings = append(headings, heading)
			}
		}
	}
	lines := []string{"# " + schema.Name, ""}
	for _, heading := range headings {
		lines = append(lines, "## "+heading, "", "Substantive "+heading+" text.", "")
	}
	return strings.Join(lines, "\n")
}

func hasCode(violations []Violation, code ViolationCode) bool {
	for _, violation := range violations {
		if violation.Code == code {
			return true
		}
	}
	return false
}

func requireCode(t *testing.T, violations []Violation, code ViolationCode) Violation {
	t.Helper()
	for _, violation := range violations {
		if violation.Code == code {
			return violation
		}
	}
	t.Fatalf("violations = %+v, want code %q", violations, code)
	return Violation{}
}

func firstDisallowed(schema Schema) Outcome {
	for _, candidate := range []Outcome{OutcomeAdvance, OutcomeDone, OutcomeBlocked, OutcomeApprove, OutcomeChanges} {
		if !slices.Contains(schema.Outcomes, candidate) {
			return candidate
		}
	}
	return ""
}

func TestValidateAcceptsEveryAllowedOutcome(t *testing.T) {
	for _, stage := range slices.Sorted(maps.Keys(defaultSchemas)) {
		schema, ok := LookupSchema(stage)
		if !ok {
			t.Fatalf("Lookup(%q) missing", stage)
		}
		markdown := validMarkdown(schema)
		for _, outcome := range schema.Outcomes {
			got := schema.Validate(StageOutput{Stage: stage, Outcome: outcome, Markdown: markdown})
			if len(got) != 0 {
				t.Errorf("%s/%s: violations = %+v, want none", stage, outcome, got)
			}
		}
	}
}

func TestValidateReportsEveryViolationCode(t *testing.T) {
	for _, stage := range slices.Sorted(maps.Keys(defaultSchemas)) {
		schema, ok := LookupSchema(stage)
		if !ok {
			t.Fatalf("Lookup(%q) missing", stage)
		}
		outcome := schema.Outcomes[0]
		markdown := validMarkdown(schema)
		t.Run(string(stage)+"/empty", func(t *testing.T) {
			got := schema.Validate(StageOutput{Stage: stage, Outcome: outcome, Markdown: " \n\t\n"})
			if len(got) != 1 {
				t.Fatalf("violations = %+v, want exactly empty", got)
			}
			requireCode(t, got, ViolationEmpty)
		})
		t.Run(string(stage)+"/utf8", func(t *testing.T) {
			got := schema.Validate(StageOutput{Stage: stage, Outcome: outcome, Markdown: markdown + string([]byte{0xff, 0xfe})})
			requireCode(t, got, ViolationUTF8)
		})
		t.Run(string(stage)+"/oversize", func(t *testing.T) {
			got := schema.Validate(StageOutput{Stage: stage, Outcome: outcome, Markdown: markdown + strings.Repeat("x", schema.MaxBytes)})
			violation := requireCode(t, got, ViolationOversize)
			if !strings.Contains(violation.Detail, "limit is 16384") {
				t.Fatalf("oversize detail = %q", violation.Detail)
			}
		})
		t.Run(string(stage)+"/outcome", func(t *testing.T) {
			disallowed := firstDisallowed(schema)
			got := schema.Validate(StageOutput{Stage: stage, Outcome: disallowed, Markdown: markdown})
			violation := requireCode(t, got, ViolationOutcome)
			if !strings.Contains(violation.Detail, string(disallowed)) || !strings.Contains(violation.Detail, schema.Name) {
				t.Fatalf("outcome detail = %q", violation.Detail)
			}
		})
		if len(schema.Headings) == 0 {
			continue
		}
		heading := schema.Headings[0]
		t.Run(string(stage)+"/missing_heading", func(t *testing.T) {
			got := schema.Validate(StageOutput{Stage: stage, Outcome: outcome, Markdown: "## " + schema.Headings[1] + "\n\nSubstantive text.\n"})
			violations := 0
			for _, violation := range got {
				if violation.Code == ViolationMissingHeading {
					violations++
				}
			}
			if violations != len(schema.Headings)-1 {
				t.Fatalf("missing heading count = %d, want %d (%+v)", violations, len(schema.Headings)-1, got)
			}
			violation := requireCode(t, got, ViolationMissingHeading)
			if !strings.Contains(violation.Detail, heading) {
				t.Fatalf("missing heading detail = %q, want %q", violation.Detail, heading)
			}
		})
		t.Run(string(stage)+"/empty_section", func(t *testing.T) {
			markdown := "## " + heading + "\n\n"
			for _, other := range schema.Headings[1:] {
				markdown += "## " + other + "\n\nSubstantive text.\n\n"
			}
			got := schema.Validate(StageOutput{Stage: stage, Outcome: outcome, Markdown: markdown})
			violation := requireCode(t, got, ViolationEmptySection)
			if !strings.Contains(violation.Detail, heading) {
				t.Fatalf("empty section detail = %q, want %q", violation.Detail, heading)
			}
		})
		t.Run(string(stage)+"/transcript", func(t *testing.T) {
			var lines []string
			for _, heading := range schema.Headings {
				lines = append(lines, "## "+heading, "", `{"tool":"read","input":{"path":"main.go"}}`, "")
			}
			got := schema.Validate(StageOutput{Stage: stage, Outcome: outcome, Markdown: strings.Join(lines, "\n")})
			violation := requireCode(t, got, ViolationTranscript)
			if violation.Detail != "output contains only tool transcripts" {
				t.Fatalf("transcript detail = %q", violation.Detail)
			}
		})
		t.Run(string(stage)+"/transcript_fenced", func(t *testing.T) {
			var lines []string
			for _, heading := range schema.Headings {
				lines = append(lines, "## "+heading, "", "```json", `{"tool":"read"}`, "```", "")
			}
			got := schema.Validate(StageOutput{Stage: stage, Outcome: outcome, Markdown: strings.Join(lines, "\n")})
			requireCode(t, got, ViolationTranscript)
		})
	}
}

func TestValidateMatchesHeadingsCaseInsensitivelyAndTrimmed(t *testing.T) {
	schema, ok := LookupSchema(StageResearch)
	if !ok {
		t.Fatal("research schema missing")
	}
	markdown := "# Research\n\n##   findings  \n\nProse.\n\n## EVIDENCE\n\nProse.\n\n## Open Questions\n\nProse.\n"
	if got := schema.Validate(StageOutput{Stage: StageResearch, Outcome: OutcomeAdvance, Markdown: markdown}); len(got) != 0 {
		t.Fatalf("violations = %+v, want none", got)
	}
}

func TestValidateIgnoresDeeperHeadingsAndFencedHeadings(t *testing.T) {
	schema, ok := LookupSchema(StageBrief)
	if !ok {
		t.Fatal("brief schema missing")
	}
	if len(schema.Headings) != 0 {
		t.Fatalf("brief headings = %v, want none", schema.Headings)
	}
	research, ok := LookupSchema(StageResearch)
	if !ok {
		t.Fatal("research schema missing")
	}
	markdown := "### Findings\n\nProse.\n\n## Evidence\n\nProse.\n\n## Open questions\n\nProse.\n"
	if got := research.Validate(StageOutput{Stage: StageResearch, Outcome: OutcomeAdvance, Markdown: markdown}); !hasCode(got, ViolationMissingHeading) {
		t.Fatalf("violations = %+v, want missing_heading for Findings", got)
	}
	fenced := "```\n## Findings\n```\n\n## Evidence\n\nProse.\n\n## Open questions\n\nProse.\n"
	if got := research.Validate(StageOutput{Stage: StageResearch, Outcome: OutcomeAdvance, Markdown: fenced}); !hasCode(got, ViolationMissingHeading) {
		t.Fatalf("violations = %+v, want missing_heading for a fenced heading", got)
	}
}

func TestValidateAcceptsProseBesideTranscripts(t *testing.T) {
	schema, ok := LookupSchema(StageDiscover)
	if !ok {
		t.Fatal("discover schema missing")
	}
	markdown := "## Findings\n\nProse.\n\n## Paths\n\n" + `{"tool":"read","input":{"path":"main.go"}}` + "\n"
	if got := schema.Validate(StageOutput{Stage: StageDiscover, Outcome: OutcomeAdvance, Markdown: markdown}); len(got) != 0 {
		t.Fatalf("violations = %+v, want none", got)
	}
	markdown = "## Findings\n\n```\nprose\n```\n\n## Paths\n\nProse.\n"
	if got := schema.Validate(StageOutput{Stage: StageDiscover, Outcome: OutcomeAdvance, Markdown: markdown}); len(got) != 0 {
		t.Fatalf("violations = %+v, want none for one fenced section", got)
	}
}

func TestValidateIsDeterministic(t *testing.T) {
	schema, ok := LookupSchema(StageDesign)
	if !ok {
		t.Fatal("design schema missing")
	}
	markdown := "## Risks\n\nProse.\n"
	out := StageOutput{Stage: StageDesign, Outcome: OutcomeChanges, Markdown: markdown + strings.Repeat("x", schema.MaxBytes)}
	first := schema.Validate(out)
	second := schema.Validate(out)
	if !slices.Equal(first, second) {
		t.Fatalf("Validate is not deterministic:\nfirst:  %+v\nsecond: %+v", first, second)
	}
	want := []string{
		fmt.Sprintf("output is %d bytes; the limit is %d", len(out.Markdown), schema.MaxBytes),
		`missing heading "Approach"`,
		`missing heading "Alternatives"`,
		`missing heading "Acceptance criteria"`,
		`outcome "changes" not allowed in design (allowed: advance, blocked)`,
	}
	got := make([]string, len(first))
	for i, violation := range first {
		got[i] = violation.Detail
	}
	if !slices.Equal(got, want) {
		t.Fatalf("details = %v, want %v", got, want)
	}
}

func TestOutcomeEnum(t *testing.T) {
	schema, ok := LookupSchema(StageReview)
	if !ok {
		t.Fatal("review schema missing")
	}
	want := []string{"approve", "changes", "blocked"}
	if got := schema.OutcomeEnum(); !slices.Equal(got, want) {
		t.Fatalf("OutcomeEnum() = %v, want %v", got, want)
	}
}

func TestLookupCoversEveryStage(t *testing.T) {
	for _, stage := range slices.Sorted(maps.Keys(defaultSchemas)) {
		schema, ok := LookupSchema(stage)
		if !ok {
			t.Fatalf("Lookup(%q) missing", stage)
		}
		if schema.Name != string(stage) || schema.File == "" || schema.MaxBytes == 0 {
			t.Fatalf("schema for %q = %+v", stage, schema)
		}
		if len(schema.Outcomes) == 0 {
			t.Fatalf("schema for %q has no outcomes", stage)
		}
	}
	if _, ok := LookupSchema(StageID("nope")); ok {
		t.Fatal("Lookup(\"nope\") unexpectedly found a schema")
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func skillFile(t *testing.T, dir, name, description string) string {
	t.Helper()
	path := filepath.Join(dir, name, "SKILL.md")
	body := "---\nname: " + name + "\ndescription: " + description + "\n---\n\n# " + name + "\n"
	write(t, path, body)
	return path
}

func names(list []Skill) []string {
	out := make([]string, len(list))
	for i, skill := range list {
		out[i] = skill.Name
	}
	return out
}

func TestRootsPrecedenceAndLayouts(t *testing.T) {
	base := t.TempDir()
	agent := filepath.Join(base, "agent")
	home := filepath.Join(base, "home")
	repo := filepath.Join(base, "repo")
	for _, dir := range []string{
		filepath.Join(agent, "skills"),
		filepath.Join(home, ".agents", "skills"),
		filepath.Join(repo, ".agents", "skills"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		filepath.Join(agent, "skills"),
		filepath.Join(home, ".agents", "skills"),
		filepath.Join(repo, ".agents", "skills"),
	}
	if got := SkillRoots(agent, home, repo); !reflect.DeepEqual(got, want) {
		t.Fatalf("Roots = %v\nwant %v", got, want)
	}
	if got := SkillRoots("", "", ""); len(got) != 0 {
		t.Fatalf("Roots with no inputs = %v, want none", got)
	}
	if got := SkillRoots(filepath.Join(base, "missing"), home, ""); len(got) != 1 {
		t.Fatalf("Roots with a missing agent dir = %v, want only the home root", got)
	}

	skillFile(t, filepath.Join(agent, "skills"), "flat", "Flat layout")
	skillFile(t, filepath.Join(agent, "skills", "nested-skills"), "nested", "Nested layout")
	skillFile(t, filepath.Join(home, ".agents", "skills"), "delta", "Home layout")
	skillFile(t, filepath.Join(repo, ".agents", "skills"), "zeta", "Repo agents layout")

	got := SkillDiscover(SkillRoots(agent, home, repo))
	wantNames := []string{"delta", "flat", "nested", "zeta"}
	if !reflect.DeepEqual(names(got), wantNames) {
		t.Fatalf("Discover = %v\nwant %v", names(got), wantNames)
	}
	for _, skill := range got {
		if !filepath.IsAbs(skill.Path) || filepath.Base(skill.Path) != "SKILL.md" || filepath.Base(skill.Dir) == "" {
			t.Fatalf("skill paths must be absolute: %+v", skill)
		}
	}
}

func TestDiscoverResolvesSymlinkedRoot(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	skillFile(t, real, "linked", "Through a symlink")
	link := filepath.Join(base, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	got := SkillDiscover([]string{link})
	if len(got) != 1 || got[0].Name != "linked" {
		t.Fatalf("Discover = %+v, want the linked skill", got)
	}
	resolved, err := filepath.EvalSymlinks(link)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(resolved, "linked", "SKILL.md"); got[0].Path != want {
		t.Fatalf("Path = %q, want %q", got[0].Path, want)
	}
}

func TestDiscoverFrontmatter(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "dir-name", "SKILL.md"), "---\nname: real-name\ndescription: >\n  Folded first line\n  and the second line\n---\n\nbody\n")
	write(t, filepath.Join(root, "quoted", "SKILL.md"), "---\nname: \"quoted-name\"\ndescription: 'single quoted description'\n---\n")
	write(t, filepath.Join(root, "literal", "SKILL.md"), "---\nname: literal\ndescription: |\n  Literal first line\n  literal second line\n---\n")
	write(t, filepath.Join(root, "disabled", "SKILL.md"), "---\nname: disabled\ndescription: Hidden helper\ndisable-model-invocation: true\n---\n")
	write(t, filepath.Join(root, "nodesc", "SKILL.md"), "---\nname: nodesc\n---\n")

	got := SkillDiscover([]string{root})
	wantNames := []string{"literal", "nodesc", "quoted-name", "real-name"}
	if !reflect.DeepEqual(names(got), wantNames) {
		t.Fatalf("Discover = %v\nwant %v", names(got), wantNames)
	}
	byName := map[string]Skill{}
	for _, skill := range got {
		byName[skill.Name] = skill
	}
	if desc := byName["real-name"].Description; desc != "Folded first line and the second line" {
		t.Fatalf("folded description = %q", desc)
	}
	if desc := byName["literal"].Description; desc != "Literal first line literal second line" {
		t.Fatalf("literal description = %q", desc)
	}
	if desc := byName["quoted-name"].Description; desc != "single quoted description" {
		t.Fatalf("quoted description = %q", desc)
	}
	if _, ok := byName["disabled"]; ok {
		t.Fatalf("disable-model-invocation skills must be excluded: %+v", got)
	}
}

func TestDiscoverSkipsNonRegularAndSecretPaths(t *testing.T) {
	root := t.TempDir()
	skillFile(t, root, "good", "Regular file")
	if err := os.MkdirAll(filepath.Join(root, "asdir", "SKILL.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "target.md")
	write(t, target, "---\nname: target\ndescription: target\n---\n")
	if err := os.MkdirAll(filepath.Join(root, "aslink"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "aslink", "SKILL.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	skillFile(t, filepath.Join(root, "secrets"), "secret-skill", "Must stay hidden")
	skillFile(t, filepath.Join(root, "credentials"), "cred-skill", "Must stay hidden")
	skillFile(t, filepath.Join(root, "private-keys"), "key-skill", "Must stay hidden")

	got := SkillDiscover([]string{root})
	if !reflect.DeepEqual(names(got), []string{"good"}) {
		t.Fatalf("Discover = %v, want only good", names(got))
	}
}

func TestDiscoverLargeFileKeepsFrontmatter(t *testing.T) {
	root := t.TempDir()
	body := strings.Repeat("padding line\n", 4096)
	write(t, filepath.Join(root, "big", "SKILL.md"), "---\nname: big\ndescription: Big skill body\n---\n"+body)
	got := SkillDiscover([]string{root})
	if len(got) != 1 {
		t.Fatalf("Discover = %+v", got)
	}
	if got[0].Name != "big" || got[0].Description != "Big skill body" {
		t.Fatalf("skill = %+v", got[0])
	}
}

func TestDiscoverSanitizesDescription(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "dirty", "SKILL.md"), "---\nname: dirty\ndescription: first\tsecond\n---\n")
	got := SkillDiscover([]string{root})
	if len(got) != 1 {
		t.Fatalf("Discover = %+v", got)
	}
	if got[0].Description != "first second" {
		t.Fatalf("Description = %q", got[0].Description)
	}
	long := strings.Repeat("x", 500)
	write(t, filepath.Join(root, "long", "SKILL.md"), "---\nname: long\ndescription: "+long+"\n---\n")
	got = SkillDiscover([]string{root})
	for _, skill := range got {
		if skill.Name == "long" && len([]rune(skill.Description)) != maxDescRunes {
			t.Fatalf("Description runes = %d, want %d", len([]rune(skill.Description)), maxDescRunes)
		}
	}
}

func TestDiscoverDedupesByFirstRoot(t *testing.T) {
	first := t.TempDir()
	second := t.TempDir()
	write(t, filepath.Join(first, "dup", "SKILL.md"), "---\nname: dup\ndescription: First copy\n---\n")
	write(t, filepath.Join(second, "dup", "SKILL.md"), "---\nname: dup\ndescription: Second copy\n---\n")
	got := SkillDiscover([]string{first, second})
	if len(got) != 1 {
		t.Fatalf("Discover = %+v, want one skill", got)
	}
	if got[0].Description != "First copy" {
		t.Fatalf("Description = %q, want the first root to win", got[0].Description)
	}
	resolvedFirst, err := filepath.EvalSymlinks(first)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got[0].Path, resolvedFirst) {
		t.Fatalf("Path = %q, want a path under %q", got[0].Path, resolvedFirst)
	}
}

func TestLexicalRanksAndThresholds(t *testing.T) {
	all := []Skill{
		{Name: "golang", Description: "Go language rules and naming conventions", Path: "/s/golang/SKILL.md", Dir: "/s/golang"},
		{Name: "docker", Description: "Container build and deploy workflows", Path: "/s/docker/SKILL.md", Dir: "/s/docker"},
		{Name: "kubernetes", Description: "Cluster orchestration for containers", Path: "/s/k8s/SKILL.md", Dir: "/s/k8s"},
		{Name: "go-standards", Description: "Personal Go defaults", Path: "/s/go/SKILL.md", Dir: "/s/go"},
		{Name: "ghost", Description: "Unrelated helper", Path: "/s/ghost/SKILL.md", Dir: "/s/ghost"},
	}
	got := SkillLexical("implement golang worker and deploy container with go standards", all, 5)
	if len(got) != 3 {
		t.Fatalf("Lexical = %v, want golang, go-standards and docker", names(got))
	}
	if got[0].Name != "golang" && got[0].Name != "go-standards" {
		t.Fatalf("the name matches should rank first: %v", names(got))
	}
	if got[len(got)-1].Name != "docker" {
		t.Fatalf("docker should rank last: %v", names(got))
	}
	for _, skill := range got {
		if skill.Name == "kubernetes" || skill.Name == "ghost" {
			t.Fatalf("skills below the threshold must be dropped: %v", names(got))
		}
	}
	if got := SkillLexical("container", all, 5); len(got) != 0 {
		t.Fatalf("a single description token is below the threshold: %v", names(got))
	}
	if got := SkillLexical("implement golang worker", all, 1); len(got) != 1 || got[0].Name != "golang" {
		t.Fatalf("Lexical with n=1 = %v", names(got))
	}
	if got := SkillLexical("implement golang worker", all, 0); got != nil {
		t.Fatalf("Lexical with n=0 = %v, want nil", got)
	}
}

func TestBlockAndIndex(t *testing.T) {
	list := []Skill{
		{Name: "alpha", Description: "Alpha helper", Path: "/skills/alpha/SKILL.md", Dir: "/skills/alpha"},
		{Name: "beta", Description: "Beta helper", Path: "/skills/beta/SKILL.md", Dir: "/skills/beta"},
	}
	read := SkillBlock(list, SkillAccessRead)
	if !strings.Contains(read, SkillBlockHeader) || !strings.Contains(read, SkillBlockReadEntry) {
		t.Fatalf("read block = %q", read)
	}
	if strings.Contains(read, SkillBlockScoutEntry) {
		t.Fatalf("read block must not mention scout_skill: %q", read)
	}
	for _, skill := range list {
		if !strings.Contains(read, "- "+skill.Name+": "+skill.Description+" ("+skill.Path+")") {
			t.Fatalf("read block is missing %s: %q", skill.Name, read)
		}
	}
	scout := SkillBlock(list, SkillAccessScoutTool)
	if !strings.Contains(scout, SkillBlockScoutEntry) || strings.Contains(scout, SkillBlockReadEntry) {
		t.Fatalf("scout block = %q", scout)
	}
	if got := SkillBlock(nil, SkillAccessRead); got != "" {
		t.Fatalf("Block(nil) = %q, want empty", got)
	}

	index := SkillBlockIndex(list, SkillAccessRead)
	if !strings.Contains(index, SkillIndexHeader) || !strings.Contains(index, SkillIndexReadEntry) {
		t.Fatalf("read index = %q", index)
	}
	for _, skill := range list {
		if !strings.Contains(index, "- "+skill.Name+" ("+skill.Path+")") {
			t.Fatalf("index is missing %s: %q", skill.Name, index)
		}
	}
	if strings.Contains(index, "Alpha helper") {
		t.Fatalf("the index must not carry descriptions: %q", index)
	}
	if !strings.Contains(SkillBlockIndex(list, SkillAccessScoutTool), SkillIndexScoutEntry) {
		t.Fatalf("scout index is missing its tool note")
	}
	if got := SkillBlockIndex(nil, SkillAccessRead); got != "" {
		t.Fatalf("BlockIndex(nil) = %q, want empty", got)
	}
}

func TestBlockIndexCap(t *testing.T) {
	var list []Skill
	for i := range maxSkills {
		name := strings.Repeat("n", 80) + strings.Repeat("z", i%10) + string(rune('a'+i%26)) + "-" + strings.Repeat("q", 40)
		list = append(list, Skill{Name: name, Path: filepath.Join("/skills", name, "SKILL.md"), Dir: filepath.Join("/skills", name)})
	}
	index := SkillBlockIndex(list, SkillAccessRead)
	if len(index) > SkillIndexCap {
		t.Fatalf("index len = %d, want at most %d", len(index), SkillIndexCap)
	}
	if lines := strings.Count(index, "\n"); lines >= len(list) {
		t.Fatalf("the cap must stop adding lines: %d lines for %d skills", lines, len(list))
	}
	if !strings.HasPrefix(index, SkillIndexHeader) {
		t.Fatalf("index = %q", index)
	}
}
