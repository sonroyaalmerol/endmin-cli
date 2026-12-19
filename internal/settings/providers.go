package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/auth/anthropic"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings/agy"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// ProviderStatus is one row of the provider list: every provider is a model
// source, so the row carries the transport kind, the command a local transport
// runs and the models it advertises next to the API key status of HTTP
// providers.
type ProviderStatus struct {
	Name       string
	Label      string
	Kind       string
	EnvVar     string
	Command    string
	Args       []string
	Models     []string
	Configured bool
	Source     string
}

const (
	// sourceSecret, sourceEnv and sourceFile describe where an API key for an
	// api provider comes from.
	sourceSecret = "secret"
	sourceEnv    = "env"
	sourceFile   = "file"
	// sourceBinary and sourceCommand describe a local provider whose command
	// was found on PATH.
	sourceBinary  = "binary"
	sourceCommand = "command"
)

// defaultAntigravityCommand mirrors modelconfig's builtin antigravity command
// so a status row always names the binary a user has to install.
const defaultAntigravityCommand = "agy"

const errStoreRequired = "configops: the settings store is required"

func (s *ConfigService) Providers() ([]ProviderStatus, error) {
	if s.Store == nil {
		return nil, fmt.Errorf(errStoreRequired)
	}
	cfg, err := s.Store.ModelConfig()
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for name := range spec.BuiltinProviders() {
		names[name] = true
	}
	for name := range cfg.Providers {
		names[name] = true
	}
	ordered := make([]string, 0, len(names))
	for name := range names {
		ordered = append(ordered, name)
	}
	slices.Sort(ordered)
	out := make([]ProviderStatus, 0, len(ordered))
	for _, name := range ordered {
		provider, _ := spec.LookupProvider(cfg.Providers, name)
		status := ProviderStatus{
			Name:    name,
			Label:   failover.ProviderLabel(name),
			Kind:    provider.TransportKind(),
			Command: provider.Command,
			Args:    slices.Clone(provider.Args),
			Models:  slices.Clone(provider.Models),
		}
		if status.Label == "" {
			status.Label = name
		}
		if status.Kind == spec.ProviderKindAPI {
			status.EnvVar = provider.APIKeyEnv
			if status.EnvVar == "" {
				status.EnvVar = spec.APIKeyEnvName(name)
			}
			status.Source = s.providerSource(name, status.EnvVar)
		} else {
			status.Command, status.Source = s.providerRuntimeSource(provider)
		}
		status.Configured = status.Source != ""
		out = append(out, status)
	}
	return out, nil
}

func (s *ConfigService) providerSource(name, envVar string) string {
	if s.Store != nil {
		secretName := ProviderSecretName(name)
		if account, ok, err := s.Store.Account(name, ""); err == nil && ok {
			secretName = AccountSecretName(name, account.Slug)
		}
		if ok, _ := s.Store.SecretStatus(secretName); ok {
			return sourceSecret
		}
	}
	getenv := s.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	if strings.TrimSpace(getenv(envVar)) != "" {
		return sourceEnv
	}
	if strings.TrimSpace(s.AgentDir) != "" {
		if info, err := os.Stat(filepath.Join(s.AgentDir, llm.KeysDirName, name)); err == nil && info.Mode().IsRegular() {
			return sourceFile
		}
	}
	return ""
}

// providerRuntimeSource reports the status of a provider that runs as a local
// subprocess instead of over an HTTP API. It returns the command the provider
// would run and the source, which is empty when the binary or command is
// missing from PATH.
func (s *ConfigService) providerRuntimeSource(provider spec.Provider) (command, source string) {
	command = strings.TrimSpace(provider.Command)
	if command == "" && provider.TransportKind() == spec.ProviderKindAntigravity {
		command = defaultAntigravityCommand
	}
	if command == "" {
		return "", ""
	}
	if !s.commandAvailable(command) {
		return command, ""
	}
	if provider.TransportKind() == spec.ProviderKindAntigravity {
		return command, sourceBinary
	}
	return command, sourceCommand
}

