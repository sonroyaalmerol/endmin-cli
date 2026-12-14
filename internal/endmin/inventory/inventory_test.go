package inventory_test

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/inventory"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

var (
	piListed = []ports.Model{
		{Provider: "zai", ID: "glm-5.4", Name: "GLM-5.4"},
		{Provider: "ollama-cloud", ID: "mimo-v2.6-flash", Name: "Mimo"},
		{Provider: "anthropic", ID: "claude-sonnet-5-5", Name: "Sonnet"},
	}
	agyListed = []ports.Model{
		{Provider: modelconfig.DriverProvider, ID: "gemini-4-hydrogen-low", Name: "Gemini 4 Hydrogen (Low)"},
		{Provider: modelconfig.DriverProvider, ID: "gemini-4-carbon-medium", Name: "Gemini 4 Carbon (Medium)"},
	}
	full = inventory.NewSet(piListed, nil, agyListed, nil)
)

func wantStrings(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
}

func wantMissing(t *testing.T, missing *inventory.Missing, text string) {
	t.Helper()
	if missing == nil || missing.Error() != text {
		t.Fatalf("missing = %v, want %q", missing, text)
	}
}

func TestNewSetKeepsWorkerOrderAndKeysAntigravity(t *testing.T) {
	workerModels := []ports.Model{
		{Provider: "anthropic", ID: "claude"},
		{Provider: "zai", ID: "glm"},
		{Provider: "", ID: "orphan"},
		{Provider: "ollama-cloud", ID: ""},
		{Provider: "opencode-go", ID: "mimo"},
	}
	agy := []ports.Model{
		{Provider: "something-else", ID: "gemini-x"},
		{ID: ""},
		{Provider: "antigravity", ID: "gemini-y"},
	}
	set := inventory.NewSet(workerModels, nil, agy, nil)
	wantStrings(t, set.WorkerKeys(), "anthropic/claude", "zai/glm", "opencode-go/mimo")
	wantStrings(t, set.AgyKeys(), "antigravity/gemini-x", "antigravity/gemini-y")
	wantStrings(t, set.AgyIDs(), "gemini-x", "gemini-y")
	if !set.WorkerListed("zai/glm") || !set.WorkerListed("anthropic/claude") || set.WorkerListed("antigravity/gemini-x") || set.WorkerListed("orphan") {
		t.Fatalf("WorkerListed mismatch: %q", set.WorkerKeys())
	}
	if !set.AgyListed("gemini-x") || !set.AgyListed("antigravity/gemini-y") || set.AgyListed("zai/glm") || set.AgyListed("") {
		t.Fatalf("AgyListed mismatch: %q", set.AgyKeys())
	}
	if got := full.Worker[0].Name; got != "GLM-5.4" {
		t.Fatalf("the harness entry must keep its name: %+v", full.Worker[0])
	}

	unreadable := inventory.NewSet(workerModels, errors.New("offline"), agy, errors.New("no agy"))
	if len(unreadable.Worker) != 0 || len(unreadable.Agy) != 0 || unreadable.WorkerErr == nil || unreadable.AgyErr == nil {
		t.Fatalf("an unreadable inventory counts as empty and keeps its error: %+v", unreadable)
	}
}

