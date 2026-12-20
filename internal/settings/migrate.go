package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/kv"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings/agy"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const (
	modelDocLabel         = "docs/" + modelDocKey
	legacyDefaultModelKey = "default.model"
	legacyKeysDir         = "keys"
	emptyItemNote         = ": empty"
	notRegularFileNote    = ": not a regular file"
)

type Legacy struct {
	AgentDir string
	Home     string
	Env      func(string) string
	Logger   *slog.Logger
}

type Report struct {
	Imported []string
	Skipped  []string
}

func (s *Store) MigrateLegacy(ctx context.Context, legacy Legacy, force bool) (Report, error) {
	var report Report
	if err := ctx.Err(); err != nil {
		return report, fmt.Errorf("settings: migrate: %w", err)
	}
	done, err := s.migrationDone(migratedMeta)
	if err != nil {
		return report, err
	}
	builtinDone, err := s.migrationDone(migratedBuiltinEnvMeta)
	if err != nil {
		return report, err
	}
	accountsDone, err := s.migrationDone(migratedAccountsMeta)
	if err != nil {
		return report, err
	}
	env := legacy.Env
	if env == nil {
		env = os.Getenv
	}
	run := &legacyImport{store: s, legacy: legacy, env: env, force: force, report: &report}
	if !done || force {
		if err := run.importModelConfig(); err != nil {
			return report, err
		}
		if err := run.importKeyFiles(); err != nil {
			return report, err
		}
		if err := run.importEnv(); err != nil {
			return report, err
		}
		if err := s.markMigrated(migratedMeta); err != nil {
			return report, err
		}
		if err := s.markMigrated(migratedBuiltinEnvMeta); err != nil {
			return report, err
		}
	} else if !builtinDone || force {
		if err := run.importBuiltinEnv(); err != nil {
			return report, err
		}
		if err := s.markMigrated(migratedBuiltinEnvMeta); err != nil {
			return report, err
		}
	}
	if !accountsDone || force {
		run.importAccounts()
		if err := s.markMigrated(migratedAccountsMeta); err != nil {
			return report, err
		}
	}
	return report, nil
}

type legacyImport struct {
	store  *Store
	legacy Legacy
	env    func(string) string
	force  bool
	report *Report
}

func (m *legacyImport) importModelConfig() error {
	if strings.TrimSpace(m.legacy.AgentDir) == "" {
		return nil
	}
	path := spec.ModelConfigPath(m.legacy.AgentDir)
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		m.skip(fmt.Sprintf("%s: %v", spec.ModelConfigFileName, err))
		return nil
	}
	// A file an older release wrote may still carry retired keys.
	data, _, err = dropRetiredModelKeys(data)
	if err != nil {
		m.skip(fmt.Sprintf("%s: %v", spec.ModelConfigFileName, err))
		return nil
	}
	if _, err := spec.ParseModelConfig(data, nil); err != nil {
		m.skip(fmt.Sprintf("%s: %v", spec.ModelConfigFileName, err))
		return nil
	}
	existing, err := m.store.ModelConfigDoc()
	if err != nil {
		return err
	}
	if !m.force && len(existing) > 0 {
		return nil
	}
	if err := m.store.SetModelConfig(data); err != nil {
		m.skip(fmt.Sprintf("%s: %v", spec.ModelConfigFileName, err))
		return nil
	}
	m.report.Imported = append(m.report.Imported, modelDocLabel)
	return nil
}

func (m *legacyImport) importKeyFiles() error {
	dir := filepath.Join(m.legacy.AgentDir, legacyKeysDir)
	entries, err := os.ReadDir(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		m.skip(fmt.Sprintf("keys: %v", err))
		return nil
	}
	for _, entry := range entries {
		name := entry.Name()
		label := legacyKeysDir + "/" + name
		if entry.IsDir() {
			m.skip(label + notRegularFileNote)
			continue
		}
		info, err := entry.Info()
		if err != nil {
			m.skip(fmt.Sprintf("%s: %v", label, err))
			continue
		}
		if !info.Mode().IsRegular() {
			m.skip(label + notRegularFileNote)
			continue
		}
		if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm&0o077 != 0 {
			m.skip(fmt.Sprintf("%s: %04o is accessible by group or others", label, perm))
			continue
		}
		if err := spec.CheckProviderName(name); err != nil {
			m.skip(fmt.Sprintf("%s: %v", label, err))
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			m.skip(fmt.Sprintf("%s: %v", label, err))
			continue
		}
		value := strings.TrimSpace(string(data))
		if value == "" {
			m.skip(label + emptyItemNote)
			continue
		}
		if err := m.setSecret(secretPrefix+name, value); err != nil {
			m.skip(fmt.Sprintf("%s: %v", label, err))
		}
	}
	return nil
}

