package hindsight

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func openTestEngine(t *testing.T, agentDir, repoID string) *Engine {
	t.Helper()
	e, err := Open(agentDir, repoID)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	tick := 0
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	e.now = func() time.Time {
		tick++
		return start.Add(time.Duration(tick) * time.Second)
	}
	return e
}

func bashArgs(t *testing.T, command string) json.RawMessage {
	t.Helper()
	args, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		t.Fatal(err)
	}
	return args
}

func enableFixRule(t *testing.T, e *Engine) Rule {
	t.Helper()
	failArgs := bashArgs(t, "go test ./a/...")
	okArgs := bashArgs(t, "go test -count=1 ./a/...")
	for range promoteN {
		e.Observe("s", "bash", failArgs, "error: build failed", true)
		e.Observe("s", "bash", okArgs, "ok", false)
	}
	for _, r := range e.Rules() {
		if r.Source == SourceFix && r.Enabled {
			return r
		}
	}
	t.Fatalf("no enabled fix rule was mined from two fail-then-success cycles")
	return Rule{}
}

func TestRepeatBreakerWarnsOnlyOnThirdIdenticalFailure(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	args := bashArgs(t, "go test ./x/...")
	for i := 1; i <= 2; i++ {
		if notes := e.Observe("s", "bash", args, "FAIL: error x", true); len(notes) != 0 {
			t.Fatalf("Observe #%d returned %q, want no note before the third identical failure", i, notes)
		}
	}
	notes := e.Observe("s", "bash", args, "FAIL: error x", true)
	if len(notes) != 1 || !strings.Contains(notes[0], "3 times") {
		t.Fatalf("third identical failure returned %q, want one note saying the call failed 3 times", notes)
	}
}

func TestFixRulePromotesAfterTwoSightingsAndWarnsOnMatchingArg(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	failArgs := bashArgs(t, "go test ./a/...")
	okArgs := bashArgs(t, "go test -count=1 ./a/...")

	e.Observe("s", "bash", failArgs, "error: build failed", true)
	e.Observe("s", "bash", okArgs, "ok", false)
	rules := e.Rules()
	if len(rules) != 1 {
		t.Fatalf("Rules = %d after one fail-then-success cycle, want the single candidate kept", len(rules))
	}
	if rules[0].Enabled {
		t.Fatalf("candidate enabled after Seen=%d, want it disabled until Seen reaches %d", rules[0].Seen, promoteN)
	}
	if v := e.Check("s", "bash", failArgs); len(v.Notes) != 0 || v.Refuse {
		t.Fatalf("Check against a disabled candidate gave %+v, want no note and no refusal", v)
	}

	e.Observe("s", "bash", failArgs, "error: build failed", true)
	e.Observe("s", "bash", okArgs, "ok", false)
	rules = e.Rules()
	if len(rules) != 1 || !rules[0].Enabled || rules[0].Source != SourceFix {
		t.Fatalf("Rules = %+v after two cycles, want one enabled fix rule", rules)
	}

	v := e.Check("s", "bash", bashArgs(t, "go test ./a/..."))
	if len(v.Notes) != 1 || !strings.Contains(v.Notes[0], "go test -count=1 ./a/...") {
		t.Fatalf("Check with a matching arg returned %q, want one note naming the working call", v.Notes)
	}
	if v.Refuse {
		t.Fatalf("Check refused on a default warn rule, want Refuse false")
	}
}

func TestCheckRefusesWhenRuleActionIsRefuse(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	r := enableFixRule(t, e)
	if err := e.Set(r.ID, true, ActionRefuse); err != nil {
		t.Fatalf("Set refuse: %v", err)
	}
	v := e.Check("s", "bash", bashArgs(t, "go test ./a/..."))
	if again := e.Check("s", "bash", bashArgs(t, "go test ./a/...")); !again.Refuse || len(again.Notes) != 1 {
		t.Fatalf("repeat refusal lost its explanation: %+v", again)
	}
	if !v.Refuse {
		t.Fatalf("Check returned Refuse false, want true after the rule action was set to refuse")
	}
}

func TestObserveCountsHelpOnlyForTheLatestCheck(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	r := enableFixRule(t, e)
	e.Check("s", "bash", bashArgs(t, "go test ./a/..."))
	other := bashArgs(t, "go test -run TestOther ./b/...")
	e.Check("s", "bash", other)
	e.Observe("s", "bash", other, "ok", false)
	got := ruleByID(e.Rules(), r.ID)
	if got == nil || got.Helped != 0 {
		t.Fatalf("rule after a success whose Check matched nothing = %+v, want Helped 0 so a refused call's match does not count as helped", got)
	}
}