func TestResolveFindsKeysAndUniqueBareIds(t *testing.T) {
	model, err := full.Resolve("ollama-cloud/mimo-v2.6-flash")
	if err != nil || model != piListed[1] {
		t.Fatalf("Resolve(worker key) = (%+v, %v)", model, err)
	}
	model, err = full.Resolve("  antigravity/gemini-4-carbon-medium ")
	if err != nil || model.Key() != "antigravity/gemini-4-carbon-medium" || model.Name != "Gemini 4 Carbon (Medium)" {
		t.Fatalf("Resolve(agy key) = (%+v, %v)", model, err)
	}
	model, err = full.Resolve("gemini-4-carbon-medium")
	if err != nil || model.Key() != "antigravity/gemini-4-carbon-medium" {
		t.Fatalf("Resolve(bare agy id) = (%+v, %v)", model, err)
	}
	model, err = full.Resolve("claude-sonnet-5-5")
	if err != nil || model.Key() != "anthropic/claude-sonnet-5-5" {
		t.Fatalf("Resolve(bare worker id unique across inventories) = (%+v, %v)", model, err)
	}
	slashes := inventory.NewSet([]ports.Model{{Provider: "openrouter", ID: "anthropic/claude-3.5-sonnet"}}, nil, nil, nil)
	if model, err = slashes.Resolve("openrouter/anthropic/claude-3.5-sonnet"); err != nil || model.ID != "anthropic/claude-3.5-sonnet" {
		t.Fatalf("Resolve must split the key on the first slash: (%+v, %v)", model, err)
	}
}

func TestResolveReportsMissingAndAmbiguousModels(t *testing.T) {
	listing := "Available: Worker models zai/glm-5.4, ollama-cloud/mimo-v2.6-flash, or anthropic/claude-sonnet-5-5; Antigravity models gemini-4-hydrogen-low or gemini-4-carbon-medium."
	_, err := full.Resolve("zai/nope")
	if err == nil || !errors.Is(err, inventory.ErrNotListed) || err.Error() != `model "zai/nope" is not an available model. `+listing {
		t.Fatalf("Resolve(unlisted key) = %v", err)
	}
	if _, err = full.Resolve("GLM-5.4"); err == nil || !errors.Is(err, inventory.ErrNotListed) {
		t.Fatalf("a display name is not a model id: %v", err)
	}
	_, err = full.Resolve("   ")
	if err == nil || !errors.Is(err, inventory.ErrNotListed) || err.Error() != `model "" is not an available model. `+listing {
		t.Fatalf("Resolve(blank) = %v", err)
	}

	shared := inventory.NewSet(
		[]ports.Model{{Provider: "local-provider", ID: "shared"}, {Provider: "zai", ID: "glm"}},
		nil,
		[]ports.Model{{Provider: "antigravity", ID: "shared"}},
		nil,
	)
	_, err = shared.Resolve("shared")
	if err == nil || !errors.Is(err, inventory.ErrAmbiguous) || err.Error() != `model "shared" matches several available models; name it as provider/id: local-provider/shared or antigravity/shared` {
		t.Fatalf("Resolve(ambiguous) = %v", err)
	}
	if model, err := shared.Resolve("antigravity/shared"); err != nil || model.Key() != "antigravity/shared" {
		t.Fatalf("the key form must disambiguate: (%+v, %v)", model, err)
	}
	if model, err := shared.Resolve("local-provider/shared"); err != nil || model.Key() != "local-provider/shared" {
		t.Fatalf("the worker key form must disambiguate: (%+v, %v)", model, err)
	}
}

func TestListingNamesUnreadableAndEmptyInventories(t *testing.T) {
	set := inventory.Set{WorkerErr: errors.New("registry offline"), AgyErr: errors.New("agy models: exited with code 1: not signed in")}
	want := "Available: Worker models: unavailable (registry offline); Antigravity models: unavailable (agy models: exited with code 1: not signed in)."
	if got := set.Listing(); got != want {
		t.Fatalf("Listing = %q\nwant %q", got, want)
	}
	empty := inventory.NewSet(nil, nil, nil, nil)
	want = "Available: Worker models: none (" + inventory.WorkerHint + "); Antigravity models: none (sign in to the agy CLI)."
	if got := empty.Listing(); got != want {
		t.Fatalf("Listing(empty) = %q\nwant %q", got, want)
	}
	if _, err := empty.Resolve("zai/glm"); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("an empty inventory must name both hints: %v", err)
	}

	many := make([]ports.Model, 0, 45)
	for i := range 45 {
		many = append(many, ports.Model{Provider: "p", ID: fmt.Sprintf("m%c%c", 'a'+i%26, 'a'+i/26)})
	}
	got := inventory.NewSet(many, nil, nil, nil).Listing()
	if !strings.HasPrefix(got, "Available: Worker models p/maa, p/mba, p/mca,") || !strings.HasSuffix(got, " or p/mnb and 5 more; Antigravity models: none (sign in to the agy CLI).") || strings.Contains(got, "p/mob") {
		t.Fatalf("a long inventory must be capped at 40 entries: %q", got)
	}
	two := inventory.NewSet(piListed[:1], nil, agyListed[:1], nil)
	if got := two.Listing(); got != "Available: Worker models zai/glm-5.4; Antigravity models gemini-4-hydrogen-low." {
		t.Fatalf("Listing(single entries) = %q", got)
	}
}