func (m *legacyImport) importEnv() error {
	if raw := m.envVar("ENDMIN_SKILL_ROOTS"); raw != "" {
		m.setValue("skills.roots", strings.Join(filepath.SplitList(raw), ","))
	}
	m.setValue("skills.enabled", m.envVar("ENDMIN_SKILLS"))
	if err := m.setSecret(SecretBrave, m.envVar("BRAVE_API_KEY")); err != nil {
		m.skip(fmt.Sprintf("BRAVE_API_KEY: %v", err))
	}
	cfg, err := m.store.ModelConfig()
	if err != nil {
		return nil
	}
	return m.importProviderEnv(cfg.Providers)
}

func (m *legacyImport) importBuiltinEnv() error {
	return m.importProviderEnv(nil)
}

func (m *legacyImport) importProviderEnv(configured map[string]spec.Provider) error {
	builtin := spec.BuiltinProviders()
	names := make([]string, 0, len(builtin)+len(configured))
	for name := range builtin {
		names = append(names, name)
	}
	for name := range configured {
		if _, ok := builtin[name]; !ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		provider, ok := spec.LookupProvider(configured, name)
		if !ok {
			continue
		}
		if provider.APIKeyEnv != "" {
			if raw := strings.TrimSpace(m.env(provider.APIKeyEnv)); raw != "" {
				if err := m.setSecret(secretPrefix+name, raw); err != nil {
					m.skip(fmt.Sprintf("%s/%s: %v", secretPrefix, name, err))
				}
				continue
			}
		}
		if raw := m.envVar(spec.APIKeyEnvName(name)); raw != "" {
			if err := m.setSecret(secretPrefix+name, raw); err != nil {
				m.skip(fmt.Sprintf("%s/%s: %v", secretPrefix, name, err))
			}
		}
	}
	return nil
}

func (m *legacyImport) envVar(name string) string {
	return strings.TrimSpace(m.env(name))
}

func (m *legacyImport) setValue(key, raw string) {
	if raw == "" {
		return
	}
	def, ok := Lookup(key)
	if !ok {
		return
	}
	value, err := parse(def, raw)
	if err != nil {
		m.skip(fmt.Sprintf("%s: %v", key, err))
		return
	}
	existing, err := m.store.Get(key)
	if err != nil {
		m.skip(fmt.Sprintf("%s: %v", key, err))
		return
	}
	if !m.force && existing.Source == SourceDB {
		return
	}
	if err := m.store.Set(key, value); err != nil {
		m.skip(fmt.Sprintf("%s: %v", key, err))
		return
	}
	m.report.Imported = append(m.report.Imported, key)
}

func (m *legacyImport) setSecret(name, value string) error {
	if value == "" {
		return nil
	}
	if _, exists, err := m.store.Secret(name); err != nil {
		return err
	} else if exists && !m.force {
		return nil
	}
	if err := m.store.SetSecret(name, value); err != nil {
		return err
	}
	m.report.Imported = append(m.report.Imported, nsSecrets+"/"+name)
	return nil
}

type legacyAccountItem struct {
	name     string
	provider string
	value    []byte
}

func (m *legacyImport) importAccounts() {
	m.migrateAccounts(secretPrefix, AccountKindKey)
	m.migrateAccounts(grantPrefix, AccountKindGrant)
	m.adoptAgyToken()
}

func (m *legacyImport) migrateAccounts(prefix, kind string) {
	var items []legacyAccountItem
	err := m.store.db.View(func(tx *kv.Tx) error {
		return tx.Scan(nsSecrets, prefix, func(key string, value []byte) error {
			rest := strings.TrimPrefix(key, prefix)
			if rest == "" || strings.Contains(rest, "/") {
				return nil
			}
			items = append(items, legacyAccountItem{name: key, provider: rest, value: bytes.Clone(value)})
			return nil
		})
	})
	if err != nil {
		m.skip(fmt.Sprintf("account migration: %v", err))
		return
	}
	for _, item := range items {
		label := nsSecrets + "/" + item.name
		if err := checkSecretName(secretPrefix + item.provider); err != nil {
			m.skip(fmt.Sprintf("%s: %v", label, err))
			continue
		}
		if len(bytes.TrimSpace(item.value)) == 0 {
			m.skip(label + emptyItemNote)
			continue
		}
		imported, err := m.migrateAccount(prefix, item, kind)
		if err != nil {
			m.skip(fmt.Sprintf("%s: %v", label, err))
			continue
		}
		if imported {
			m.report.Imported = append(m.report.Imported, label)
		}
	}
}

