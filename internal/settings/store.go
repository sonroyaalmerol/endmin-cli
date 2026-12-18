package settings

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
)

const (
	DBName      = "settings.db"
	SecretBrave = "brave"
	// SecretTailscale joins the daemon to a tailnet.
	SecretTailscale = "tailscale.authkey"
	// SecretGitHub signs in to GitHub, where its own program gh does not.
	SecretGitHub = "github.token"
	gitPrefix    = "git/"
	secretPrefix = "provider/"
	filePerm     = 0o600

	nsMeta                 = "meta"
	nsValues               = "values"
	nsSecrets              = "secrets"
	nsDocs                 = "docs"
	modelDocKey            = "modelconfig"
	migratedMeta           = "migrated_v1"
	migratedBuiltinEnvMeta = "migrated_builtin_env_v2"
	migratedAccountsMeta   = "migrated_accounts_v3"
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

type Entry struct {
	Def
	Value  string
	Source Source
}

type Store struct {
	db       *base.DB
	agentDir string
	overlay  map[string]string
	models   *modelCache
}

// modelCache keeps the model config parsed from the document it came from, so
// runs can ask for it on every turn and see a change at once without parsing
// an unchanged document again. The config it hands out is shared: read only.
type modelCache struct {
	mu  sync.Mutex
	doc []byte
	cfg spec.ModelConfig
	ok  bool
}

func Open(agentDir string) (*Store, error) {
	if strings.TrimSpace(agentDir) == "" {
		return nil, fmt.Errorf("settings: the agent directory is required")
	}
	path := filepath.Join(agentDir, DBName)
	db, err := base.OpenDB(path)
	if err != nil {
		return nil, fmt.Errorf("settings: open %s: %w", path, err)
	}
	if err := base.RestrictFilePerm(path, filePerm); err != nil {
		return nil, errors.Join(fmt.Errorf("settings: restrict %s: %w", path, err), closeStore(db))
	}
	store := &Store{db: db, agentDir: agentDir, models: &modelCache{}}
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

func closeStore(db *base.DB) error {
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
	return &Store{db: s.db, agentDir: s.agentDir, overlay: normalized, models: s.models}, nil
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
	err := s.db.View(func(tx *base.Tx) error {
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
	def, ok := Lookup(key)
	if !ok {
		return fmt.Errorf("settings: unknown key %q", key)
	}
	value, err := parse(def, raw)
	if err != nil {
		return fmt.Errorf("settings: %w", err)
	}
	if err := s.db.Update(func(tx *base.Tx) error {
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
	if err := s.db.Update(func(tx *base.Tx) error {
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
	err := s.db.View(func(tx *base.Tx) error {
		raw, ok := tx.Get(nsSecrets, canonical)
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
	canonical := canonicalSecretName(name)
	provider, slug, isAccount := splitAccountSecret(canonical)
	if err := s.db.Update(func(tx *base.Tx) error {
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
	if err := s.db.Update(func(tx *base.Tx) error {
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
	err := s.db.View(func(tx *base.Tx) error {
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
	err := s.db.View(func(tx *base.Tx) error {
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

// ModelConfig is the model config as it is stored now. The config is shared
// between callers and must not be changed.
func (s *Store) ModelConfig() (spec.ModelConfig, error) {
	cache := s.models
	if cache == nil {
		cache = &modelCache{}
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	var doc []byte
	same := false
	err := s.db.View(func(tx *base.Tx) error {
		raw, _ := tx.Get(nsDocs, modelDocKey)
		if cache.ok && bytes.Equal(raw, cache.doc) {
			same = true
			return nil
		}
		doc = append([]byte(nil), raw...)
		return nil
	})
	if err != nil {
		return spec.ModelConfig{}, fmt.Errorf("settings: read the model config: %w", err)
	}
	if same {
		return cache.cfg, nil
	}
	cfg, err := spec.ParseModelConfig(doc, nil)
	if err != nil {
		return spec.ModelConfig{}, fmt.Errorf("settings: model config: %w", err)
	}
	cache.doc, cache.cfg, cache.ok = doc, cfg, true
	return cfg, nil
}

func (s *Store) SetModelConfig(raw []byte) error {
	if _, err := spec.ParseModelConfig(raw, nil); err != nil {
		return fmt.Errorf("settings: model config: %w", err)
	}
	if err := s.db.Update(func(tx *base.Tx) error {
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
	if name == SecretBrave || name == SecretTailscale || name == SecretGitHub {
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

const (
	// StateFileName is where the manager remembers its last install and update
	// attempts inside the agent dir.
	AgyInstallStateFile = "agy-update-state.json"
	// LockFileName serializes installs and updates across processes.
	LockFileName = "agy-manage.lock"
)

// updateState is what survives a restart: when the manager last attempted an
// update and when that attempt last succeeded. A failed attempt still records
// LastAttemptAt, so an offline host does not pay a timeout on every start.
type updateState struct {
	LastAttemptAt time.Time `json:"last_attempt_at"`
	LastSuccessAt time.Time `json:"last_success_at"`
	// ConsecutiveFailures counts failed installs and updates since the last
	// success, so the next attempt can be delayed exponentially. It is omitted
	// from the JSON when zero, which keeps files written by older releases
	// byte-identical.
	ConsecutiveFailures int `json:"consecutive_failures,omitempty"`
	// NextRetryAt is the earliest time the backoff allows another attempt.
	NextRetryAt time.Time `json:"next_retry_at,omitempty"`
}

// loadState reads the persisted state. A missing file is not an error: it means
// the manager never ran here. A corrupt file is reported so the caller can log
// it, but it is treated as the zero state so a broken file never blocks a start.
func loadState(path string) (updateState, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return updateState{}, nil
		}
		return updateState{}, err
	}
	var state updateState
	if err := json.Unmarshal(data, &state); err != nil {
		return updateState{}, err
	}
	return state, nil
}

// saveState persists the state atomically, so an interrupted write leaves the
// previous timestamps intact instead of a truncated file.
func saveState(path string, state updateState) error {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return base.WriteFileAtomic(path, append(data, '\n'), 0o600)
}

const (
	recordHeader     = "header"
	recordBlock      = "block"
	recordCheckpoint = "checkpoint"
	recordTurn       = "turn"
	recordClose      = "close"
	recordName       = "name"

	turnStart = "start"
	turnEnd   = "end"

	headerVersion = 1
	titleLimit    = 120
	channelBuffer = 1024
	listLimit     = 500
	lockSuffix    = ".lock"
	journalSuffix = ".jsonl"
	dirPrefix     = "--"
	dirSeparator  = "-"
)

var (
	ErrSessionInUse = fmt.Errorf("session: journal is open in another process: %w", base.ErrLocked)
	ErrInvalid      = errors.New("session: invalid journal")
	ErrNoDir        = errors.New("session: store directory is required")
)

var dirNameReplacer = strings.NewReplacer("/", dirSeparator, `\`, dirSeparator, ":", "")

type SessionHeader struct {
	Version int       `json:"v"`
	ID      string    `json:"id"`
	Created time.Time `json:"created"`
	Cwd     string    `json:"cwd"`
	AddDirs []string  `json:"addDirs,omitempty"`
	Title   string    `json:"title,omitempty"`
}

type SessionLog struct {
	Header      SessionHeader
	Blocks      []json.RawMessage
	Checkpoint  json.RawMessage
	Interrupted bool
	Clean       bool
}

type SessionInfo struct {
	Path     string
	ID       string
	Cwd      string
	Title    string
	Created  time.Time
	Modified time.Time
	Size     int64
	InUse    bool
}

type SessionStore struct {
	Dir string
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

// hasScriptTools reports whether the host has everything the official installer
// script needs: a shell plus the download, checksum and archive helpers it calls
// internally. When one is missing the script would fail halfway through, so the
// caller installs from the release manifest instead.
func (m *AgyInstallManager) hasScriptTools() bool {
	switch m.GOOS {
	case goosLinux, goosDarwin:
		return m.hasTool("bash") &&
			(m.hasTool("curl") || m.hasTool("wget")) &&
			(m.hasTool("sha512sum") || m.hasTool("shasum")) &&
			m.hasTool("tar")
	case goosWindows:
		if m.powerShell() != "" {
			// The PowerShell installer downloads with curl and verifies the
			// checksum with certutil, so both are still required.
			return (m.hasTool("curl") || m.hasTool("curl.exe")) && m.hasTool("certutil")
		}
		return m.hasTool("cmd.exe") &&
			(m.hasTool("curl") || m.hasTool("curl.exe")) &&
			m.hasTool("findstr") &&
			m.hasTool("certutil")
	default:
		return false
	}
}

// hasTool reports whether name resolves on PATH.
func (m *AgyInstallManager) hasTool(name string) bool {
	path, err := m.LookPath(name)
	return err == nil && strings.TrimSpace(path) != ""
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

func (s *SessionStore) List(cwd string, all bool) ([]SessionInfo, error) {
	if strings.TrimSpace(s.Dir) == "" {
		return nil, ErrNoDir
	}
	groups, err := os.ReadDir(s.Dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	infos := make([]SessionInfo, 0, len(groups))
	for _, group := range groups {
		if !group.IsDir() {
			continue
		}
		dir := filepath.Join(s.Dir, group.Name())
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := entry.Name()
			if !isJournal(name) {
				continue
			}
			path := filepath.Join(dir, name)
			info, err := readInfo(path, entry)
			if err != nil {
				continue
			}
			if !all && info.Cwd != cwd {
				continue
			}
			info.Title = readTitle(path, info.Title)
			infos = append(infos, info)
		}
	}
	sort.Slice(infos, func(i, j int) bool {
		if !infos[i].Modified.Equal(infos[j].Modified) {
			return infos[i].Modified.After(infos[j].Modified)
		}
		return infos[i].Path < infos[j].Path
	})
	if len(infos) > listLimit {
		infos = infos[:listLimit]
	}
	return infos, nil
}

func (s *SessionStore) Latest(cwd string) (*SessionInfo, error) {
	infos, err := s.List(cwd, false)
	if err != nil {
		return nil, err
	}
	if len(infos) == 0 {
		return nil, nil
	}
	return &infos[0], nil
}

func readInfo(path string, entry fs.DirEntry) (SessionInfo, error) {
	header, err := readHeader(path)
	if err != nil {
		return SessionInfo{}, err
	}
	stat, err := entry.Info()
	if err != nil {
		return SessionInfo{}, err
	}
	return SessionInfo{
		Path:     path,
		ID:       header.ID,
		Cwd:      header.Cwd,
		Title:    header.Title,
		Created:  header.Created,
		Modified: stat.ModTime(),
		Size:     stat.Size(),
		InUse:    journalInUse(strings.TrimSuffix(path, storage.Suffix)),
	}, nil
}

var nameMarker = []byte(`"` + recordName + `"`)

func readTitle(path, fallback string) string {
	file, err := storage.Open(path)
	if err != nil {
		return fallback
	}
	if len(file.Note) > 0 {
		if err := file.Close(); err != nil {
			return fallback
		}
		return string(file.Note)
	}
	reader := bufio.NewReaderSize(file, 8192)
	title := fallback
	for {
		line, readErr := reader.ReadBytes('\n')
		if bytes.Contains(line, nameMarker) {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 && json.Valid(trimmed) {
				var kind struct {
					Type string `json:"type"`
				}
				if json.Unmarshal(trimmed, &kind) == nil && kind.Type == recordName {
					var record nameRecord
					if json.Unmarshal(trimmed, &record) == nil {
						title = record.Title
					}
				}
			}
		}
		if readErr != nil {
			break
		}
	}
	if err := file.Close(); err != nil {
		return fallback
	}
	return title
}

func readHeader(path string) (SessionHeader, error) {
	file, err := storage.Open(path)
	if err != nil {
		return SessionHeader{}, err
	}
	reader := bufio.NewReaderSize(file, 8192)
	line, readErr := reader.ReadBytes('\n')
	closeErr := file.Close()
	if readErr != nil && len(line) == 0 {
		return SessionHeader{}, errors.Join(readErr, closeErr)
	}
	var record headerRecord
	if err := json.Unmarshal(line, &record); err != nil {
		return SessionHeader{}, errors.Join(err, closeErr)
	}
	if record.Type != recordHeader || record.ID == "" {
		return SessionHeader{}, errors.Join(ErrInvalid, closeErr)
	}
	return SessionHeader{
		Version: record.Version,
		ID:      record.ID,
		Created: record.Created,
		Cwd:     record.Cwd,
		AddDirs: record.AddDirs,
		Title:   record.Title,
	}, closeErr
}

// journalInUse reports whether another handle holds the journal's lock. It
// asks filelock.IsLocked for a non-blocking shared probe, so concurrent listings
// do not contend with one another, the probe never creates the lock file (so
// listing a directory of journals leaves no .lock artifacts behind) and it never
// takes the exclusive lock it is asking about. This is only advisory: Store.Open
// takes filelock.TryLock itself and stays the authoritative exclusive check, so
// a concurrent open between this probe and a later Open is still caught there.
func journalInUse(path string) bool {
	locked, err := base.IsLocked(path + lockSuffix)
	if err != nil {
		return false
	}
	return locked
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