func TestWorkerCandidatesFollowPreferencesOrInventory(t *testing.T) {
	keys, missing := full.WorkerCandidates(role.Scout, nil)
	if missing != nil {
		t.Fatalf("without preferences the inventory is the chain: %v", missing)
	}
	wantStrings(t, keys, "zai/glm-5.4", "ollama-cloud/mimo-v2.6-flash", "anthropic/claude-sonnet-5-5")

	keys, missing = full.WorkerCandidates(role.Scout, []string{"anthropic/claude-sonnet-5-5", "zai/glm-5.4"})
	if missing != nil {
		t.Fatalf("listed preferences: %v", missing)
	}
	wantStrings(t, keys, "anthropic/claude-sonnet-5-5", "zai/glm-5.4")

	keys, missing = full.WorkerCandidates(role.Scout, []string{"zai/gone", "ollama-cloud/mimo-v2.6-flash", "zai/also-gone"})
	wantStrings(t, keys, "ollama-cloud/mimo-v2.6-flash")
	if missing != nil {
		t.Fatalf("one listed preference is enough; the stale ones are not substituted: %v", missing)
	}

	keys, missing = full.WorkerCandidates(role.Scout, []string{"zai/gone", "zai/also-gone"})
	if keys != nil {
		t.Fatalf("stale preferences must not be substituted: %q", keys)
	}
	wantMissing(t, missing, "The workflow worker lists none of the configured scout models (zai/gone or zai/also-gone); update workflow-models.json or make them available")

	keys, missing = inventory.NewSet(nil, nil, nil, nil).WorkerCandidates(role.Reviewer, nil)
	if keys != nil {
		t.Fatalf("an empty inventory has no candidates: %q", keys)
	}
	wantMissing(t, missing, "The workflow worker lists no reviewer models; "+inventory.WorkerHint)

	keys, missing = inventory.NewSet(piListed, errors.New("registry offline"), nil, nil).WorkerCandidates(role.Reviewer, []string{"zai/glm-5.4"})
	if keys != nil || missing == nil || missing.Error() != "The workflow worker could not list the reviewer models: registry offline" || missing.Err == nil || missing.Inventory != inventory.WorkerName {
		t.Fatalf("unreadable inventory = (%q, %+v)", keys, missing)
	}
}

func TestAgyCandidatesReturnKeys(t *testing.T) {
	keys, missing := full.AgyCandidates(role.Reviewer, []string{"gemini-4-carbon-medium", "gemini-4-hydrogen-low"})
	if missing != nil {
		t.Fatalf("listed preferences: %v", missing)
	}
	wantStrings(t, keys, "antigravity/gemini-4-carbon-medium", "antigravity/gemini-4-hydrogen-low")

	keys, _ = full.AgyCandidates(role.Reviewer, nil)
	wantStrings(t, keys, "antigravity/gemini-4-hydrogen-low", "antigravity/gemini-4-carbon-medium")

	_, missing = full.AgyCandidates(role.Reviewer, []string{"gemini-9-ogre-low"})
	wantMissing(t, missing, "The agy CLI lists none of the configured reviewer models (gemini-9-ogre-low); update workflow-models.json or make them available")
	_, missing = inventory.NewSet(nil, nil, agyListed, errors.New("agy: not found")).AgyCandidates(role.Reviewer, nil)
	wantMissing(t, missing, "The agy CLI could not list the reviewer models: agy: not found")
}