func (s *ConfigService) commandAvailable(command string) bool {
	lookPath := s.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	path, err := lookPath(command)
	return err == nil && strings.TrimSpace(path) != ""
}

func (s *ConfigService) Login(provider, key string) error {
	return s.LoginAccount(provider, DefaultAccount, key)
}

func (s *ConfigService) LoginAccount(provider, slug, key string) error {
	value := strings.TrimSpace(key)
	if value == "" {
		return fmt.Errorf("configops: the %s key must not be empty", provider)
	}
	if !s.knownProvider(provider) {
		return fmt.Errorf("configops: unknown provider %q", provider)
	}
	if slug == "" {
		slug = DefaultAccount
	}
	return s.Store.SetSecret(AccountSecretName(provider, slug), value)
}

type AccountStatus struct {
	Slug      string
	Name      string
	Default   bool
	Connected bool
	Hint      string
	BaseURL   string
}

func (s *ConfigService) Accounts(provider string) ([]AccountStatus, error) {
	if s.Store == nil {
		return nil, fmt.Errorf(errStoreRequired)
	}
	list, err := s.Store.AccountList(provider)
	if err != nil {
		return nil, err
	}
	current, hasDefault, err := s.Store.Account(provider, "")
	if err != nil {
		return nil, err
	}
	out := make([]AccountStatus, 0, len(list))
	for _, account := range list {
		status := AccountStatus{
			Slug:    account.Slug,
			Name:    account.Name,
			Default: hasDefault && current.Slug == account.Slug,
			BaseURL: account.BaseURL,
		}
		if provider == spec.ProviderAntigravity {
			status.Connected = s.AgyConnected(account.Slug)
			if status.Name == "" {
				status.Name = s.AgyIdentity(account.Slug)
			}
		} else {
			status.Connected, status.Hint = s.Store.SecretStatus(AccountSecretName(provider, account.Slug))
		}
		out = append(out, status)
	}
	return out, nil
}

func (s *ConfigService) SetDefaultAccount(provider, slug string) error {
	if !s.knownProvider(provider) {
		return fmt.Errorf("configops: unknown provider %q", provider)
	}
	return s.Store.SetDefaultAccount(provider, slug)
}

func (s *ConfigService) RenameAccount(provider, oldSlug, newSlug string) error {
	if !s.knownProvider(provider) {
		return fmt.Errorf("configops: unknown provider %q", provider)
	}
	return s.Store.RenameAccount(provider, oldSlug, newSlug)
}

func (s *ConfigService) ForgetAccount(provider, slug string) error {
	if !s.knownProvider(provider) {
		return fmt.Errorf("configops: unknown provider %q", provider)
	}
	if provider == spec.ProviderAntigravity {
		if err := s.AgyLogout(slug); err != nil {
			return err
		}
	}
	return s.Store.ForgetAccount(provider, slug)
}

func (s *ConfigService) Logout(provider string) error {
	if !s.knownProvider(provider) {
		return fmt.Errorf("configops: unknown provider %q", provider)
	}
	accounts, err := s.Store.AccountList(provider)
	if err != nil {
		return err
	}
	if len(accounts) == 0 {
		return s.Store.DeleteSecret(ProviderSecretName(provider))
	}
	for _, account := range accounts {
		if err := s.Store.ForgetAccount(provider, account.Slug); err != nil {
			return err
		}
	}
	return nil
}

func (s *ConfigService) StoredProviders() ([]string, error) {
	statuses, err := s.Store.SecretStatuses()
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	out := []string{}
	for name := range statuses {
		provider, ok := strings.CutPrefix(name, secretPrefix)
		if !ok || provider == "" {
			continue
		}
		if head, _, cut := strings.Cut(provider, "/"); cut {
			provider = head
		}
		if provider == "" || seen[provider] {
			continue
		}
		seen[provider] = true
		out = append(out, provider)
	}
	slices.Sort(out)
	return out, nil
}