func TestAutoRetireDisablesRuleAfterFiveUnhelpedHits(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	r := enableFixRule(t, e)
	args := bashArgs(t, "go test ./a/...")
	for i := 1; i <= retireHits; i++ {
		e.Check("s", "bash", args)
		e.Observe("s", "bash", args, "error: build failed", true)
		if i < retireHits {
			if got := ruleByID(e.Rules(), r.ID); got == nil || !got.Enabled {
				t.Fatalf("rule disabled after %d hits, want it live until %d unhelped hits", i, retireHits)
			}
		}
	}
	got := ruleByID(e.Rules(), r.ID)
	if got == nil || got.Enabled {
		t.Fatalf("rule after %d unhelped hits = %+v, want it auto-retired", retireHits, got)
	}
}

func TestRetiredRuleIsNotReenabledByNewSightings(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	r := enableFixRule(t, e)
	args := bashArgs(t, "go test ./a/...")
	for range retireHits {
		e.Check("s", "bash", args)
		e.Observe("s", "bash", args, "error: build failed", true)
	}
	failArgs := bashArgs(t, "go test ./a/...")
	okArgs := bashArgs(t, "go test -count=1 ./a/...")
	for range promoteN {
		e.Observe("s", "bash", failArgs, "error: build failed", true)
		e.Observe("s", "bash", okArgs, "ok", false)
	}
	got := ruleByID(e.Rules(), r.ID)
	if got == nil {
		t.Fatalf("retired rule %q disappeared instead of staying listed as disabled", r.ID)
	}
	if got.Enabled {
		t.Fatalf("retired rule re-enabled after new sightings (seen=%d hits=%d helped=%d)", got.Seen, got.Hits, got.Helped)
	}
}

func TestRepeatSightingKeepsTheFixHint(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	r := enableFixRule(t, e)
	args := bashArgs(t, "go test ./a/...")
	for range repeatK {
		e.Observe("s", "bash", args, "error: build failed", true)
	}
	got := ruleByID(e.Rules(), r.ID)
	if got == nil || !strings.Contains(got.Hint, "go test -count=1 ./a/...") {
		t.Fatalf("rule hint after repeated failures = %+v, want the working call kept in the hint", got)
	}
}

func TestAutoRetireSparesUserSetRule(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	r := enableFixRule(t, e)
	if err := e.Set(r.ID, true, ""); err != nil {
		t.Fatalf("Set: %v", err)
	}
	args := bashArgs(t, "go test ./a/...")
	for range retireHits {
		e.Check("s", "bash", args)
		e.Observe("s", "bash", args, "error: build failed", true)
	}
	got := ruleByID(e.Rules(), r.ID)
	if got == nil || !got.Enabled {
		t.Fatalf("user-set rule after %d unhelped hits = %+v, want it kept enabled", retireHits, got)
	}
}

func TestSecretInErrorLineCreatesNoRule(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	token := "ghp" + "_" + "aB3dE5fG7hJ9kL1mN3pQ5rS7tU9vW1xY3z45"
	args := bashArgs(t, "git push")
	result := "error: auth with " + token + " failed"
	for range repeatK {
		if notes := e.Observe("s", "bash", args, result, true); len(notes) != 0 {
			t.Fatalf("Observe returned %q for a secret-bearing error, want no note", notes)
		}
	}
	if rules := e.Rules(); len(rules) != 0 {
		t.Fatalf("Rules = %+v after repeated secret-bearing failures, want nothing learned", rules)
	}
}

func TestSecretInCommandCreatesNoRule(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	token := "ghp" + "_" + "aB3dE5fG7hJ9kL1mN3pQ5rS7tU9vW1xY3z45"
	args := bashArgs(t, "curl -H 'Authorization: Bearer "+token+"' https://x")
	for range repeatK {
		if notes := e.Observe("s", "bash", args, "error: request failed", true); len(notes) != 0 {
			t.Fatalf("Observe returned %q for a secret-bearing command, want no note", notes)
		}
	}
	if rules := e.Rules(); len(rules) != 0 {
		t.Fatalf("Rules = %+v after repeated secret-bearing commands, want nothing learned", rules)
	}
}

