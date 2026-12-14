package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflowdb"
)

const (
	DBName       = "settings.db"
	SecretBrave  = "brave"
	secretPrefix = "provider/"
	filePerm     = 0o600

	nsMeta                 = "meta"
	nsValues               = "values"
	nsSecrets              = "secrets"
	nsDocs                 = "docs"
	modelDocKey            = "modelconfig"
	migratedMeta           = "migrated_v1"
	migratedBuiltinEnvMeta = "migrated_builtin_env_v2"
)

type Source int

const (
	SourceDefault Source = iota
	SourceDB
	SourceFlag
)

func (s Source) String() string {
	switch s {
	case SourceDefault:
		return "default"
	case SourceDB:
		return "db"
	case SourceFlag:
		return "flag"
	default:
		return "unknown"
	}
}

// Deprecated reports whether key is a setting that older releases stored and
// that backends now express through model config role chains. Rows carrying
// these keys may still live in existing stores; they never fail a read or a
// list, and writes drop them instead of storing them again.
func Deprecated(key string) bool {
	switch key {
	case "driver", "driver.command", "default.model", "models.cycle":
		return true
	default:
		return false
	}
}

// lookup resolves key against the live definitions, falling back to a stub
// definition for deprecated keys so that stale rows stay readable.
func lookup(key string) (Def, bool) {
	if def, ok := Lookup(key); ok {
		return def, true
	}
	if Deprecated(key) {
		return Def{
			Key:   key,
			Doc:   "Deprecated and ignored; configure providers in the model config.",
			Kind:  KindString,
			Apply: ApplyRestart,
		}, true
	}
	return Def{}, false
}

type Entry struct {
	Def
	Value  string
	Source Source
}

type Store struct {
	db       *workflowdb.DB
	agentDir string
	overlay  map[string]string
}

func Open(agentDir string) (*Store, error) {
	if strings.TrimSpace(agentDir) == "" {
		return nil, fmt.Errorf("settings: the agent directory is required")
	}
	path := filepath.Join(agentDir, DBName)
	db, err := workflowdb.Open(path)
	if err != nil {
		return nil, fmt.Errorf("settings: open %s: %w", path, err)
	}
	if err := restrictFilePerm(path, filePerm); err != nil {
		return nil, errors.Join(fmt.Errorf("settings: restrict %s: %w", path, err), closeStore(db))
	}
	return &Store{db: db, agentDir: agentDir}, nil
}

func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	return closeStore(s.db)
}

func closeStore(db *workflowdb.DB) error {
	if db == nil {
		return nil
	}
	if err := db.Close(); err != nil {
		return fmt.Errorf("settings: close: %w", err)
	}
	return nil
}

func (s *Store) WithOverlay(overlay map[string]string) (*Store, error) {
	normalized := make(map[string]string, len(overlay))
	for key, raw := range overlay {
		if Deprecated(key) {
			continue
		}
		def, ok := lookup(key)
		if !ok {
			return nil, fmt.Errorf("settings: unknown key %q", key)
		}
		value, err := parse(def, raw)
		if err != nil {
			return nil, fmt.Errorf("settings: %w", err)
		}
		normalized[key] = value
	}
	return &Store{db: s.db, agentDir: s.agentDir, overlay: normalized}, nil
}

func (s *Store) Get(key string) (Entry, error) {
	def, ok := lookup(key)
	if !ok {
		return Entry{}, fmt.Errorf("settings: unknown key %q", key)
	}
	if Deprecated(key) {
		return Entry{Def: def, Source: SourceDefault}, nil
	}
	if raw, ok := s.overlay[key]; ok {
		return Entry{Def: def, Value: raw, Source: SourceFlag}, nil
	}
	var stored string
	found := false
	err := s.db.View(func(tx *workflowdb.Tx) error {
		value, ok := tx.Get(nsValues, key)
		if ok {
			stored = string(value)
			found = true
		}
		return nil
	})
	if err != nil {
		return Entry{}, fmt.Errorf("settings: read %s: %w", key, err)
	}
	if found {
		return Entry{Def: def, Value: stored, Source: SourceDB}, nil
	}
	fallback, err := normalizeDefault(def)
	if err != nil {
		return Entry{}, fmt.Errorf("settings: default for %s: %w", key, err)
	}
	return Entry{Def: def, Value: fallback, Source: SourceDefault}, nil
}

func (s *Store) String(key string) (string, error) {
	entry, err := s.Get(key)
	if err != nil {
		return "", err
	}
	return entry.Value, nil
}

func (s *Store) Bool(key string) (bool, error) {
	entry, err := s.Get(key)
	if err != nil {
		return false, err
	}
	value, err := strconv.ParseBool(entry.Value)
	if err != nil {
		return false, fmt.Errorf("settings: %s: %w", key, err)
	}
	return value, nil
}

func (s *Store) Int(key string) (int, error) {
	entry, err := s.Get(key)
	if err != nil {
		return 0, err
	}
	value, err := strconv.Atoi(entry.Value)
	if err != nil {
		return 0, fmt.Errorf("settings: %s: %w", key, err)
	}
	return value, nil
}

func (s *Store) Duration(key string) (time.Duration, error) {
	entry, err := s.Get(key)
	if err != nil {
		return 0, err
	}
	value, err := time.ParseDuration(entry.Value)
	if err != nil {
		return 0, fmt.Errorf("settings: %s: %w", key, err)
	}
	return value, nil
}

func (s *Store) List(key string) ([]string, error) {
	entry, err := s.Get(key)
	if err != nil {
		return nil, err
	}
	var items []string
	if err := json.Unmarshal([]byte(entry.Value), &items); err != nil {
		return nil, fmt.Errorf("settings: %s: %w", key, err)
	}
	return items, nil
}