// SaveACPProvider stores an acp provider: a local agent subprocess that lists
// and runs models exactly like an api or antigravity provider. It is validated
// with the same modelconfig rules a workflow-models.json file goes through.
func (s *ConfigService) SaveACPProvider(name, command string, args, env, models []string) error {
	if err := s.requireStore(); err != nil {
		return err
	}
	if err := spec.CheckProviderName(name); err != nil {
		return fmt.Errorf("configops: provider %q: %w", name, err)
	}
	provider := spec.Provider{
		Kind:    spec.ProviderKindACP,
		Command: strings.TrimSpace(command),
		Args:    cleanList(args),
		Env:     cleanList(env),
		Models:  cleanList(models),
	}
	if provider.Command == "" {
		return fmt.Errorf("configops: provider %q: the acp command must not be empty", name)
	}
	return s.saveProvider(name, provider)
}

// DeleteProvider removes a configured provider from the model config. Builtin
// providers cannot be deleted, but deleting a configured provider that shadows
// a builtin restores the builtin definition.
func (s *ConfigService) DeleteProvider(name string) error {
	if err := s.requireStore(); err != nil {
		return err
	}
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("configops: the provider name must not be empty")
	}
	top, err := s.providerDoc()
	if err != nil {
		return err
	}
	providers, err := decodeProviders(top["providers"])
	if err != nil {
		return err
	}
	if _, ok := providers[name]; !ok {
		return fmt.Errorf("configops: unknown configured provider %q", name)
	}
	delete(providers, name)
	if err := setValue(top, "providers", providers); err != nil {
		return err
	}
	return s.saveDoc(top)
}

// providerDoc loads the stored model config as a mutable JSON object so a
// provider edit leaves every other key untouched.
func (s *ConfigService) providerDoc() (map[string]json.RawMessage, error) {
	doc, err := s.Store.ModelConfigDoc()
	if err != nil {
		return nil, err
	}
	return decodeDoc(doc)
}

func decodeProviders(raw json.RawMessage) (map[string]json.RawMessage, error) {
	providers := map[string]json.RawMessage{}
	if len(raw) == 0 {
		return providers, nil
	}
	if err := json.Unmarshal(raw, &providers); err != nil {
		return nil, fmt.Errorf("configops: the stored model config has invalid providers: %w", err)
	}
	if providers == nil {
		providers = map[string]json.RawMessage{}
	}
	return providers, nil
}

// saveProvider persists a single provider definition. untouched providers keep
// their stored JSON, and the whole document is re-validated before it is saved
// so a bad provider can never be written to disk.
func (s *ConfigService) saveProvider(name string, provider spec.Provider) error {
	top, err := s.providerDoc()
	if err != nil {
		return err
	}
	providers, err := decodeProviders(top["providers"])
	if err != nil {
		return err
	}
	raw, err := json.Marshal(provider)
	if err != nil {
		return fmt.Errorf("configops: encode provider %q: %w", name, err)
	}
	providers[name] = raw
	if err := setValue(top, "providers", providers); err != nil {
		return err
	}
	return s.saveDoc(top)
}

func (s *ConfigService) requireStore() error {
	if s.Store == nil {
		return fmt.Errorf(errStoreRequired)
	}
	return nil
}

