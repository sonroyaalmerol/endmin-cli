// Package settings is what the user configured, in one database under the agent
// directory: settings, provider keys, accounts, models and saved sessions.
package settings

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/cold"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/migrate"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
)

const (
	DBName      = "settings.db"
	SecretBrave = "brave"
	// SecretTailscale joins the daemon to a tailnet.
	SecretTailscale = "tailscale.authkey"
	// SecretGitHub signs in to GitHub, where its own program gh does not.
	SecretGitHub      = "github.token"
	SecretMemoryEmbed = "memory.embed"
	gitPrefix         = "git/"
	secretPrefix      = "provider/"
	filePerm          = 0o600

	embedBaseURLSetting = "memory.embed.base_url"
	embedModelSetting   = "memory.embed.model"
	embedTimeoutSetting = "memory.embed.timeout"

	nsMeta                 = "meta"
	nsValues               = "values"
	nsSecrets              = "secrets"
	nsDocs                 = "docs"
	modelDocKey            = "modelconfig"
	migratedMeta           = "migrated_v1"
	migratedBuiltinEnvMeta = "migrated_builtin_env_v2"
	migratedAccountsMeta   = "migrated_accounts_v3"
)

type rootContext struct{}

func (rootContext) Deadline() (time.Time, bool) { return time.Time{}, false }
func (rootContext) Done() <-chan struct{}       { return nil }
func (rootContext) Err() error                  { return nil }
func (rootContext) Value(any) any               { return nil }

func (s *Store) view(fn func(tx *tier1.Tx) error) error {
	return s.db.ViewTx(rootContext{}, fn)
}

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

type Entry struct {
	Def
	Value  string
	Source Source
}

type Store struct {
	db       *tier1.DB
	agentDir string
	overlay  map[string]string
	models   *modelCache
	changes  *notifier
}

// modelCache keeps the model config parsed from the document it came from, so
// runs can ask for it on every turn and see a change at once without parsing
// an unchanged document again. The config it hands out is shared: read only.
type modelCache struct {
	mu  sync.Mutex
	at  int64
	doc []byte
	cfg spec.ModelConfig
	ok  bool
}

func Open(agentDir string) (*Store, error) {
	if strings.TrimSpace(agentDir) == "" {
		return nil, fmt.Errorf("settings: the agent directory is required")
	}
	path := filepath.Join(agentDir, DBName)
	if _, err := migrate.SettingsDB(rootContext{}, path); err != nil {
		return nil, fmt.Errorf("settings: migrate %s: %w", path, err)
	}
	db, err := tier1.OpenSettingsSQLite(rootContext{}, path, filePerm)
	if err != nil {
		return nil, fmt.Errorf("settings: open %s: %w", path, err)
	}
	store := &Store{db: db, agentDir: agentDir, models: &modelCache{}, changes: &notifier{}}
	if err := store.retire(); err != nil {
		return nil, errors.Join(err, closeStore(db))
	}
	return store, nil
}

func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	return closeStore(s.db)
}

func closeStore(db *tier1.DB) error {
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
		def, ok := Lookup(key)
		if !ok {
			return nil, fmt.Errorf("settings: unknown key %q", key)
		}
		value, err := parse(def, raw)
		if err != nil {
			return nil, fmt.Errorf("settings: %w", err)
		}
		normalized[key] = value
	}
	return &Store{db: s.db, agentDir: s.agentDir, overlay: normalized, models: s.models, changes: s.changes}, nil
}

