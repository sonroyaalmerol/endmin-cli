package settings

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// Keys older releases stored that no release reads any more. The store drops
// them when it opens, so the rest of the code never has to know them: a
// setting read or written by one of these names is an unknown key, and the
// strict model config parser rejects these top-level keys.
var (
	// retiredValueKeys picked the backend before every model named its own
	// provider, listed the models to cycle through before role chains, and
	// limited the runs of the first web UI.
	retiredValueKeys = []string{"driver", "driver.command", "models.cycle", "web.max_runs"}
	// retiredModelKeys are the model config's transport switch, the
	// per-stage model pools that scoped role pools replaced, and the skill
	// selection that the models' own choice from the skills list replaced.
	retiredModelKeys = []string{"driver", "stages", "skills"}
)

// dropRetiredModelKeys removes the retired top-level keys from a model config
// document and reports whether any was there. A document that is not a JSON
// object is returned as it is, for the parser to report.
func dropRetiredModelKeys(doc []byte) ([]byte, bool, error) {
	top := map[string]json.RawMessage{}
	if blankDoc(doc) || json.Unmarshal(doc, &top) != nil {
		return doc, false, nil
	}
	changed := false
	for _, key := range retiredModelKeys {
		if _, ok := top[key]; ok {
			delete(top, key)
			changed = true
		}
	}
	if !changed {
		return doc, false, nil
	}
	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return doc, false, fmt.Errorf("settings: model config: %w", err)
	}
	return out, true, nil
}

// retire drops the retired setting rows and model config keys. It writes only
// when one is present: the store is an append-only log, so an empty write on
// every open would grow it for nothing.
func (s *Store) retire() error {
	var rows []string
	var doc []byte
	err := s.db.View(func(tx *base.Tx) error {
		for _, key := range retiredValueKeys {
			if _, ok := tx.Get(nsValues, key); ok {
				rows = append(rows, key)
			}
		}
		if raw, ok := tx.Get(nsDocs, modelDocKey); ok {
			doc = slices.Clone(raw)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("settings: read retired keys: %w", err)
	}
	upgraded, changed, err := dropRetiredModelKeys(doc)
	if err != nil {
		return err
	}
	if len(rows) == 0 && !changed {
		return nil
	}
	if err := s.db.Update(func(tx *base.Tx) error {
		for _, key := range rows {
			if err := tx.Delete(nsValues, key); err != nil {
				return err
			}
		}
		if changed {
			return tx.Put(nsDocs, modelDocKey, upgraded)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("settings: drop retired keys: %w", err)
	}
	return nil
}

// deleteValue removes a stored setting row by name, known or not. Migrations
// use it to clear a legacy row once its value has moved elsewhere.
func (s *Store) deleteValue(key string) error {
	if err := s.db.Update(func(tx *base.Tx) error {
		return tx.Delete(nsValues, key)
	}); err != nil {
		return fmt.Errorf("settings: delete %s: %w", key, err)
	}
	return nil
}