func cleanList(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		out = append(out, value)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (s *ConfigService) knownProvider(name string) bool {
	cfg, err := s.Store.ModelConfig()
	if err != nil {
		return false
	}
	if _, ok := spec.LookupProvider(cfg.Providers, name); ok {
		return true
	}
	return false
}

type ConfigService struct {
	Store    *Store
	AgentDir string
	Home     string
	OAuth    *agy.Source
	Doer     spec.Doer
	Now      func() time.Time
	Getenv   func(string) string
	// LookPath resolves a provider command for providers that run as local
	// subprocesses. It defaults to exec.LookPath and is injectable in tests.
	LookPath func(string) (string, error)
	// Policy decides which backends and providers are visible here. It is the
	// same policy the run itself enforces, so a disabled backend cannot appear
	// in a catalog the rest of the system would refuse to use.
	Policy agent.BackendPolicy
	// AgyCatalog replaces Antigravity model discovery. It is an optional test
	// hook; when nil the agy catalog is used.
	AgyCatalog func(context.Context) ([]spec.Model, error)

	// AgySignedIn is told when a Google sign-in finished, so the daemon can
	// take up an agy the sign-in installed.
	AgySignedIn func()

	mu         sync.Mutex
	pending    *agy.Pending
	installAgy func(context.Context, agy.InstallConfig) agy.InstallResult
	exchange   func(ctx context.Context, doer spec.Doer, creds agy.Credentials, code, verifier string) (agy.TokenFile, error)
}

func NewConfigService(store *Store, agentDir, home string, oauth *agy.Source) *ConfigService {
	s := &ConfigService{Store: store, AgentDir: agentDir, Home: home, OAuth: oauth}
	s.defaults()
	return s
}

func (s *ConfigService) defaults() {
	if s.Now == nil {
		s.Now = time.Now
	}
	if s.Doer == nil {
		s.Doer = &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	if s.Getenv == nil {
		s.Getenv = os.Getenv
	}
	if s.LookPath == nil {
		s.LookPath = exec.LookPath
	}
	if s.exchange == nil {
		s.exchange = agy.Exchange
	}
}

func (s *ConfigService) Settings() ([]Entry, error) {
	if s.Store == nil {
		return nil, fmt.Errorf(errStoreRequired)
	}
	return s.Store.Entries()
}

// Set stores a setting. Every setting applies without a restart.
func (s *ConfigService) Set(key, value string) error {
	if _, ok := Lookup(key); !ok {
		return fmt.Errorf("configops: unknown setting %q", key)
	}
	if s.Store == nil {
		return fmt.Errorf(errStoreRequired)
	}
	return s.Store.Set(key, value)
}

func (s *ConfigService) Unset(key string) error {
	if _, ok := Lookup(key); !ok {
		return fmt.Errorf("configops: unknown setting %q", key)
	}
	if s.Store == nil {
		return fmt.Errorf(errStoreRequired)
	}
	return s.Store.Unset(key)
}

// KeyRefused is a provider that turned a key down.
type KeyRefused struct{ Provider string }

func (e *KeyRefused) Error() string { return e.Provider + " does not accept the key" }

// keyChecks are where a provider tells a good key from a bad one, when its
// list of models is open to all.
var keyChecks = map[string]string{spec.ProviderOpenRouter: "/key"}

// TryProvider asks an API provider something only a good key gets an answer
// to. It returns a KeyRefused when the key is bad, and other errors when that
// could not be told.
func (s *ConfigService) TryProvider(ctx context.Context, name string) error {
	if s.Store == nil {
		return errors.New("configops: the settings store is required")
	}
	cfg, err := s.Store.ModelConfig()
	if err != nil {
		return err
	}
	provider, ok := spec.LookupProvider(cfg.Providers, name)
	if !ok || provider.BaseURL == "" {
		return fmt.Errorf("configops: %s has no address to ask", name)
	}
	key, ok, err := s.Store.Secret(ProviderSecretName(name))
	if err != nil || !ok {
		return errors.Join(err, fmt.Errorf("configops: %s has no key", name))
	}
	path := keyChecks[name]
	if path == "" {
		path = "/models"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(provider.BaseURL, "/")+path, nil)
	if err != nil {
		return err
	}
	if provider.API == spec.DialectAnthropicMessages && anthropic.IsOAuthToken(key) {
		anthropic.ApplyOAuthHeaders(req.Header, key, anthropic.ClaudeCodeVersion(), false)
	} else {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := s.Doer.Do(req)
	if err != nil {
		return err
	}
	_, readErr := io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if err := errors.Join(readErr, resp.Body.Close()); err != nil {
		return err
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return &KeyRefused{Provider: name}
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("configops: %s answered %s", name, resp.Status)
	}
	return nil
}