func (m *legacyImport) migrateAccount(prefix string, item legacyAccountItem, kind string) (bool, error) {
	newName := prefix + item.provider + "/" + DefaultAccount
	imported := false
	err := m.store.db.Update(func(tx *kv.Tx) error {
		if _, exists := tx.Get(nsSecrets, newName); exists {
			return nil
		}
		if err := tx.Put(nsSecrets, newName, item.value); err != nil {
			return err
		}
		back, ok := tx.Get(nsSecrets, newName)
		if !ok || !bytes.Equal(back, item.value) {
			return fmt.Errorf("settings: read back %s after writing it", newName)
		}
		if err := tx.Delete(nsSecrets, item.name); err != nil {
			return err
		}
		if err := upsertAccount(tx, item.provider, DefaultAccount, "", kind); err != nil {
			return err
		}
		imported = true
		return nil
	})
	return imported, err
}

func (m *legacyImport) adoptAgyToken() {
	if strings.TrimSpace(m.legacy.Home) == "" || strings.TrimSpace(m.legacy.AgentDir) == "" {
		return
	}
	label := filepath.ToSlash(filepath.Join("agy", "accounts", DefaultAccount, agyTokenFileName))
	source := agy.TokenPath(m.legacy.Home)
	info, err := os.Stat(source)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		m.skip(fmt.Sprintf("%s: %v", label, err))
		return
	}
	if !info.Mode().IsRegular() {
		m.skip(label + notRegularFileNote)
		return
	}
	target := agent.AgyAccountTokenPath(m.legacy.AgentDir, DefaultAccount)
	if _, err := os.Stat(target); err == nil {
		return
	} else if !errors.Is(err, os.ErrNotExist) {
		m.skip(fmt.Sprintf("%s: %v", label, err))
		return
	}
	data, err := os.ReadFile(source)
	if err != nil {
		m.skip(fmt.Sprintf("%s: %v", label, err))
		return
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		m.skip(fmt.Sprintf("%s: %v", label, err))
		return
	}
	if err := fileio.WriteAtomic(target, data, 0o600); err != nil {
		m.skip(fmt.Sprintf("%s: %v", label, err))
		return
	}
	name := agy.TokenEmail(data)
	err = m.store.db.Update(func(tx *kv.Tx) error {
		return upsertAccount(tx, spec.ProviderAntigravity, DefaultAccount, name, AccountKindGrant)
	})
	if err != nil {
		m.skip(fmt.Sprintf("%s: %v", label, errors.Join(err, os.Remove(target))))
		return
	}
	m.report.Imported = append(m.report.Imported, label)
}

func (m *legacyImport) skip(reason string) {
	m.report.Skipped = append(m.report.Skipped, reason)
	if m.legacy.Logger != nil {
		m.legacy.Logger.Warn("settings: skipped a legacy item", "item", reason)
	}
}

func (s *Store) migrationDone(meta string) (bool, error) {
	done := false
	err := s.db.View(func(tx *kv.Tx) error {
		_, done = tx.Get(nsMeta, meta)
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("settings: read the migration marker: %w", err)
	}
	return done, nil
}

func (s *Store) markMigrated(key string) error {
	stamp := []byte(time.Now().UTC().Format(time.RFC3339))
	if err := s.write(func(tx *kv.Tx) error {
		return tx.Put(nsMeta, key, stamp)
	}); err != nil {
		return fmt.Errorf("settings: write the migration marker: %w", err)
	}
	return nil
}

func (s *Store) MigrateLegacyDefaultModel() (string, error) {
	model, err := s.storedValue(legacyDefaultModelKey)
	if err != nil {
		return "", err
	}
	model = strings.TrimSpace(model)
	if model == "" {
		return "", nil
	}
	doc, err := s.ModelConfigDoc()
	if err != nil {
		return "", err
	}
	top := map[string]json.RawMessage{}
	if trimmed := strings.TrimSpace(string(doc)); trimmed != "" && trimmed != "null" {
		if err := json.Unmarshal(doc, &top); err != nil {
			return "", fmt.Errorf("settings: model config: %w", err)
		}
	}
	if top == nil {
		top = map[string]json.RawMessage{}
	}
	roles := map[string][]string{}
	if raw, ok := top["roles"]; ok {
		if err := json.Unmarshal(raw, &roles); err != nil {
			return "", fmt.Errorf("settings: model config roles: %w", err)
		}
	}
	primary := make([]string, 0, len(roles[string(spec.Home)])+1)
	seen := make(map[string]bool, len(roles[string(spec.Home)])+1)
	for _, key := range append([]string{model}, roles[string(spec.Home)]...) {
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		primary = append(primary, key)
	}
	roles[string(spec.Home)] = primary
	rawRoles, err := json.Marshal(roles)
	if err != nil {
		return "", fmt.Errorf("settings: model config roles: %w", err)
	}
	top["roles"] = rawRoles
	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return "", fmt.Errorf("settings: model config: %w", err)
	}
	if err := s.SetModelConfig(out); err != nil {
		return "", err
	}
	if err := s.deleteValue(legacyDefaultModelKey); err != nil {
		return "", err
	}
	return model, nil
}