func TestReviewerChainFromConfig(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(modelconfig.Path(dir), []byte(`{"roles":{"reviewer":["antigravity/gemini-4-carbon-medium","zai/glm-5.4"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := modelconfig.Load(dir, nil)
	if err != nil {
		t.Fatalf("Load err = %v", err)
	}
	keys, missing := full.Candidates(role.Reviewer, cfg.Chain(role.Reviewer))
	if missing != nil {
		t.Fatalf("the configured reviewer chain must resolve: %v", missing)
	}
	wantStrings(t, keys, "antigravity/gemini-4-carbon-medium", "zai/glm-5.4")
}

func TestImplementerCandidatesChain(t *testing.T) {
	keys, missing := full.Candidates(role.Implementer, nil)
	if missing != nil {
		t.Fatalf("without preferences: %v", missing)
	}
	wantStrings(t, keys, "antigravity/gemini-4-hydrogen-low", "antigravity/gemini-4-carbon-medium", "zai/glm-5.4", "ollama-cloud/mimo-v2.6-flash", "anthropic/claude-sonnet-5-5")

	keys, missing = full.Candidates(role.Implementer, []string{"anthropic/claude-sonnet-5-5", "antigravity/gemini-4-carbon-medium", "ollama-cloud/mimo-v2.6-flash"})
	if missing != nil {
		t.Fatalf("with preferences: %v", missing)
	}
	wantStrings(t, keys, "anthropic/claude-sonnet-5-5", "antigravity/gemini-4-carbon-medium", "ollama-cloud/mimo-v2.6-flash")

	keys, missing = full.Candidates(role.Implementer, []string{"zai/gone", "antigravity/gemini-9-ogre-low"})
	if keys != nil {
		t.Fatalf("stale preferences must not be substituted: %q", keys)
	}
	wantMissing(t, missing, "Neither inventory lists none of the configured implementer models (zai/gone or antigravity/gemini-9-ogre-low); update workflow-models.json or make them available")

	unreadable := inventory.NewSet(piListed, nil, nil, errors.New("agy: not found"))
	keys, missing = unreadable.Candidates(role.Implementer, []string{"antigravity/gemini-4-carbon-medium", "zai/glm-5.4"})
	wantStrings(t, keys, "zai/glm-5.4")
	if missing != nil {
		t.Fatalf("a readable inventory with a listed preference is enough: %v", missing)
	}
	if notes := unreadable.Unavailable(); len(notes) != 1 || notes[0] != "The agy CLI could not list its models: agy: not found" {
		t.Fatalf("Unavailable = %q", notes)
	}
	_, missing = unreadable.Candidates(role.Implementer, []string{"antigravity/gemini-4-carbon-medium"})
	wantMissing(t, missing, "Neither inventory lists none of the configured implementer models (antigravity/gemini-4-carbon-medium); The agy CLI: agy: not found; update workflow-models.json or make them available")

	keys, missing = inventory.NewSet(piListed, nil, nil, errors.New("agy: not found")).Candidates(role.Implementer, nil)
	wantStrings(t, keys, "zai/glm-5.4", "ollama-cloud/mimo-v2.6-flash", "anthropic/claude-sonnet-5-5")
	if missing != nil {
		t.Fatalf("one readable inventory still gives a chain: %v", missing)
	}
	_, missing = inventory.NewSet(nil, nil, nil, errors.New("agy: not found")).Candidates(role.Implementer, nil)
	wantMissing(t, missing, "Neither inventory could not list the implementer models: The agy CLI: agy: not found; The workflow worker lists none")
	_, missing = inventory.NewSet(nil, errors.New("no worker here"), nil, errors.New("agy: not found")).Candidates(role.Implementer, nil)
	wantMissing(t, missing, "Neither inventory could not list the implementer models: The agy CLI: agy: not found; The workflow worker: no worker here")
	_, missing = inventory.NewSet(nil, nil, nil, nil).Candidates(role.Implementer, nil)
	wantMissing(t, missing, "Neither inventory lists no implementer models; "+inventory.NeitherHint)
	if notes := full.Unavailable(); notes != nil {
		t.Fatalf("readable inventories add no note: %q", notes)
	}
	if notes := inventory.NewSet(nil, errors.New("a"), nil, errors.New("b")).Unavailable(); len(notes) != 2 || notes[0] != "The workflow worker could not list its models: a" || notes[1] != "The agy CLI could not list its models: b" {
		t.Fatalf("Unavailable = %q", notes)
	}
}

func TestKeysForProviderAndAllKeysAreUniform(t *testing.T) {
	set := inventory.NewSet(
		[]ports.Model{
			{Provider: "zai", ID: "glm-5.4"},
			{Provider: "claude-agent", ID: "sonnet"},
			{Provider: "zai", ID: "glm-5.4"},
		},
		nil,
		[]ports.Model{{ID: "gemini-4-hydrogen-low"}, {ID: "gemini-4-carbon-medium"}},
		nil,
	)
	wantStrings(t, set.AllKeys(),
		"zai/glm-5.4", "claude-agent/sonnet", "antigravity/gemini-4-hydrogen-low", "antigravity/gemini-4-carbon-medium")
	wantStrings(t, set.KeysForProvider("zai"), "zai/glm-5.4")
	wantStrings(t, set.KeysForProvider("claude-agent"), "claude-agent/sonnet")
	wantStrings(t, set.KeysForProvider("antigravity"), "antigravity/gemini-4-hydrogen-low", "antigravity/gemini-4-carbon-medium")
	if got := set.KeysForProvider("missing"); got != nil {
		t.Fatalf("an unknown provider has no keys: %q", got)
	}
	if got := set.KeysForProvider("  "); got != nil {
		t.Fatalf("a blank provider has no keys: %q", got)
	}

	// Bare ids in either inventory are addressed as antigravity models.
	bare := inventory.NewSet([]ports.Model{{Provider: "", ID: "gemini-bare"}}, nil, []ports.Model{{ID: "gemini-listed"}}, nil)
	wantStrings(t, bare.KeysForProvider("antigravity"), "antigravity/gemini-listed")
	wantStrings(t, bare.AllKeys(), "antigravity/gemini-listed")

	// An unreadable inventory contributes nothing.
	unreadable := inventory.NewSet(piListed, errors.New("offline"), agyListed, nil)
	wantStrings(t, unreadable.AllKeys(), "antigravity/gemini-4-hydrogen-low", "antigravity/gemini-4-carbon-medium")
	if got := unreadable.KeysForProvider("zai"); got != nil {
		t.Fatalf("an unreadable inventory has no keys: %q", got)
	}
	if keys := full.KeysForProvider("ollama-cloud"); !slices.Equal(keys, []string{"ollama-cloud/mimo-v2.6-flash"}) {
		t.Fatalf("KeysForProvider(ollama-cloud) = %q", keys)
	}
}

func TestApplyNeverBringsBackUnlistedModels(t *testing.T) {
	keys, stale := modelconfig.Apply([]string{"zai/gone", "ollama-cloud/mimo-v2.6-flash"}, []string{"ollama-cloud/mimo-v2.6-flash", "anthropic/claude-sonnet-5-5"})
	wantStrings(t, keys, "ollama-cloud/mimo-v2.6-flash")
	wantStrings(t, stale, "zai/gone")
	if keys, stale = modelconfig.Apply(nil, []string{"a", "b"}); len(keys) != 2 || stale != nil {
		t.Fatalf("without preferences the inventory order is kept: %q %q", keys, stale)
	}
	keys[0] = "changed"
	if full.WorkerKeys()[0] != "zai/glm-5.4" {
		t.Fatal("Apply must copy the inventory")
	}
}
