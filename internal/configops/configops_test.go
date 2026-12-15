package configops_test

import (
	"encoding/json"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/configops"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func newService(t *testing.T) *configops.Service {
	t.Helper()
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open settings: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close settings: %v", err)
		}
	})
	return configops.New(store, t.TempDir(), t.TempDir(), nil)
}

func topOf(t *testing.T, s *configops.Service) map[string]json.RawMessage {
	t.Helper()
	doc, err := s.Store.ModelConfigDoc()
	if err != nil {
		t.Fatalf("model config doc: %v", err)
	}
	top := map[string]json.RawMessage{}
	if len(doc) == 0 {
		return top
	}
	if err := json.Unmarshal(doc, &top); err != nil {
		t.Fatalf("decode model config: %v", err)
	}
	return top
}

func TestSetChainPreservesOtherKeys(t *testing.T) {
	s := newService(t)
	base := `{"maxTokens":{"zai/a":1000},"preferences":["old/x"],"router":{"mode":"x"},"decider":{"mode":"x"},"roles":{"reviewer":["zai/r"]}}`
	if err := s.Store.SetModelConfig([]byte(base)); err != nil {
		t.Fatalf("seed model config: %v", err)
	}
	if err := s.SetChain("primary", []string{"zai/a", "zai/b"}); err != nil {
		t.Fatalf("SetChain: %v", err)
	}
	top := topOf(t, s)
	if _, ok := top["maxTokens"]; !ok {
		t.Fatal("SetChain dropped maxTokens")
	}
	for _, key := range []string{"preferences", "router", "decider"} {
		if _, ok := top[key]; ok {
			t.Fatalf("SetChain kept %s", key)
		}
	}
	cfg, err := s.Store.ModelConfig()
	if err != nil {
		t.Fatalf("model config: %v", err)
	}
	if got := cfg.Chain(spec.Primary); len(got) != 2 || got[0] != "zai/a" || got[1] != "zai/b" {
		t.Fatalf("primary chain = %v", got)
	}
	if got := cfg.Chain(spec.Reviewer); len(got) != 1 || got[0] != "zai/r" {
		t.Fatalf("reviewer chain = %v", got)
	}
}

func TestSetChainStripsLegacyStagePool(t *testing.T) {
	s := newService(t)
	base := `{"stages":{"research":["zai/old"]},"roles":{"primary":["zai/a"]}}`
	if err := s.Store.SetModelConfig([]byte(base)); err != nil {
		t.Fatalf("seed model config: %v", err)
	}
	slots, err := s.Chains()
	if err != nil {
		t.Fatalf("Chains: %v", err)
	}
	if len(slots) != len(spec.AllRoles) {
		t.Fatalf("slots = %d, want %d", len(slots), len(spec.AllRoles))
	}
	if err := s.SetChain("reviewer", []string{"zai/r"}); err != nil {
		t.Fatalf("SetChain: %v", err)
	}
	if top := topOf(t, s); top["stages"] != nil {
		t.Fatalf("SetChain kept stages: %s", top["stages"])
	}
}

func TestResetChainRestoresInheritance(t *testing.T) {
	s := newService(t)
	if err := s.SetChain("primary", []string{"zai/a"}); err != nil {
		t.Fatalf("SetChain primary: %v", err)
	}
	if err := s.SetChain("reviewer", []string{"zai/b"}); err != nil {
		t.Fatalf("SetChain reviewer: %v", err)
	}
	if err := s.ResetChain("reviewer"); err != nil {
		t.Fatalf("ResetChain: %v", err)
	}
	slots, err := s.Chains()
	if err != nil {
		t.Fatalf("Chains: %v", err)
	}
	for _, slot := range slots {
		if slot.Name != "reviewer" {
			continue
		}
		if !slot.Default || len(slot.List) != 0 {
			t.Fatalf("reviewer slot = %+v, want an empty inherited default", slot)
		}
		return
	}
	t.Fatal("Chains did not report the reviewer slot")
}