func (s *Store) Get(key string) (Entry, error) {
	def, ok := Lookup(key)
	if !ok {
		return Entry{}, fmt.Errorf("settings: unknown key %q", key)
	}
	if raw, ok := s.overlay[key]; ok {
		return Entry{Def: def, Value: raw, Source: SourceFlag}, nil
	}
	var stored string
	found := false
	err := s.view(func(tx *tier1.Tx) error {
		value, ok, err := tx.Get(nsValues, key)
		if ok {
			stored = string(value)
			found = true
		}
		return err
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
	def, ok := Lookup(key)
	if !ok {
		return fmt.Errorf("settings: unknown key %q", key)
	}
	value, err := parse(def, raw)
	if err != nil {
		return fmt.Errorf("settings: %w", err)
	}
	if err := s.write(func(tx *tier1.Tx) error {
		return tx.Put(nsValues, key, []byte(value))
	}); err != nil {
		return fmt.Errorf("settings: write %s: %w", key, err)
	}
	return nil
}

func (s *Store) Unset(key string) error {
	if _, ok := Lookup(key); !ok {
		return fmt.Errorf("settings: unknown key %q", key)
	}
	if err := s.write(func(tx *tier1.Tx) error {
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

func AccountSecretName(provider, slug string) string {
	return secretPrefix + provider + "/" + slug
}

func canonicalSecretName(name string) string {
	provider, slug, ok := splitAccountSecret(name)
	if !ok {
		return name
	}
	return AccountSecretName(provider, slug)
}

func splitAccountSecret(name string) (provider, slug string, ok bool) {
	rest, found := strings.CutPrefix(name, secretPrefix)
	if !found {
		return "", "", false
	}
	if head, tail, has := strings.Cut(rest, "/"); has {
		if strings.Contains(tail, "/") {
			return "", "", false
		}
		return head, tail, true
	}
	return rest, DefaultAccount, true
}

func (s *Store) Secret(name string) (string, bool, error) {
	if err := checkSecretName(name); err != nil {
		return "", false, err
	}
	canonical := canonicalSecretName(name)
	var value string
	found := false
	err := s.view(func(tx *tier1.Tx) error {
		raw, ok, err := tx.Get(nsSecrets, canonical)
		if ok {
			value = string(raw)
			found = true
		}
		return err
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
	canonical := canonicalSecretName(name)
	provider, slug, isAccount := splitAccountSecret(canonical)
	if err := s.write(func(tx *tier1.Tx) error {
		if err := tx.Delete(nsSecrets, grantName(canonical)); err != nil {
			return err
		}
		if err := tx.Put(nsSecrets, canonical, []byte(value)); err != nil {
			return err
		}
		if !isAccount {
			return nil
		}
		return upsertAccount(tx, provider, slug, "", AccountKindKey)
	}); err != nil {
		return fmt.Errorf("settings: write secret %s: %w", name, err)
	}
	return nil
}

func (s *Store) DeleteSecret(name string) error {
	if err := checkSecretName(name); err != nil {
		return err
	}
	canonical := canonicalSecretName(name)
	provider, slug, isAccount := splitAccountSecret(canonical)
	if err := s.write(func(tx *tier1.Tx) error {
		if err := tx.Delete(nsSecrets, grantName(canonical)); err != nil {
			return err
		}
		if err := tx.Delete(nsSecrets, canonical); err != nil {
			return err
		}
		if !isAccount {
			return nil
		}
		rec, ok, err := readAccountRecord(tx, provider)
		if err != nil || !ok || findAccount(rec, slug) < 0 {
			return err
		}
		removeAccountEntry(&rec, slug)
		return writeAccountRecord(tx, provider, rec)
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
	err := s.view(func(tx *tier1.Tx) error {
		return tx.Scan(nsSecrets, "", func(key string, _ []byte) error {
			if strings.HasPrefix(key, accountsPrefix) {
				return nil
			}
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
	err := s.view(func(tx *tier1.Tx) (err error) {
		doc, _, err = tx.Get(nsDocs, modelDocKey)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("settings: read the model config: %w", err)
	}
	return doc, nil
}

// ModelConfig is the model config as it is stored now. The config is shared
// between callers and must not be changed.
func (s *Store) ModelConfig() (spec.ModelConfig, error) {
	cache := s.models
	if cache == nil {
		cache = &modelCache{}
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	read, err := s.db.Version(rootContext{})
	if err != nil {
		return spec.ModelConfig{}, fmt.Errorf("settings: read the model config version: %w", err)
	}
	if cache.ok && read == cache.at {
		return cache.cfg, nil
	}
	doc, err := s.ModelConfigDoc()
	if err != nil {
		return spec.ModelConfig{}, err
	}
	if cache.ok && bytes.Equal(doc, cache.doc) {
		cache.at = read
		return cache.cfg, nil
	}
	cfg, err := spec.ParseModelConfig(doc, nil)
	if err != nil {
		return spec.ModelConfig{}, fmt.Errorf("settings: model config: %w", err)
	}
	cache.at, cache.doc, cache.cfg, cache.ok = read, doc, cfg, true
	return cfg, nil
}

func (s *Store) SetModelConfig(raw []byte) error {
	// A document an older release exported may name roles that are now
	// others.
	raw, _, err := renameRetiredRoles(raw)
	if err != nil {
		return err
	}
	if _, err := spec.ParseModelConfig(raw, nil); err != nil {
		return fmt.Errorf("settings: model config: %w", err)
	}
	if err := s.write(func(tx *tier1.Tx) error {
		if blankDoc(raw) {
			return tx.Delete(nsDocs, modelDocKey)
		}
		return tx.Put(nsDocs, modelDocKey, raw)
	}); err != nil {
		return fmt.Errorf("settings: write the model config: %w", err)
	}
	return nil
}

func blankDoc(raw []byte) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed == "" || trimmed == "null" || trimmed == "{}"
}

// GitSecretName is the secret that signs git in to host.
func GitSecretName(host string) string { return gitPrefix + host }

// CheckGitHost says what is wrong with the name of a git host, which may have
// a port.
func CheckGitHost(host string) error {
	if host == "" || len(host) > 255 || strings.Trim(host, "abcdefghijklmnopqrstuvwxyz0123456789.-:[]") != "" {
		return fmt.Errorf("settings: %q is no git host", host)
	}
	return nil
}

func checkSecretName(name string) error {
	if name == SecretBrave || name == SecretTailscale || name == SecretGitHub || name == SecretMemoryEmbed {
		return nil
	}
	if host, ok := strings.CutPrefix(name, gitPrefix); ok {
		return CheckGitHost(host)
	}
	rest, ok := strings.CutPrefix(name, secretPrefix)
	if !ok {
		return fmt.Errorf("settings: unknown secret %q", name)
	}
	if rest == "" {
		return fmt.Errorf("settings: secret %q names no provider", name)
	}
	parts := strings.Split(rest, "/")
	if len(parts) > 2 {
		return fmt.Errorf("settings: secret %q names more than one account", name)
	}
	if parts[0] == "" {
		return fmt.Errorf("settings: secret %q names no provider", name)
	}
	if !validSecretSegment(parts[0]) {
		return fmt.Errorf("settings: secret %q must use lowercase letters, digits, _ or -", name)
	}
	if len(parts) == 2 {
		if err := CheckAccountSlug(parts[1]); err != nil {
			return fmt.Errorf("settings: secret %q: %w", name, err)
		}
	}
	return nil
}

func EnvFunc(store *Store, base func(string) string) func(string) string {
	if base == nil {
		base = os.Getenv
	}
	return func(key string) string {
		if store == nil || key != toolloop.WebBraveKeyEnv {
			return base(key)
		}
		value, ok, err := store.Secret(SecretBrave)
		if err != nil || !ok {
			return base(key)
		}
		return strings.TrimSpace(value)
	}
}

func StartupMapping() map[string]string {
	return map[string]string{
		"addr":               "web.addr",
		"add-dir":            "add_dirs",
		"agy":                "agy.path",
		"cancel-grace":       "cancel.grace",
		"effort":             "default.effort",
		"fs":                 "fs.advertise",
		"log-level":          "log.level",
		"permission-timeout": "permission.timeout",
	}
}

func Overlay(fs *flag.FlagSet, mapping map[string]string) map[string]string {
	out := make(map[string]string, len(mapping))
	if fs == nil {
		return out
	}
	fs.Visit(func(f *flag.Flag) {
		key, ok := mapping[f.Name]
		if !ok {
			return
		}
		out[key] = f.Value.String()
	})
	return out
}

// SkillRoots are the folders the user set for skills; none means the
// default ones.
func (s *Store) SkillRoots() []string {
	if s == nil {
		return nil
	}
	roots, err := s.List("skills.roots")
	if err != nil || len(roots) == 0 {
		return nil
	}
	return roots
}

// SkillSources are the GitHub URLs skills are installed from.
func (s *Store) SkillSources() []string {
	if s == nil {
		return nil
	}
	items, err := s.List("skills.sources")
	if err != nil || len(items) == 0 {
		return nil
	}
	return items
}

func (s *Store) SkillAllowlist() []string {
	if s == nil {
		return nil
	}
	items, err := s.List("skills.enabled")
	if err != nil || len(items) == 0 {
		return nil
	}
	return items
}

type MissingSettingError struct {
	Given   string
	Missing string
}

func (e *MissingSettingError) Error() string {
	return fmt.Sprintf("settings: %s is set, so %s must be set too", e.Given, e.Missing)
}

func (s *Store) Embedder(doer spec.Doer) (cold.Embedder, error) {
	if s == nil {
		return nil, nil
	}
	baseURL, err := s.String(embedBaseURLSetting)
	if err != nil {
		return nil, err
	}
	model, err := s.String(embedModelSetting)
	if err != nil {
		return nil, err
	}
	baseURL, model = strings.TrimSpace(baseURL), strings.TrimSpace(model)
	if baseURL == "" && model == "" {
		return nil, nil
	}
	if baseURL == "" {
		return nil, &MissingSettingError{Given: embedModelSetting, Missing: embedBaseURLSetting}
	}
	if model == "" {
		return nil, &MissingSettingError{Given: embedBaseURLSetting, Missing: embedModelSetting}
	}
	timeout, err := s.Duration(embedTimeoutSetting)
	if err != nil {
		return nil, err
	}
	apiKey, _, err := s.Secret(SecretMemoryEmbed)
	if err != nil {
		return nil, err
	}
	embedder, err := cold.NewOpenAIEmbedder(cold.OpenAIConfig{
		BaseURL: baseURL,
		Model:   model,
		APIKey:  strings.TrimSpace(apiKey),
		Timeout: timeout,
		Doer:    doer,
	})
	if err != nil {
		return nil, fmt.Errorf("settings: %w", err)
	}
	return embedder, nil
}

// Normalize is the value Set stores for raw, or why it would refuse it.
func Normalize(key, raw string) (string, error) {
	def, ok := Lookup(key)
	if !ok {
		return "", fmt.Errorf("settings: unknown key %q", key)
	}
	value, err := parse(def, raw)
	if err != nil {
		return "", fmt.Errorf("settings: %w", err)
	}
	return value, nil
}

// DefaultValue is the value key has when nothing sets it.
func DefaultValue(key string) (string, error) {
	def, ok := Lookup(key)
	if !ok {
		return "", fmt.Errorf("settings: unknown key %q", key)
	}
	return normalizeDefault(def)
}
