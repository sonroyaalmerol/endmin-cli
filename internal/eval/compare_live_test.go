//go:build eval

package eval_test

import (
	"encoding/json"
	"flag"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"text/tabwriter"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelsdev"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

var (
	liveReplays  = flag.String("replays", "", "JSON file with the commits to replay")
	liveVariants = flag.String("variants", "", "comma-separated variants to run; empty runs all")
	liveBudget   = flag.Float64("budget", 0, "US dollars the whole comparison may spend")
	liveTimeCap  = flag.Duration("time-cap", 45*time.Minute, "how long one run may take")
	liveFind     = flag.String("find", "", "repository to look for commits worth replaying in")
	liveFindMax  = flag.Int("find-max", 20, "commits -find looks for")
	liveDryRun   = flag.Bool("check-only", false, "check the replays without asking any model")
)

type scoreRow struct {
	passed, runs     int
	verified         int
	dollars          float64
	elapsed          time.Duration
	calls            int64
	passChanges      int64
	withdrawn, fixed int64
}

func TestLiveComparison(t *testing.T) {
	if *liveReplays == "" {
		t.Skip("give -replays=<file> to compare variants of the workflow")
	}
	replays, err := readReplays(*liveReplays)
	testkit.Must(t, err)
	chosen := variants
	if *liveVariants != "" {
		names := strings.Split(*liveVariants, ",")
		chosen = slices.DeleteFunc(slices.Clone(variants), func(v variant) bool { return !slices.Contains(names, v.name) })
		if len(chosen) != len(names) {
			t.Fatalf("-variants=%s names one that does not exist", *liveVariants)
		}
	}
	var ready []replayed
	for _, r := range replays {
		prepared, err := prepareReplay(t, r)
		if err != nil {
			t.Fatalf("%s %s: %v", r.Repo, r.Commit, err)
		}
		t.Logf("%s: %d hidden test files, %s", prepared.name, len(prepared.hidden), strings.Join(prepared.test, " "))
		ready = append(ready, prepared)
	}
	if *liveDryRun {
		return
	}
	if *liveBudget <= 0 || *liveAgentDir == "" {
		t.Fatal("want -agent-dir with the models and keys to use, and a positive -budget")
	}
	models, keys := savedModels(t, *liveAgentDir)
	rows := make([]scoreRow, len(chosen))
	spent := 0.0
	// Every variant does a commit before the next commit starts, so a budget
	// that runs out leaves them equally far.
	for i, r := range replays {
		for v, variant := range chosen {
			for sample := range *liveSamples {
				if spent >= *liveBudget {
					t.Logf("the budget of $%.2f is spent", *liveBudget)
					report(t, chosen, rows)
					return
				}
				name := fmt.Sprintf("%s/%s/%d", ready[i].name, variant.name, sample+1)
				t.Run(name, func(t *testing.T) {
					fresh, err := prepareReplay(t, r)
					testkit.Must(t, err)
					result, runErr := runPipeline(t, pipeline{
						variant: variant, models: models, keys: keys, env: fresh.env, dir: fresh.dir, prompt: fresh.prompt, elapsed: *liveTimeCap,
						limit: caps{turns: *liveTurnCap, dollars: min(*liveCostCap, *liveBudget-spent), pricing: modelsdev.Live{}},
					})
					scoreErr := fresh.score(t, fresh.dir)
					spent += result.tally.CostUSD
					row := &rows[v]
					row.runs++
					row.dollars += result.tally.CostUSD
					row.elapsed += result.elapsed
					row.calls += result.tally.Calls
					row.passChanges += result.reviews[metrics.ReviewSubject(metrics.ReviewPass, "changes")]
					row.withdrawn += result.reviews[metrics.ReviewSubject(metrics.ReviewPass, metrics.FindingsWithdrawn)]
					row.fixed += result.reviews[metrics.ReviewSubject(metrics.ReviewPass, metrics.FindingsFixed)]
					if runErr == nil {
						row.verified++
					}
					if scoreErr == nil {
						row.passed++
					}
					t.Logf("passed %t, run %v, $%.3f, %d calls, %v, reviews %v", scoreErr == nil, runErr, result.tally.CostUSD, result.tally.Calls, result.elapsed.Round(time.Second), result.reviews)
					if scoreErr != nil {
						t.Logf("score: %v", scoreErr)
					}
				})
			}
		}
	}
	report(t, chosen, rows)
}

// maxReplayLines keeps commits a run can do in one go.
const maxReplayLines = 400

// TestFindReplays prints the recent commits of a repository whose own tests
// tell the change from its absence, as a file for -replays.
func TestFindReplays(t *testing.T) {
	if *liveFind == "" {
		t.Skip("give -find=<repository> to look for commits to replay")
	}
	log, err := gitText(t.Context(), *liveFind, "log", "--no-merges", "-n", strconv.Itoa(*liveFindMax*20), "--format=%x00%H", "--numstat")
	testkit.Must(t, err)
	var found []replay
	for entry := range strings.SplitSeq(log, "\x00") {
		commit, files, _ := strings.Cut(strings.TrimSpace(entry), "\n")
		if commit == "" || len(found) == *liveFindMax {
			continue
		}
		tests, sources, lines := 0, 0, 0
		for file := range strings.SplitSeq(strings.TrimSpace(files), "\n") {
			fields := strings.Split(file, "\t")
			if len(fields) != 3 {
				continue
			}
			if isReplayTest(fields[2]) {
				tests++
				continue
			}
			added, addErr := strconv.Atoi(fields[0])
			removed, removeErr := strconv.Atoi(fields[1])
			if addErr != nil || removeErr != nil {
				continue
			}
			sources++
			lines += added + removed
		}
		if tests == 0 || sources == 0 || lines > maxReplayLines {
			continue
		}
		candidate := replay{Repo: *liveFind, Commit: commit}
		if _, err := prepareReplay(t, candidate); err != nil {
			reason, _, _ := strings.Cut(err.Error(), "\n")
			t.Logf("%.8s: %s", commit, reason)
			continue
		}
		found = append(found, candidate)
	}
	out, err := json.MarshalIndent(found, "", "  ")
	testkit.Must(t, err)
	t.Logf("%d commits\n%s", len(found), out)
}

func savedModels(t *testing.T, agentDir string) (spec.ModelConfig, map[string]string) {
	t.Helper()
	saved, err := settings.Open(agentDir)
	testkit.Must(t, err)
	defer func() { testkit.Must(t, saved.Close()) }()
	doc, err := saved.ModelConfigDoc()
	testkit.Must(t, err)
	var models spec.ModelConfig
	testkit.Must(t, json.Unmarshal(doc, &models))
	resolver := llm.KeyResolver{AgentDir: agentDir, Secrets: saved}
	keys := map[string]string{}
	for role, pool := range models.Roles {
		for _, model := range pool {
			provider, _, _ := strings.Cut(model, "/")
			if _, seen := keys[provider]; seen {
				continue
			}
			key, err := resolver.APIKey(t.Context(), provider)
			if err != nil || key == "" {
				t.Logf("%s: no saved API key for %s, so its models are skipped", role, provider)
				continue
			}
			keys[provider] = key
		}
	}
	if len(keys) == 0 {
		t.Fatal("no provider has a saved API key")
	}
	return models, keys
}

func report(t *testing.T, chosen []variant, rows []scoreRow) {
	t.Helper()
	var out strings.Builder
	table := tabwriter.NewWriter(&out, 0, 0, 2, ' ', 0)
	line := func(format string, args ...any) {
		_, err := fmt.Fprintf(table, format, args...)
		testkit.Must(t, err)
	}
	line("variant\tpassed\tfinished\tdollars\tper pass\ttime\tcalls\tpasses sent back\tfixed\twithdrawn\n")
	for i, v := range chosen {
		r := rows[i]
		each := "-"
		if r.passed > 0 {
			each = fmt.Sprintf("%.2f", r.dollars/float64(r.passed))
		}
		line("%s\t%d/%d\t%d\t%.2f\t%s\t%v\t%d\t%d\t%d\t%d\n", v.name, r.passed, r.runs, r.verified, r.dollars, each, r.elapsed.Round(time.Second), r.calls, r.passChanges, r.fixed, r.withdrawn)
	}
	testkit.Must(t, table.Flush())
	t.Logf("\n%s", out.String())
}
