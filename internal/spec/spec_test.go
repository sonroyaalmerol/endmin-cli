package spec

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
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
	run := &StageRun{Dir: t.TempDir(), Graph: mainStageGraph(), Folders: mainFolders, Files: files}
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
	run := &StageRun{Dir: t.TempDir(), Graph: mainStageGraph(), Folders: mainFolders, Files: files}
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
			{Stage: StagePlan, Path: "/runs/run-a/03_plan/output/plan.md"},
		},
		Notes:     []string{" add retry tests ", "", "  "},
		Overrides: "  no commits  ",
	}
	want := strings.Join([]string{
		"Task: rewrite the retry loop",
		"Previous outputs:",
		"- research: /runs/run-a/01_research/output/research.md",
		"- plan: /runs/run-a/03_plan/output/plan.md",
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

func TestGraphRejectsUnknownVerdictAndOutcome(t *testing.T) {
	graph := mainStageGraph()
	if _, err := graph.Next(StageResearch, Verdict("bogus"), OutcomeAdvance); !errors.Is(err, ErrUnknownVerdict) {
		t.Fatalf("unknown verdict error = %v, want %v", err, ErrUnknownVerdict)
	}
	if _, err := graph.Next(StagePlan, VerdictAccept, OutcomeDone); !errors.Is(err, ErrUnknownOutcome) {
		t.Fatalf("plan/done error = %v, want %v", err, ErrUnknownOutcome)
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

func TestEstimateCostBreakdown(t *testing.T) {
	tiered := ModelInfo{CostIn: 3, CostOut: 15, CacheRead: 0.3, CacheWrite: 3.75, CacheWrite5m: 3.75, CacheWrite1h: 6}
	for _, tc := range []struct {
		name                            string
		prompt, completion, read, write int64
		write5m, write1h                int64
		info                            ModelInfo
		want                            CostBreakdown
	}{
		{
			name:   "cache writes billed at their 5m and 1h tier rates",
			prompt: 1_000_000, write: 1_000_000, write5m: 600_000, write1h: 400_000, info: tiered,
			want: CostBreakdown{CacheWrite: 0.6*3.75 + 0.4*6, Total: 0.6*3.75 + 0.4*6},
		},
		{
			name:   "tier counts are billed at tier rates and only the remainder is untiered",
			prompt: 1_000_000, completion: 1_000, read: 400_000, write: 500_000, write5m: 200_000, write1h: 100_000, info: tiered,
			want: CostBreakdown{
				UncachedInput: 0.1 * 3,
				CacheRead:     0.4 * 0.3,
				CacheWrite:    0.2*3.75 + 0.1*6 + 0.2*3.75,
				Output:        0.001 * 15,
				Total:         0.1*3 + 0.4*0.3 + 0.2*3.75 + 0.1*6 + 0.2*3.75 + 0.001*15,
				CacheSavings:  0.4 * (3 - 0.3),
			},
		},
		{
			name:   "missing tier rates fall back to the untiered write rate, which falls back to the input rate",
			prompt: 1_000_000, write: 1_000_000, write5m: 500_000, write1h: 500_000,
			info: ModelInfo{CostIn: 2, CostOut: 8, CacheWrite: 2.5},
			want: CostBreakdown{CacheWrite: 0.5*2.5 + 0.5*2.5, Total: 2.5},
		},
		{
			name:   "a write rate of zero falls back to the input rate for every tier",
			prompt: 1_000_000, write5m: 500_000, write1h: 500_000, info: ModelInfo{CostIn: 2, CostOut: 8},
			want: CostBreakdown{CacheWrite: 0.5*2 + 0.5*2, Total: 2},
		},
		{
			name:   "negative counts are clamped to zero",
			prompt: -5, completion: -1, read: -9, write: -4, write5m: -2, write1h: -3, info: tiered,
			want: CostBreakdown{},
		},
		{
			name:   "tier counts above the uncached remainder are clamped, with the 1h share capped last",
			prompt: 1_000_000, read: 500_000, write: 1_000_000, write5m: 400_000, write1h: 400_000, info: tiered,
			want: CostBreakdown{
				CacheRead:    0.5 * 0.3,
				CacheWrite:   0.4*3.75 + 0.1*6,
				Total:        0.5*0.3 + 0.4*3.75 + 0.1*6,
				CacheSavings: 0.5 * (3 - 0.3),
			},
		},
		{
			name:   "cache savings clamp to zero when a read costs at least as much as fresh input",
			prompt: 1_000_000, read: 1_000_000,
			info: ModelInfo{CostIn: 1, CostOut: 4, CacheRead: 1.5},
			want: CostBreakdown{CacheRead: 1.5, Total: 1.5, CacheSavings: 0},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.info.EstimateCostBreakdown(tc.prompt, tc.completion, tc.read, tc.write, tc.write5m, tc.write1h)
			for _, field := range []struct {
				name      string
				got, want float64
			}{
				{"UncachedInput", got.UncachedInput, tc.want.UncachedInput},
				{"CacheRead", got.CacheRead, tc.want.CacheRead},
				{"CacheWrite", got.CacheWrite, tc.want.CacheWrite},
				{"Output", got.Output, tc.want.Output},
				{"Total", got.Total, tc.want.Total},
				{"CacheSavings", got.CacheSavings, tc.want.CacheSavings},
			} {
				if diff := field.got - field.want; diff > 1e-9 || diff < -1e-9 {
					t.Fatalf("%s = %v, want %v (breakdown %+v, want %+v)", field.name, field.got, field.want, got, tc.want)
				}
			}
		})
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
	if name != "agy" || !slices.Equal(args, AgyArgs("models")) {
		return CommandOutput{}, errors.New("unexpected command " + name)
	}
	return r.out, r.err
}

func TestAgyModelsRunsTheCommandOnce(t *testing.T) {
	runner := &agyRunner{out: CommandOutput{Stdout: agyListing}}
	models, err := AgyModels(context.Background(), runner)
	if err != nil || len(models) != 2 || models[0].Key() != "antigravity/gemini-4-hydrogen" || models[1].ID != "gemini-4-carbon" {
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

type signalingContext struct {
	context.Context
	done   chan struct{}
	signal sync.Once
}

func (c *signalingContext) Done() <-chan struct{} {
	c.signal.Do(func() { close(c.done) })
	return c.Context.Done()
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

func TestAgyCatalogSharesOneFetchAmongConcurrentCallers(t *testing.T) {
	entered := make(chan struct{})
	duplicate := make(chan struct{})
	release := make(chan struct{})
	var mu sync.Mutex
	var duplicateOnce sync.Once
	calls := 0
	runner := CommandFunc(func(ctx context.Context, name string, args []string) (CommandOutput, error) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n > 1 {
			duplicateOnce.Do(func() { close(duplicate) })
			return CommandOutput{Stdout: agyListing}, nil
		}
		close(entered)
		<-release
		return CommandOutput{Stdout: agyListing}, nil
	})
	catalog := NewAgyCatalog(runner)
	results := make(chan error, 5)
	go func() {
		models, err := catalog.Models(context.Background())
		if err == nil && len(models) != 2 {
			err = fmt.Errorf("models = %d, want 2", len(models))
		}
		results <- err
	}()
	<-entered
	waiters := make([]*signalingContext, 4)
	for i := range waiters {
		waiters[i] = &signalingContext{Context: context.Background(), done: make(chan struct{})}
		go func(ctx context.Context) {
			models, err := catalog.Models(ctx)
			if err == nil && len(models) != 2 {
				err = fmt.Errorf("models = %d, want 2", len(models))
			}
			results <- err
		}(waiters[i])
	}
	for _, ctx := range waiters {
		select {
		case <-ctx.done:
		case <-duplicate:
			t.Fatal("a concurrent Models call ran `agy models` instead of waiting for the fetch in flight")
		}
	}
	close(release)
	for range len(waiters) + 1 {
		if err := <-results; err != nil {
			t.Fatalf("Models = %v", err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Fatalf("`agy models` calls = %d, want 1", calls)
	}
}

func TestAgyCatalogCancellationDoesNotAbortOrPoisonTheFetch(t *testing.T) {
	entered := make(chan struct{})
	duplicate := make(chan struct{})
	release := make(chan struct{})
	var mu sync.Mutex
	var duplicateOnce sync.Once
	calls := 0
	runner := CommandFunc(func(ctx context.Context, name string, args []string) (CommandOutput, error) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n > 1 {
			duplicateOnce.Do(func() { close(duplicate) })
			return CommandOutput{Stdout: agyListing}, nil
		}
		close(entered)
		<-release
		if err := ctx.Err(); err != nil {
			return CommandOutput{}, err
		}
		return CommandOutput{Stdout: agyListing}, nil
	})
	catalog := NewAgyCatalog(runner)
	starter, cancelStarter := context.WithCancel(context.Background())
	started := make(chan error, 1)
	go func() {
		_, err := catalog.Models(starter)
		started <- err
	}()
	<-entered
	liveCtx := &signalingContext{Context: context.Background(), done: make(chan struct{})}
	live := make(chan error, 1)
	go func() {
		models, err := catalog.Models(liveCtx)
		if err == nil && len(models) != 2 {
			err = fmt.Errorf("models = %d, want 2", len(models))
		}
		live <- err
	}()
	select {
	case <-liveCtx.done:
	case <-duplicate:
		t.Fatal("a second caller ran `agy models` instead of waiting for the fetch in flight")
	}
	cancelStarter()
	if err := <-started; !errors.Is(err, context.Canceled) {
		t.Fatalf("a canceled starter got %v, want context.Canceled", err)
	}
	close(release)
	if err := <-live; err != nil {
		t.Fatalf("the shared fetch failed after its starter canceled: %v", err)
	}
	models, err := catalog.Models(context.Background())
	if err != nil || len(models) != 2 {
		t.Fatalf("Models after the shared fetch = (%d models, %v), want the cached listing", len(models), err)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Fatalf("`agy models` calls = %d, want 1", calls)
	}
}

func TestAgyCatalogDoesNotCacheACanceledFetch(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	fail := true
	runner := CommandFunc(func(ctx context.Context, name string, args []string) (CommandOutput, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if fail {
			return CommandOutput{}, context.Canceled
		}
		return CommandOutput{Stdout: agyListing}, nil
	})
	catalog := NewAgyCatalog(runner)
	if _, err := catalog.Models(context.Background()); !errors.Is(err, context.Canceled) {
		t.Fatalf("Models = %v, want context.Canceled", err)
	}
	mu.Lock()
	fail = false
	mu.Unlock()
	models, err := catalog.Models(context.Background())
	if err != nil || len(models) != 2 {
		t.Fatalf("Models after a canceled fetch = (%d models, %v), want the listing retried", len(models), err)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 2 {
		t.Fatalf("`agy models` calls = %d, want 2", calls)
	}
}

func newRun(t *testing.T, graph StageGraph) *StageRun {
	t.Helper()
	return &StageRun{Dir: t.TempDir(), Graph: graph, Folders: mainFolders}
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

func TestAdvanceRejectsCorruptStoredOutput(t *testing.T) {
	run := newRun(t, mainStageGraph())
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
	run := newRun(t, mainStageGraph())
	acceptStage(t, run, StageResearch, OutcomeDone)
	if next, err := run.Advance(StageResearch, VerdictAccept); err != nil || next != stageEnd {
		t.Fatalf("research done = %q, %v, want the end", next, err)
	}
	acceptStage(t, run, StagePlan, OutcomeBlocked)
	if next, err := run.Advance(StagePlan, VerdictAccept); err != nil || next != StageResearch {
		t.Fatalf("plan blocked = %q, %v, want research", next, err)
	}
	acceptStage(t, run, StagePlan, OutcomeAdvance)
	if next, err := run.Advance(StagePlan, VerdictRecover); err != nil || next != StageResearch {
		t.Fatalf("recover = %q, %v, want research", next, err)
	}
	if next, err := run.Advance(StagePlan, VerdictHalt); err != nil || next != stageEnd {
		t.Fatalf("halt = %q, %v, want the end", next, err)
	}
}

func TestAdvanceReviseStaysInStageUntilAccepted(t *testing.T) {
	run := newRun(t, mainStageGraph())
	acceptStage(t, run, StageResearch, OutcomeAdvance)
	for range 5 {
		next, err := run.Advance(StageResearch, VerdictRevise)
		if err != nil || next != StageResearch {
			t.Fatalf("revision = %q, %v, want %q", next, err, StageResearch)
		}
	}
	next, err := run.Advance(StageResearch, VerdictAccept)
	if err != nil || next != StagePlan {
		t.Fatalf("accept = %q, %v, want %q", next, err, StagePlan)
	}
}

func TestAdvanceRejectsUnknownVerdictBeforeReadingTheOutput(t *testing.T) {
	run := newRun(t, mainStageGraph())
	if _, err := run.Advance(StageResearch, Verdict("bogus")); !errors.Is(err, ErrUnknownVerdict) {
		t.Fatalf("error = %v, want %v", err, ErrUnknownVerdict)
	}
}

func TestRunRejectsUnknownStagesAndMissingDir(t *testing.T) {
	run := newRun(t, mainStageGraph())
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
				Headings: []string{"Brief"},
				Outcomes: []Outcome{OutcomeAdvance},
			},
		},
		Graph: mainStageGraph(), Folders: mainFolders,
	}
	violations, path, err := run.Accept(StageOutput{Stage: StageBrief, Outcome: OutcomeAdvance, Markdown: "## Other\nbody"})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCode(violations, ViolationMissingHeading) || path != "" {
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
			name:     "plan fast",
			schema:   mustLookup(t, StagePlan),
			outcome:  OutcomeFast,
			markdown: validMarkdown(mustLookup(t, StagePlan)),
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
			long := markdown + strings.Repeat("x", 4*schema.MaxBytes)
			if got := schema.Validate(StageOutput{Stage: stage, Outcome: outcome, Markdown: long}); len(got) != 0 {
				t.Fatalf("violations = %+v, want an oversized output accepted", got)
			}
			if note := schema.Over(long); !strings.Contains(note, "do not send it again") {
				t.Fatalf("over note = %q", note)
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
			markdown := "Substantive text.\n\n"
			for _, other := range schema.Headings[1:] {
				markdown += "## " + other + "\n\nSubstantive text.\n\n"
			}
			got := schema.Validate(StageOutput{Stage: stage, Outcome: outcome, Markdown: markdown})
			violations := 0
			for _, violation := range got {
				if violation.Code == ViolationMissingHeading {
					violations++
				}
			}
			if violations != 1 {
				t.Fatalf("missing heading count = %d, want 1 (%+v)", violations, got)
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

func TestParseAgyModelsFoldsEffortVariantsIntoOneModel(t *testing.T) {
	listing := strings.Join([]string{
		"gemini-4-neon-high\tGemini 4 Neon (High)",
		"gemini-4-neon-xhigh\tGemini 4 Neon (XHigh)",
		"gemini-4-neon-low\tGemini 4 Neon (Low)",
		"gemini-pro-orchestrator-neon\tOrchestrator (Neon)",
		// The id ends like an effort but the name does not say so: it is a
		// model of its own.
		"tiny-max\tTiny Max",
		"claude-opus-5-5-medium\tClaude Opus 5.5 (Medium)",
	}, "\n")
	models := ParseAgyModels(listing)
	got := make([]string, 0, len(models))
	for _, model := range models {
		got = append(got, fmt.Sprintf("%s|%s|%s", model.ID, model.Name, strings.Join(model.Efforts, ",")))
	}
	want := []string{
		"gemini-4-neon|Gemini 4 Neon|low,high,xhigh",
		"gemini-pro-orchestrator-neon|Orchestrator (Neon)|",
		"tiny-max|Tiny Max|",
		"claude-opus-5-5|Claude Opus 5.5|medium",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("models = %q, want %q", got, want)
	}
	neon := models[0]
	for id, want := range map[string]bool{"gemini-4-neon": true, "gemini-4-neon-xhigh": true, "gemini-4-neon-medium": false, "gemini-4-neo": false} {
		if neon.Matches(id) != want {
			t.Errorf("Matches(%q) = %v, want %v", id, !want, want)
		}
	}
}

func TestAnEmptyPoolUsesTheOneItInheritsFrom(t *testing.T) {
	current := &Current{Provider: DriverProvider, ID: "zai/glm"}
	for name, tc := range map[string]struct {
		roles map[Role][]string
		role  Role
		want  string
	}{
		"its own":                  {map[Role][]string{Scout: {"a/b"}, Home: {"c/d"}}, Scout, "a/b"},
		"home's":                   {map[Role][]string{Home: {"c/d"}}, Implementer, "c/d"},
		"the workflow's":           {map[Role][]string{CodingOrchestrator: {"g/h"}, Home: {"c/d"}}, Implementer, "g/h"},
		"two steps up":             {map[Role][]string{OpsOrchestrator: {"e/f"}}, LinuxTechnician, "e/f"},
		"what the session runs on": {nil, Reviewer, "zai/glm"},
	} {
		if got := (ModelConfig{Roles: tc.roles}).ChainFor(tc.role, current); len(got) != 1 || got[0] != tc.want {
			t.Errorf("%s = %v, want %s", name, got, tc.want)
		}
	}
	if got := (ModelConfig{}).ChainFor(Scout, nil); got != nil {
		t.Errorf("with no model at all = %v", got)
	}
	if got := (&Current{Provider: DriverProvider, ID: "gemini-x"}).ModelKey(); got != DriverProvider+"/gemini-x" {
		t.Errorf("a bare id = %s", got)
	}
}

func TestClaudeOAuthIsABuiltinOnAnthropicsEndpoint(t *testing.T) {
	provider, ok := LookupProvider(nil, ProviderClaudeOAuth)
	if !ok {
		t.Fatalf("LookupProvider(%q) missing", ProviderClaudeOAuth)
	}
	if provider.BaseURL != "https://api.anthropic.com/v1" || provider.APIKeyEnv != "CLAUDE_CODE_OAUTH_TOKEN" || provider.API != DialectAnthropicMessages || !provider.SupportsTools() {
		t.Fatalf("claude-oauth = %+v, want anthropic's endpoint reading CLAUDE_CODE_OAUTH_TOKEN in the anthropic dialect with tools", provider)
	}
	if err := validateProviders(map[string]Provider{ProviderClaudeOAuth: {CacheRetention: CacheRetentionLong}}); err != nil {
		t.Fatalf("a config overriding only claude-oauth's retention: %v", err)
	}
	anthropic, ok := LookupProvider(nil, ProviderAnthropic)
	if !ok || anthropic.BaseURL != "https://api.anthropic.com/v1" || anthropic.APIKeyEnv != "ANTHROPIC_API_KEY" || anthropic.API != DialectAnthropicMessages || !anthropic.SupportsTools() {
		t.Fatalf("anthropic = %+v, %v, want the API-key entry unchanged", anthropic, ok)
	}
}

func TestSomewhatTooLongIsUsedAndMentioned(t *testing.T) {
	schema := mustSchema(t, StageResearch)
	long := validMarkdown(schema) + strings.Repeat("x", schema.MaxBytes)
	if got := schema.Validate(StageOutput{Stage: StageResearch, Outcome: OutcomeAdvance, Markdown: long}); len(got) != 0 {
		t.Fatalf("finished work was thrown away: %+v", got)
	}
	if note := schema.Over(long); !strings.Contains(note, "over its limit of 16384") {
		t.Fatalf("note = %q", note)
	}
	if note := schema.Over("short"); note != "" {
		t.Fatalf("note = %q", note)
	}
}

func TestDiscoverAdvanceNeedsItsPathsValue(t *testing.T) {
	schema := mustSchema(t, StageDiscover)
	markdown := validMarkdown(schema)
	got := schema.ValidateValue(StageOutput{Stage: StageDiscover, Outcome: OutcomeAdvance, Markdown: markdown})
	if !hasCode(got, ViolationValue) {
		t.Fatalf("advance without a value = %+v, want a value violation: the paths are how Execute finds the files", got)
	}
	if got := schema.ValidateValue(StageOutput{Stage: StageDiscover, Outcome: OutcomeBlocked, Markdown: markdown}); len(got) != 0 {
		t.Fatalf("blocked without a value = %+v, want no value violation", got)
	}
}

func TestDiscoverAdvanceRefusesAnEmptyPathsValue(t *testing.T) {
	schema := mustSchema(t, StageDiscover)
	markdown := validMarkdown(schema)
	got := schema.ValidateValue(StageOutput{Stage: StageDiscover, Outcome: OutcomeAdvance, Markdown: markdown, Value: json.RawMessage(`{"paths":[]}`)})
	if !hasCode(got, ViolationValue) {
		t.Fatalf("advance with paths [] = %+v, want a value violation: Execute needs a file to start from", got)
	}
	if got := schema.ValidateValue(StageOutput{Stage: StageDiscover, Outcome: OutcomeBlocked, Markdown: markdown, Value: json.RawMessage(`{"paths":[]}`)}); len(got) != 0 {
		t.Fatalf("blocked with paths [] = %+v, want no value violation", got)
	}
}

func TestDiscoverAdvanceAcceptsOnePath(t *testing.T) {
	schema := mustSchema(t, StageDiscover)
	markdown := validMarkdown(schema)
	if got := schema.ValidateValue(StageOutput{Stage: StageDiscover, Outcome: OutcomeAdvance, Markdown: markdown, Value: json.RawMessage(`{"paths":[{"path":"retry.go"}]}`)}); len(got) != 0 {
		t.Fatalf("advance with one path = %+v, want no value violation", got)
	}
}

func TestReviewReportTextRendersFindingsAsCitations(t *testing.T) {
	output := StageOutput{Stage: StageReview, Outcome: OutcomeChanges, Markdown: "## Verdict\nchanges", Value: json.RawMessage(`{"findings":[{"path":"retry.go","line":4,"problem":"drops the error"},{"path":"cache.go","problem":"no test"}]}`)}
	text, err := output.ReportText()
	if err != nil {
		t.Fatal(err)
	}
	want := "## Verdict\nchanges\n\n## Cited findings\n- retry.go:4 drops the error\n- cache.go no test"
	if text != want {
		t.Fatalf("report text = %q, want %q", text, want)
	}
}

func TestImplementReportTextRendersDeviationsAsASection(t *testing.T) {
	output := StageOutput{Stage: StageImplement, Outcome: OutcomeDone, Markdown: "## Changes\nEdited retry.go.", Value: json.RawMessage(`{"deviations":[{"path":"cache.go","why":"the retry needed a helper"}]}`)}
	text, err := output.ReportText()
	if err != nil {
		t.Fatal(err)
	}
	want := "## Changes\nEdited retry.go.\n\n## Deviations\n- cache.go: the retry needed a helper"
	if text != want {
		t.Fatalf("report text = %q, want %q", text, want)
	}
}

func TestOperateReportTextRendersNextStepsAsASection(t *testing.T) {
	output := StageOutput{Stage: StageOperate, Outcome: OutcomeDone, Markdown: "## Findings\nweb-1 is down.", Value: json.RawMessage(`{"next":["restart web-1"]}`)}
	text, err := output.ReportText()
	if err != nil {
		t.Fatal(err)
	}
	want := "## Findings\nweb-1 is down.\n\n## Next\n- restart web-1"
	if text != want {
		t.Fatalf("report text = %q, want %q", text, want)
	}
}

func TestReportTextRefusesAValueThatIsNotJSON(t *testing.T) {
	output := StageOutput{Stage: StageOperate, Outcome: OutcomeDone, Markdown: "## Findings\nweb-1 is down.", Value: json.RawMessage(`{"next":`)}
	if _, err := output.ReportText(); err == nil {
		t.Fatal("ReportText of a value that is not JSON returned no error")
	}
}

func TestReportTextRendersTheValueAsSections(t *testing.T) {
	output := StageOutput{Stage: StageDiscover, Outcome: OutcomeAdvance, Markdown: "## Findings\nThe cache is cold.", Value: json.RawMessage(`{"paths":[{"path":"internal/cache.go","lines":"12-40","note":"holds the cache"}]}`)}
	text, err := output.ReportText()
	if err != nil {
		t.Fatal(err)
	}
	want := "## Findings\nThe cache is cold.\n\n## Paths\n- internal/cache.go:12-40 holds the cache"
	if text != want {
		t.Fatalf("report text = %q, want %q", text, want)
	}
}

func TestReportTextKeepsTheMarkdownWithoutAValue(t *testing.T) {
	output := StageOutput{Stage: StageDiscover, Outcome: OutcomeBlocked, Markdown: "## Findings\nNo files found."}
	text, err := output.ReportText()
	if err != nil {
		t.Fatal(err)
	}
	if text != "## Findings\nNo files found." {
		t.Fatalf("report text = %q, want the markdown alone", text)
	}
}
