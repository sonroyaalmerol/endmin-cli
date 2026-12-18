package hindsight

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestStoreRoundTripPreservesRulesAndPerm(t *testing.T) {
	dir := t.TempDir()
	path := Path(dir, "repo1")
	if want := filepath.Join(dir, "hindsight", "repo1.json"); path != want {
		t.Fatalf("Path = %q, want %q", path, want)
	}
	if got := Path(dir, ""); got != filepath.Join(dir, "hindsight", "default.json") {
		t.Fatalf("Path with empty repo id = %q, want the default file so a repo-less session still persists", got)
	}
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	s, err := Load(path)
	if err != nil {
		t.Fatalf("Load missing file: %v", err)
	}
	s.now = func() time.Time { return now }
	stored := s.Upsert(Rule{
		Tool:       "bash",
		ArgPattern: ArgPattern("go test ./a/..."),
		Signature:  "command failed with exit <n>",
		Hint:       "use the full package path",
		Source:     SourceFix,
	})
	if err := s.Set(stored.ID, true, ActionRefuse); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if err := s.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat saved file: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("saved file mode = %#o, want 0600 so other local users cannot read learned hints", perm)
		}
	}
	reloaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load after Save: %v", err)
	}
	want := s.Rules()
	if len(want) != 1 {
		t.Fatalf("Rules = %d, want the one saved rule", len(want))
	}
	if got := reloaded.Rules(); !reflect.DeepEqual(got, want) {
		t.Fatalf("reloaded rules = %+v, want %+v", got, want)
	}
}

func TestStoreMissingFileLoadsEmpty(t *testing.T) {
	s, err := Load(filepath.Join(t.TempDir(), "none.json"))
	if err != nil {
		t.Fatalf("Load missing file: %v, want an empty store without an error", err)
	}
	if got := s.Rules(); len(got) != 0 {
		t.Fatalf("missing file loaded %d rules, want none", len(got))
	}
}

func TestStoreInvalidPatternLoadsDisabled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rules.json")
	data, err := json.Marshal(storeFile{Rules: []Rule{{
		ID:         "badpattern",
		Tool:       "bash",
		ArgPattern: "(",
		Enabled:    true,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	rules := s.Rules()
	if len(rules) != 1 {
		t.Fatalf("Rules = %d, want the broken rule kept so the user can see it", len(rules))
	}
	if rules[0].Enabled {
		t.Fatalf("rule with pattern %q loaded enabled, want it disabled because it cannot compile", rules[0].ArgPattern)
	}
	if err := s.Set(rules[0].ID, true, ""); err == nil {
		t.Fatalf("Set enabled a rule whose pattern %q cannot compile, want an error", rules[0].ArgPattern)
	}
}

func TestStoreUpsertMergesSeen(t *testing.T) {
	s, err := Load(filepath.Join(t.TempDir(), "rules.json"))
	if err != nil {
		t.Fatal(err)
	}
	candidate := Rule{Tool: "bash", ArgPattern: ArgPattern("go test ./a/..."), Signature: "command failed", Source: SourceRepeat}
	first := s.Upsert(candidate)
	second := s.Upsert(candidate)
	if first.ID != second.ID {
		t.Fatalf("same lesson got IDs %q and %q, want one rule", first.ID, second.ID)
	}
	if got := len(s.Rules()); got != 1 {
		t.Fatalf("Rules = %d, want the repeated lesson folded into one rule", got)
	}
	if second.Seen != 2 {
		t.Fatalf("Seen = %d after two sightings, want 2 so promotion can count them", second.Seen)
	}
	if second.Action != ActionWarn {
		t.Fatalf("Action = %q, want default %q", second.Action, ActionWarn)
	}
}

func TestStoreUpsertEvictsOldestBeyondMaxRules(t *testing.T) {
	s, err := Load(filepath.Join(t.TempDir(), "rules.json"))
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	tick := 0
	s.now = func() time.Time {
		tick++
		return base.Add(time.Duration(tick) * time.Second)
	}
	firstID := ""
	newestID := ""
	for i := 0; i <= maxRules; i++ {
		r := s.Upsert(Rule{
			Tool:       "bash",
			ArgPattern: "^cmd" + strconv.Itoa(i) + "$",
			Signature:  "sig",
		})
		if i == 0 {
			firstID = r.ID
		}
		if i == maxRules {
			newestID = r.ID
		}
	}
	rules := s.Rules()
	if len(rules) != maxRules {
		t.Fatalf("Rules = %d after %d upserts, want the store capped at maxRules %d", len(rules), maxRules+1, maxRules)
	}
	for _, r := range rules {
		if r.ID == firstID {
			t.Fatalf("eviction kept the oldest rule %q, want it dropped in favour of newer lessons", firstID)
		}
	}
	if rules[0].ID != newestID {
		t.Fatalf("first rule listed = %q, want the newest %q so Rules sorts by UpdatedAt desc", rules[0].ID, newestID)
	}
}

func TestStoreSetRejectsBadActionAndUnknownRule(t *testing.T) {
	s, err := Load(filepath.Join(t.TempDir(), "rules.json"))
	if err != nil {
		t.Fatal(err)
	}
	r := s.Upsert(Rule{Tool: "bash", ArgPattern: ArgPattern("ls"), Signature: "failed"})
	if err := s.Set(r.ID, true, "explode"); err == nil || !strings.Contains(err.Error(), "bad action") {
		t.Fatalf("Set with bad action gave %v, want an error naming the bad action", err)
	}
	if err := s.Set("nosuchrule", true, ""); err == nil || !strings.Contains(err.Error(), "no rule") {
		t.Fatalf("Set with unknown id gave %v, want a no-rule error", err)
	}
	if err := s.Delete("nosuchrule"); err == nil || !strings.Contains(err.Error(), "no rule") {
		t.Fatalf("Delete with unknown id gave %v, want a no-rule error", err)
	}
}

func TestStoreReloadPicksUpAnotherWritersSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rules.json")
	first, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	first.Upsert(Rule{Tool: "bash", ArgPattern: ArgPattern("ls"), Signature: "failed"})
	if err := first.Save(); err != nil {
		t.Fatal(err)
	}
	second, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	added := second.Upsert(Rule{Tool: "read", ArgPattern: ArgPattern("a.go"), Signature: "no such file"})
	if err := second.Save(); err != nil {
		t.Fatal(err)
	}
	later := first.mod.Add(2 * time.Second)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	if err := first.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	found := false
	for _, r := range first.Rules() {
		if r.ID == added.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("Reload did not pick up rule %q saved by another writer", added.ID)
	}
}

func TestStoreReloadKeepsMemoryWhenFileUnchanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rules.json")
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	s.Upsert(Rule{Tool: "bash", ArgPattern: ArgPattern("ls"), Signature: "failed"})
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	unsaved := s.Upsert(Rule{Tool: "read", ArgPattern: ArgPattern("a.go"), Signature: "no such file"})
	if err := s.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if s.rule(unsaved.ID) == nil {
		t.Fatalf("Reload discarded the unsaved rule %q although the file mtime did not change", unsaved.ID)
	}
}