func (s *Store) Set(key, raw string) error {
	if Deprecated(key) {
		return nil
	}
	def, ok := lookup(key)
	if !ok {
		return fmt.Errorf("settings: unknown key %q", key)
	}
	value, err := parse(def, raw)
	if err != nil {
		return fmt.Errorf("settings: %w", err)
	}
	if err := s.db.Update(func(tx *workflowdb.Tx) error {
		return tx.Put(nsValues, key, []byte(value))
	}); err != nil {
		return fmt.Errorf("settings: write %s: %w", key, err)
	}
	return nil
}

func (s *Store) Unset(key string) error {
	if Deprecated(key) {
		return s.db.Update(func(tx *workflowdb.Tx) error {
			return tx.Delete(nsValues, key)
		})
	}
	if _, ok := lookup(key); !ok {
		return fmt.Errorf("settings: unknown key %q", key)
	}
	if err := s.db.Update(func(tx *workflowdb.Tx) error {
		return tx.Delete(nsValues, key)
	}); err != nil {
		return fmt.Errorf("settings: delete %s: %w", key, err)
	}
	return nil
}

func (s *Store) Entries() ([]Entry, error) {
	list := Defs()
	out := make([]Entry, 0, len(list))
	for _, def := range list {
		entry, err := s.Get(def.Key)
		if err != nil {
			return nil, err
		}
		out = append(out, entry)
	}
	return out, nil
}

func ProviderSecretName(provider string) string {
	return secretPrefix + provider
}

func (s *Store) Secret(name string) (string, bool, error) {
	if err := checkSecretName(name); err != nil {
		return "", false, err
	}
	var value string
	found := false
	err := s.db.View(func(tx *workflowdb.Tx) error {
		raw, ok := tx.Get(nsSecrets, name)
		if ok {
			value = string(raw)
			found = true
		}
		return nil
	})
	if err != nil {
		return "", false, fmt.Errorf("settings: read secret %s: %w", name, err)
	}
	return value, found, nil
}

func (s *Store) SetSecret(name, value string) error {
	if err := checkSecretName(name); err != nil {
		return err
	}
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("settings: secret %s must not be empty", name)
	}
	if err := s.db.Update(func(tx *workflowdb.Tx) error {
		return tx.Put(nsSecrets, name, []byte(value))
	}); err != nil {
		return fmt.Errorf("settings: write secret %s: %w", name, err)
	}
	return nil
}

func (s *Store) DeleteSecret(name string) error {
	if err := checkSecretName(name); err != nil {
		return err
	}
	if err := s.db.Update(func(tx *workflowdb.Tx) error {
		return tx.Delete(nsSecrets, name)
	}); err != nil {
		return fmt.Errorf("settings: delete secret %s: %w", name, err)
	}
	return nil
}

func (s *Store) SecretStatus(name string) (bool, string) {
	value, ok, err := s.Secret(name)
	if err != nil || !ok {
		return false, ""
	}
	if len(value) < 8 {
		return true, "set"
	}
	return true, "…" + value[len(value)-4:]
}

func (s *Store) SecretNames() ([]string, error) {
	names := []string{}
	err := s.db.View(func(tx *workflowdb.Tx) error {
		return tx.Scan(nsSecrets, "", func(key string, _ []byte) error {
			names = append(names, key)
			return nil
		})
	})
	if err != nil {
		return nil, fmt.Errorf("settings: list secrets: %w", err)
	}
	return names, nil
}

func (s *Store) SecretStatuses() (map[string]string, error) {
	names, err := s.SecretNames()
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(names))
	for _, name := range names {
		ok, hint := s.SecretStatus(name)
		if ok {
			out[name] = hint
		}
	}
	return out, nil
}

func (s *Store) ModelConfigDoc() ([]byte, error) {
	var doc []byte
	err := s.db.View(func(tx *workflowdb.Tx) error {
		raw, ok := tx.Get(nsDocs, modelDocKey)
		if ok {
			doc = append([]byte(nil), raw...)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("settings: read the model config: %w", err)
	}
	return doc, nil
}

func (s *Store) ModelConfig() (modelconfig.Config, error) {
	doc, err := s.ModelConfigDoc()
	if err != nil {
		return modelconfig.Config{}, err
	}
	cfg, err := modelconfig.Parse(doc, nil)
	if err != nil {
		return modelconfig.Config{}, fmt.Errorf("settings: model config: %w", err)
	}
	return cfg, nil
}

func (s *Store) SetModelConfig(raw []byte) error {
	if _, err := modelconfig.Parse(raw, nil); err != nil {
		return fmt.Errorf("settings: model config: %w", err)
	}
	if err := s.db.Update(func(tx *workflowdb.Tx) error {
		if blankDoc(raw) {
			return tx.Delete(nsDocs, modelDocKey)
		}
		return tx.Put(nsDocs, modelDocKey, append([]byte(nil), raw...))
	}); err != nil {
		return fmt.Errorf("settings: write the model config: %w", err)
	}
	return nil
}

func blankDoc(raw []byte) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed == "" || trimmed == "null" || trimmed == "{}"
}

func checkSecretName(name string) error {
	if name == SecretBrave {
		return nil
	}
	rest, ok := strings.CutPrefix(name, secretPrefix)
	if !ok {
		return fmt.Errorf("settings: unknown secret %q", name)
	}
	if rest == "" {
		return fmt.Errorf("settings: secret %q names no provider", name)
	}
	for _, r := range rest {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
		case r == '_' || r == '-':
		default:
			return fmt.Errorf("settings: secret %q must use lowercase letters, digits, _ or -", name)
		}
	}
	return nil
}