func TestRulesPersistAcrossEngines(t *testing.T) {
	dir := t.TempDir()
	first := openTestEngine(t, dir, "repo")
	r := enableFixRule(t, first)

	second, err := Open(dir, "repo")
	if err != nil {
		t.Fatalf("Open second engine: %v", err)
	}
	got := ruleByID(second.Rules(), r.ID)
	if got == nil || !got.Enabled {
		t.Fatalf("second engine rules = %+v, want enabled rule %q persisted on disk", second.Rules(), r.ID)
	}
}

func TestCheckPicksUpEditFromAnotherEngine(t *testing.T) {
	dir := t.TempDir()
	first := openTestEngine(t, dir, "repo")
	r := enableFixRule(t, first)
	args := bashArgs(t, "go test ./a/...")
	if v := first.Check("s", "bash", args); len(v.Notes) != 1 {
		t.Fatalf("Check before the edit returned %q, want the enabled rule's note", v.Notes)
	}

	second, err := Open(dir, "repo")
	if err != nil {
		t.Fatalf("Open second engine: %v", err)
	}
	if err := second.Set(r.ID, false, ""); err != nil {
		t.Fatalf("second Set: %v", err)
	}
	later := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(Path(dir, "repo"), later, later); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
	if v := first.Check("other", "bash", args); len(v.Notes) != 0 {
		t.Fatalf("Check after another engine disabled the rule returned %q, want no note", v.Notes)
	}
}

func TestFixRulePromotesWhenSecondSightingNamesAnotherFix(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	failArgs := bashArgs(t, "go test ./a/...")
	e.Observe("s", "bash", failArgs, "error: build failed", true)
	e.Observe("s", "bash", bashArgs(t, "go test -count=1 ./a/..."), "ok", false)

	e.Observe("s", "bash", failArgs, "error: build failed", true)
	e.Observe("s", "bash", bashArgs(t, "go test -race ./a/..."), "ok", false)
	rules := e.Rules()
	if len(rules) != 1 || !rules[0].Enabled || !strings.Contains(rules[0].Hint, "go test -race ./a/...") {
		t.Fatalf("Rules = %+v after two cycles with different working calls, want one enabled fix rule naming go test -race ./a/...", rules)
	}
}

func TestEnabledRuleHintUpdateIsPersisted(t *testing.T) {
	dir := t.TempDir()
	e := openTestEngine(t, dir, "repo")
	enableFixRule(t, e)
	failArgs := bashArgs(t, "go test ./a/...")
	okArgs := bashArgs(t, "go test -count=2 ./b/...")
	e.Observe("s", "bash", failArgs, "error: build failed", true)
	e.Observe("s", "bash", okArgs, "ok", false)

	second, err := Open(dir, "repo")
	if err != nil {
		t.Fatalf("Open second engine: %v", err)
	}
	got := ruleByID(second.Rules(), RuleID("bash", ArgPattern("go test ./a/..."), ErrorLine("error: build failed")))
	if got == nil || !strings.Contains(got.Hint, "go test -count=2 ./b/...") {
		t.Fatalf("rule reloaded from disk = %+v, want the updated hint naming go test -count=2 ./b/...", got)
	}
}

func TestFixMinedWhenSuccessIsThreeCallsAfterFailure(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	e.Observe("s", "bash", bashArgs(t, "go test ./a/..."), "error: build failed", true)
	e.Observe("s", "other1", json.RawMessage(`{}`), "ok", false)
	e.Observe("s", "other2", json.RawMessage(`{}`), "ok", false)
	e.Observe("s", "bash", bashArgs(t, "go test -count=1 ./a/..."), "ok", false)

	var fix *Rule
	for _, r := range e.Rules() {
		if r.Source == SourceFix {
			fix = &r
			break
		}
	}
	if fix == nil {
		t.Fatalf("Rules = %+v, want a fix candidate when the success is %d calls after the failure", e.Rules(), fixWindow)
	}
}

