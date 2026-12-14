package configops

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

// Slot is one scoped model pool the worker tools choose from.
type Slot struct {
	Name    string
	List    []string
	Default bool
}

// Chains reports every scoped model pool in canonical role order. A slot is
// marked Default when the config names no chain of its own, so the caller can
// show that it inherits another pool at run time.
func (s *Service) Chains() ([]Slot, error) {
	doc, err := s.Store.ModelConfigDoc()
	if err != nil {
		return nil, err
	}
	cfg, err := modelconfig.Parse(doc, nil)
	if err != nil {
		return nil, fmt.Errorf("configops: model config: %w", err)
	}
	out := make([]Slot, 0, len(role.All))
	for _, r := range role.All {
		_, ok := cfg.Roles[r]
		out = append(out, Slot{
			Name:    r.String(),
			List:    append([]string(nil), cfg.Chain(r)...),
			Default: !ok,
		})
	}
	return out, nil
}

// SetChain replaces the pool of one scoped role. The name must be one of the
// canonical role keys.
func (s *Service) SetChain(name string, list []string) error {
	if err := checkRole(name); err != nil {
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
	chains, err := decodeChains(top["roles"])
	if err != nil {
		return err
	}
	chains[name] = append([]string(nil), list...)
	if err := setValue(top, "roles", chains); err != nil {
		return err
	}
	return s.saveDoc(top)
}

// ResetChain drops one scoped role so it goes back to its inherited pool.
func (s *Service) ResetChain(name string) error {
	if err := checkRole(name); err != nil {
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
	chains, err := decodeChains(top["roles"])
	if err != nil {
		return err
	}
	delete(chains, name)
	if err := setValue(top, "roles", chains); err != nil {
		return err
	}
	return s.saveDoc(top)
}

// ResetAllChains drops every scoped pool, including the deprecated stage pool
// older releases wrote.
func (s *Service) ResetAllChains() error {
	doc, err := s.Store.ModelConfigDoc()
	if err != nil {
		return err
	}
	top, err := decodeDoc(doc)
	if err != nil {
		return err
	}
	delete(top, "stages")
	delete(top, "roles")
	return s.saveDoc(top)
}

// saveDoc writes the model config back after stripping the keys scoped pools
// replaced, so a save always leaves a config the current release understands.
func (s *Service) saveDoc(top map[string]json.RawMessage) error {
	delete(top, "stages")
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
	return s.Store.SetModelConfig(out)
}

func checkRole(name string) error {
	if _, ok := role.Parse(name); !ok {
		return fmt.Errorf("configops: unknown role %q", name)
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
