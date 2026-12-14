package configops_test

import (
	"encoding/json"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/configops"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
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
	if err := s.SetChain(configops.SlotRole, "primary", []string{"zai/a", "zai/b"}); err != nil {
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
	if got := cfg.Chain("primary"); len(got) != 2 || got[0] != "zai/a" || got[1] != "zai/b" {
		t.Fatalf("primary chain = %v", got)
	}
	if got := cfg.Chain("reviewer"); len(got) != 1 || got[0] != "zai/r" {
		t.Fatalf("reviewer chain = %v", got)
	}
}

func TestSetChainPrimaryUnsetsDefaultModel(t *testing.T) {
	s := newService(t)
	if err := s.Store.Set("default.model", "zai/legacy"); err != nil {
		t.Fatalf("set default.model: %v", err)
	}
	if err := s.SetChain(configops.SlotRole, "primary", []string{"zai/a"}); err != nil {
		t.Fatalf("SetChain: %v", err)
	}
	entry, err := s.Store.Get("default.model")
	if err != nil {
		t.Fatalf("get default.model: %v", err)
	}
	if entry.Source != settings.SourceDefault || entry.Value != "" {
		t.Fatalf("default.model = %+v, want the default", entry)
	}
}

func TestResetChainFallsBackToPrimary(t *testing.T) {
	s := newService(t)
	if err := s.SetChain(configops.SlotRole, "primary", []string{"zai/a"}); err != nil {
		t.Fatalf("SetChain primary: %v", err)
	}
	if err := s.SetChain(configops.SlotStage, "design", []string{"zai/b"}); err != nil {
		t.Fatalf("SetChain design: %v", err)
	}
	if err := s.ResetChain(configops.SlotStage, "design"); err != nil {
		t.Fatalf("ResetChain: %v", err)
	}
	slots, err := s.Chains()
	if err != nil {
		t.Fatalf("Chains: %v", err)
	}
	for _, slot := range slots {
		if slot.Kind != configops.SlotStage || slot.Name != "design" {
			continue
		}
		if !slot.Default {
			t.Fatal("design is not marked as the default")
		}
		if len(slot.List) != 1 || slot.List[0] != "zai/a" {
			t.Fatalf("design list = %v, want the primary chain", slot.List)
		}
	}
}

func TestSetChainRejectsInvalidAssignments(t *testing.T) {
	s := newService(t)
	cases := []struct {
		name string
		kind string
		slot string
		list []string
	}{
		{"unknown stage", configops.SlotStage, "discover", []string{"zai/a"}},
		{"unknown role", configops.SlotRole, "boss", []string{"zai/a"}},
		{"unknown kind", "slot", "primary", []string{"zai/a"}},
		{"missing id", configops.SlotRole, "primary", []string{"zai/"}},
		{"missing provider", configops.SlotRole, "primary", []string{"/a"}},
		{"whitespace", configops.SlotRole, "primary", []string{"zai/a b"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := s.SetChain(tc.kind, tc.slot, tc.list); err == nil {
				t.Fatalf("SetChain accepted %+v", tc)
			}
		})
	}
}

func TestChainsOrderAndDefaults(t *testing.T) {
	s := newService(t)
	slots, err := s.Chains()
	if err != nil {
		t.Fatalf("Chains: %v", err)
	}
	if len(slots) != 10 {
		t.Fatalf("slots = %d, want 10", len(slots))
	}
	for i, want := range []string{"research", "design", "plan", "execute"} {
		if slots[i].Kind != configops.SlotStage || slots[i].Name != want {
			t.Fatalf("slot %d = %+v, want stage %s", i, slots[i], want)
		}
		if !slots[i].Default {
			t.Fatalf("%s is not marked as the default", want)
		}
	}
	if slots[4].Kind != configops.SlotRole || slots[4].Name != "primary" {
		t.Fatalf("slot 4 = %+v, want role primary", slots[4])
	}
}

func TestResetAllChains(t *testing.T) {
	s := newService(t)
	if err := s.SetChain(configops.SlotRole, "primary", []string{"zai/a"}); err != nil {
		t.Fatalf("SetChain: %v", err)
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
	restart, err = s.Set("default.model", "zai/a")
	if err != nil {
		t.Fatalf("Set default.model: %v", err)
	}
	if restart {
		t.Fatal("default.model reports a restart")
	}
	entry, err := s.Store.Get("default.model")
	if err != nil {
		t.Fatalf("get default.model: %v", err)
	}
	if entry.Value != "zai/a" || entry.Source != settings.SourceDB {
		t.Fatalf("default.model = %+v", entry)
	}
	restart, err = s.Unset("default.model")
	if err != nil {
		t.Fatalf("Unset default.model: %v", err)
	}
	if restart {
		t.Fatal("unset default.model reports a restart")
	}
	entry, err = s.Store.Get("default.model")
	if err != nil {
		t.Fatalf("get default.model: %v", err)
	}
	if entry.Source != settings.SourceDefault {
		t.Fatalf("default.model = %+v after unset", entry)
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