func TestFixNotMinedWhenSuccessIsFourCallsAfterFailure(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	e.Observe("s", "bash", bashArgs(t, "go test ./a/..."), "error: build failed", true)
	for _, tool := range []string{"other1", "other2", "other3"} {
		e.Observe("s", tool, json.RawMessage(`{}`), "ok", false)
	}
	e.Observe("s", "bash", bashArgs(t, "go test -count=1 ./a/..."), "ok", false)

	for _, r := range e.Rules() {
		if r.Source == SourceFix {
			t.Fatalf("Rules = %+v, want no fix rule when the success is %d calls after the failure (window %d)", e.Rules(), fixWindow+1, fixWindow)
		}
	}
}

func TestHelpedRuleStaysEnabledPastRetireHits(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	r := enableFixRule(t, e)
	args := bashArgs(t, "go test ./a/...")
	e.Check("s", "bash", args)
	e.Observe("s", "bash", args, "ok", false)
	if got := ruleByID(e.Rules(), r.ID); got == nil || got.Helped != 1 {
		t.Fatalf("rule after one matched success = %+v, want Helped 1", got)
	}

	for range retireHits {
		e.Check("s", "bash", args)
		e.Observe("s", "bash", args, "error: build failed", true)
	}
	got := ruleByID(e.Rules(), r.ID)
	if got == nil || !got.Enabled || got.UserSet {
		t.Fatalf("helped rule after %d more failing hits = %+v, want it kept enabled without a user edit", retireHits, got)
	}
}

func ruleByID(rules []Rule, id string) *Rule {
	for i := range rules {
		if rules[i].ID == id {
			return &rules[i]
		}
	}
	return nil
}

func TestReplayWarnsOnceForTheSamePathPerSession(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	fail := json.RawMessage(`{"argv":["go","test","./core/..."]}`)
	ok := json.RawMessage(`{"argv":["go","test","-race","./core/..."]}`)
	for range promoteN {
		e.Observe("learn", "run_program", fail, "error: build failed", true)
		e.Observe("learn", "run_program", ok, "ok", false)
	}
	var notes int
	for _, session := range []string{"first", "second"} {
		for i, args := range []json.RawMessage{
			json.RawMessage(`{"argv":["go","test","./internal/llm/agent/..."]}`),
			fail, fail,
		} {
			got := e.Check(session, "run_program", args)
			notes += len(got.Notes)
			if (len(got.Notes) == 1) != (i == 1) {
				t.Errorf("session %s call %d notes = %v", session, i, got.Notes)
			}
			e.Observe(session, "run_program", args, "ok", false)
		}
	}
	t.Logf("six replayed calls received %d notes", notes)
}

func BenchmarkCheck(b *testing.B) {
	e, err := Open(b.TempDir(), "repo")
	if err != nil {
		b.Fatal(err)
	}
	args := json.RawMessage(`{"argv":["go","test","./core/..."]}`)
	for range promoteN {
		e.Observe("learn", "run_program", args, "error: build failed", true)
		e.Observe("learn", "run_program", json.RawMessage(`{"argv":["go","test","-race","./core/..."]}`), "ok", false)
	}
	b.ReportAllocs()
	for b.Loop() {
		e.Check("run", "run_program", args)
	}
}

func BenchmarkObserve(b *testing.B) {
	e, err := Open(b.TempDir(), "repo")
	if err != nil {
		b.Fatal(err)
	}
	args := json.RawMessage(`{"path":"internal/storage/hindsight/engine.go"}`)
	result := strings.Repeat("a line of the file that was read\n", 500)
	b.ReportAllocs()
	for b.Loop() {
		e.Observe("run", "read_file", args, result, false)
	}
}

func TestFixSkipsUnrelatedSuccess(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	e.Observe("s", "read_file", json.RawMessage(`{"path":"internal/llm/agent"}`), "not found", true)
	e.Observe("s", "read_file", json.RawMessage(`{"path":"core"}`), "ok", false)
	if rules := e.Rules(); len(rules) != 0 {
		t.Fatalf("unrelated reads produced rules %v", rules)
	}
}

func TestForgettingASessionKeepsTheRulesItTaught(t *testing.T) {
	e := openTestEngine(t, t.TempDir(), "repo")
	call := observed{tool: "run_program", args: `{"command":"deploy web"}`, result: "error: missing target", failed: true}
	for range repeatK {
		observe(e, "worker", call)
	}
	learned := len(e.Rules())
	e.Forget("worker")
	if len(e.sessions) != 0 || learned == 0 || len(e.Rules()) != learned {
		t.Fatalf("%d sessions and %d of %d rules left, want no session and every rule", len(e.sessions), len(e.Rules()), learned)
	}
}