func (s *Store) storedValue(key string) (string, error) {
	var value string
	err := s.db.View(func(tx *kv.Tx) error {
		raw, ok := tx.Get(nsValues, key)
		if ok {
			value = string(raw)
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("settings: read %s: %w", key, err)
	}
	return value, nil
}

// Keys older releases stored that no release reads any more. The store drops
// them when it opens, so the rest of the code never has to know them: a
// setting read or written by one of these names is an unknown key, and the
// strict model config parser rejects these top-level keys.
var (
	// retiredValueKeys picked the backend before every model named its own
	// provider, listed the models to cycle through before role chains, and
	// limited the runs of the first web UI, and the workflow a run started
	// in before every run started in home.
	retiredValueKeys = []string{"driver", "driver.command", "models.cycle", "web.max_runs", "default.workflow"}
	// retiredModelKeys are the model config's transport switch, the
	// per-stage model pools that scoped role pools replaced, and the skill
	// selection that the models' own choice from the skills list replaced.
	retiredModelKeys = []string{"driver", "stages", "skills"}
)

// dropRetiredModelKeys removes the retired top-level keys from a model config
// document, renames its retired roles, and reports whether any was there. A document that is not a JSON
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
	if roles, renamed, err := renameRoles(top["roles"]); err != nil {
		return doc, false, err
	} else if renamed {
		top["roles"] = roles
		changed = true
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
	err := s.db.View(func(tx *kv.Tx) error {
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
	if err := s.write(func(tx *kv.Tx) error {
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
	if err := s.write(func(tx *kv.Tx) error {
		return tx.Delete(nsValues, key)
	}); err != nil {
		return fmt.Errorf("settings: delete %s: %w", key, err)
	}
	return nil
}

// renameRetiredRoles gives the roles of a model config document that older
// releases wrote the names they have now, and reports whether any was there.
func renameRetiredRoles(doc []byte) ([]byte, bool, error) {
	top := map[string]json.RawMessage{}
	if blankDoc(doc) || json.Unmarshal(doc, &top) != nil {
		return doc, false, nil
	}
	roles, renamed, err := renameRoles(top["roles"])
	if err != nil || !renamed {
		return doc, false, err
	}
	top["roles"] = roles
	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return doc, false, fmt.Errorf("settings: model config: %w", err)
	}
	return out, true, nil
}

// renameRoles is renameRetiredRoles for the roles object alone. A pool
// already set under the new name wins over the retired one. Technicians fell
// back to the implementers in a config that old, and to the ops orchestrator
// now, which has none: they keep the implementers' pool.
func renameRoles(raw json.RawMessage) (json.RawMessage, bool, error) {
	roles := map[string]json.RawMessage{}
	if len(raw) == 0 || json.Unmarshal(raw, &roles) != nil {
		return raw, false, nil
	}
	renamed := false
	for name, pool := range roles {
		now, retired := spec.RetiredRole(name)
		if !retired {
			continue
		}
		if _, set := roles[now.String()]; !set {
			roles[now.String()] = pool
		}
		delete(roles, name)
		renamed = true
	}
	if !renamed {
		return raw, false, nil
	}
	technician, implementer := spec.Technician.String(), spec.Implementer.String()
	if _, set := roles[technician]; !set {
		if pool, ok := roles[implementer]; ok {
			roles[technician] = pool
		}
	}
	out, err := json.Marshal(roles)
	if err != nil {
		return raw, false, fmt.Errorf("settings: model config roles: %w", err)
	}
	return out, true, nil
}