func TestSetChainRejectsInvalidAssignments(t *testing.T) {
	s := newService(t)
	cases := []struct {
		name string
		slot string
		list []string
	}{
		{"unknown role", "boss", []string{"zai/a"}},
		{"legacy stage name", "research", []string{"zai/a"}},
		{"missing id", "primary", []string{"zai/"}},
		{"missing provider", "primary", []string{"/a"}},
		{"whitespace", "primary", []string{"zai/a b"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := s.SetChain(tc.slot, tc.list); err == nil {
				t.Fatalf("SetChain accepted %q %v", tc.slot, tc.list)
			}
		})
	}
	for _, name := range []string{"boss", "research"} {
		if err := s.ResetChain(name); err == nil {
			t.Fatalf("ResetChain accepted %q", name)
		}
	}
}

func TestChainsOrderAndDefaults(t *testing.T) {
	s := newService(t)
	slots, err := s.Chains()
	if err != nil {
		t.Fatalf("Chains: %v", err)
	}
	if len(slots) != len(spec.AllRoles) {
		t.Fatalf("slots = %d, want %d", len(slots), len(spec.AllRoles))
	}
	for i, want := range spec.AllRoles {
		if slots[i].Name != want.String() {
			t.Fatalf("slot %d = %+v, want role %s", i, slots[i], want)
		}
		if !slots[i].Default {
			t.Fatalf("%s is not marked as the default", want)
		}
		if len(slots[i].List) != 0 {
			t.Fatalf("%s list = %v, want empty", want, slots[i].List)
		}
	}
}

func TestResetAllChains(t *testing.T) {
	s := newService(t)
	if err := s.Store.SetModelConfig([]byte(`{"stages":{"plan":["zai/old"]},"roles":{"primary":["zai/a"]}}`)); err != nil {
		t.Fatalf("seed model config: %v", err)
	}
	if err := s.ResetAllChains(); err != nil {
		t.Fatalf("ResetAllChains: %v", err)
	}
	top := topOf(t, s)
	if _, ok := top["stages"]; ok {
		t.Fatal("ResetAllChains kept stages")
	}
	if _, ok := top["roles"]; ok {
		t.Fatal("ResetAllChains kept roles")
	}
}

func TestSetAndUnsetReportRestart(t *testing.T) {
	s := newService(t)
	restart, err := s.Set("log.level", "warn")
	if err != nil {
		t.Fatalf("Set log.level: %v", err)
	}
	if !restart {
		t.Fatal("log.level does not report a restart")
	}
	restart, err = s.Unset("log.level")
	if err != nil {
		t.Fatalf("Unset log.level: %v", err)
	}
	if !restart {
		t.Fatal("unset log.level does not report a restart")
	}
	if _, err := s.Set("bogus", "x"); err == nil {
		t.Fatal("Set accepted an unknown key")
	}
	if _, err := s.Unset("bogus"); err == nil {
		t.Fatal("Unset accepted an unknown key")
	}
}

func TestDeprecatedKeysAreNoOps(t *testing.T) {
	s := newService(t)
	for _, key := range []string{"default.model", "models.cycle"} {
		if !settings.Deprecated(key) {
			t.Fatalf("%q must be reported as deprecated", key)
		}
		if _, err := s.Set(key, "zai/a"); err != nil {
			t.Fatalf("Set(%q): %v", key, err)
		}
		entry, err := s.Store.Get(key)
		if err != nil {
			t.Fatalf("Get(%q): %v", key, err)
		}
		if entry.Source != settings.SourceDefault || entry.Value != "" {
			t.Fatalf("%q = %+v, want the empty default", key, entry)
		}
	}
	entries, err := s.Store.Entries()
	if err != nil {
		t.Fatalf("Entries: %v", err)
	}
	for _, entry := range entries {
		if settings.Deprecated(entry.Key) {
			t.Fatalf("Entries listed the deprecated key %q", entry.Key)
		}
	}
}
