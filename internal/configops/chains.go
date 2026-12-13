package configops

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

const (
	SlotStage = "stage"
	SlotRole  = "role"
)

type Slot struct {
	Kind    string
	Name    string
	List    []string
	Default bool
}

var stages = []string{
	modelconfig.StageResearch,
	modelconfig.StageDesign,
	modelconfig.StagePlan,
	modelconfig.StageExecute,
}

func (s *Service) Chains() ([]Slot, error) {
	doc, err := s.Store.ModelConfigDoc()
	if err != nil {
		return nil, err
	}
	cfg, err := modelconfig.Parse(doc, nil)
	if err != nil {
		return nil, fmt.Errorf("configops: model config: %w", err)
	}
	out := make([]Slot, 0, len(stages)+len(role.All))
	for _, stage := range stages {
		_, ok := cfg.Stages[stage]
		out = append(out, Slot{
			Kind:    SlotStage,
			Name:    stage,
			List:    append([]string(nil), cfg.StageList(stage)...),
			Default: !ok,
		})
	}
	for _, r := range role.All {
		_, ok := cfg.Roles[r]
		out = append(out, Slot{
			Kind:    SlotRole,
			Name:    r.String(),
			List:    append([]string(nil), cfg.Chain(r)...),
			Default: !ok,
		})
	}
	return out, nil
}

func (s *Service) SetChain(kind, name string, list []string) error {
	if err := checkSlot(kind, name); err != nil {
		return err
	}
	for _, key := range list {
		if !validAssignmentKey(key) {
			return fmt.Errorf("configops: %q must be provider/id", key)
		}
	}
	doc, err := s.Store.ModelConfigDoc()
	if err != nil {
		return err
	}
	top, err := decodeDoc(doc)
	if err != nil {
		return err
	}
	key := topKey(kind)
	chains, err := decodeChains(top[key])
	if err != nil {
		return err
	}
	chains[name] = append([]string(nil), list...)
	if err := setValue(top, key, chains); err != nil {
		return err
	}
	delete(top, "preferences")
	delete(top, "router")
	delete(top, "decider")
	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return fmt.Errorf("configops: encode the model config: %w", err)
	}
	if _, err := modelconfig.Parse(out, nil); err != nil {
		return fmt.Errorf("configops: model config: %w", err)
	}
	if err := s.Store.SetModelConfig(out); err != nil {
		return err
	}
	if kind == SlotRole && name == role.Primary.String() {
		if err := s.Store.Unset("default.model"); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) ResetChain(kind, name string) error {
	if err := checkSlot(kind, name); err != nil {
		return err
	}
	doc, err := s.Store.ModelConfigDoc()
	if err != nil {
		return err
	}
	top, err := decodeDoc(doc)
	if err != nil {
		return err
	}
	key := topKey(kind)
	chains, err := decodeChains(top[key])
	if err != nil {
		return err
	}
	delete(chains, name)
	if err := setValue(top, key, chains); err != nil {
		return err
	}
	return s.saveDoc(top)
}

func (s *Service) ResetAllChains() error {
	doc, err := s.Store.ModelConfigDoc()
	if err != nil {
		return err
	}
	top, err := decodeDoc(doc)
	if err != nil {
		return err
	}
	delete(top, topKey(SlotStage))
	delete(top, topKey(SlotRole))
	return s.saveDoc(top)
}

func (s *Service) saveDoc(top map[string]json.RawMessage) error {
	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return fmt.Errorf("configops: encode the model config: %w", err)
	}
	if _, err := modelconfig.Parse(out, nil); err != nil {
		return fmt.Errorf("configops: model config: %w", err)
	}
	return s.Store.SetModelConfig(out)
}

func topKey(kind string) string {
	if kind == SlotStage {
		return "stages"
	}
	return "roles"
}

func checkSlot(kind, name string) error {
	switch kind {
	case SlotStage:
		if !modelconfig.ValidStage(name) {
			return fmt.Errorf("configops: unknown stage %q", name)
		}
	case SlotRole:
		if _, ok := role.Parse(name); !ok {
			return fmt.Errorf("configops: unknown role %q", name)
		}
	default:
		return fmt.Errorf("configops: unknown model slot kind %q", kind)
	}
	return nil
}

func decodeDoc(doc []byte) (map[string]json.RawMessage, error) {
	top := map[string]json.RawMessage{}
	trimmed := strings.TrimSpace(string(doc))
	if trimmed == "" || trimmed == "null" {
		return top, nil
	}
	if err := json.Unmarshal(doc, &top); err != nil {
		return nil, fmt.Errorf("configops: the stored model config is not a JSON object")
	}
	if top == nil {
		top = map[string]json.RawMessage{}
	}
	return top, nil
}

func decodeChains(raw json.RawMessage) (map[string][]string, error) {
	chains := map[string][]string{}
	if len(raw) == 0 {
		return chains, nil
	}
	if err := json.Unmarshal(raw, &chains); err != nil {
		return nil, fmt.Errorf("configops: the stored model config has invalid chains: %w", err)
	}
	if chains == nil {
		chains = map[string][]string{}
	}
	return chains, nil
}

func setValue[T any](top map[string]json.RawMessage, key string, value T) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("configops: encode %s: %w", key, err)
	}
	if string(raw) == "{}" || string(raw) == "null" {
		delete(top, key)
		return nil
	}
	top[key] = raw
	return nil
}

func validAssignmentKey(key string) bool {
	provider, id, ok := strings.Cut(key, "/")
	return ok && provider != "" && id != "" && !strings.ContainsAny(key, " \t\r\n")
}
