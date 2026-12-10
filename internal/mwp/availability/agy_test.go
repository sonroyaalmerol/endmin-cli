package availability

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/snry-agy/internal/mwp/modelconfig"
	"github.com/sonroyaalmerol/snry-agy/internal/mwp/ports"
)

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
	want := []ports.Model{
		{Provider: modelconfig.AntigravityProvider, ID: "gemini-4-hydrogen-low", Name: "Gemini 4 Hydrogen (Low)", ProviderName: AgyProviderName},
		{Provider: modelconfig.AntigravityProvider, ID: "gemini-4-carbon-medium", Name: "Gemini 4 Carbon (Medium)", ProviderName: AgyProviderName},
		{Provider: modelconfig.AntigravityProvider, ID: "gemini-pro-orchestrator", Name: "Orchestrator (Carbon)", ProviderName: AgyProviderName},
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

func TestQuotaFirstKeepsEachGroupsOrder(t *testing.T) {
	models := []ports.Model{
		{Provider: "anthropic", ID: "a"},
		{Provider: "zai", ID: "z1"},
		{Provider: "custom", ID: "c"},
		{Provider: "ollama-cloud", ID: "o"},
		{Provider: "zai", ID: "z2"},
		{Provider: "opencode-go", ID: "g"},
	}
	got := QuotaFirst(models)
	want := []string{"zai/z1", "ollama-cloud/o", "zai/z2", "opencode-go/g", "anthropic/a", "custom/c"}
	if !slices.Equal(ports.Keys(got), want) {
		t.Fatalf("QuotaFirst = %q, want %q", ports.Keys(got), want)
	}
	if !slices.Equal(ports.Keys(models), []string{"anthropic/a", "zai/z1", "custom/c", "ollama-cloud/o", "zai/z2", "opencode-go/g"}) {
		t.Fatalf("QuotaFirst must not reorder its input: %q", ports.Keys(models))
	}
	if got := QuotaFirst(nil); len(got) != 0 {
		t.Fatalf("QuotaFirst(nil) = %q", ports.Keys(got))
	}
}
