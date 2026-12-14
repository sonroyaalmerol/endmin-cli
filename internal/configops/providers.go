package configops

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/inventory"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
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

func (s *Service) Providers() ([]ProviderStatus, error) {
	if s.Store == nil {
		return nil, fmt.Errorf("configops: the settings store is required")
	}
	cfg, err := s.Store.ModelConfig()
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for name := range modelconfig.BuiltinProviders() {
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
		provider, _ := modelconfig.LookupProvider(cfg.Providers, name)
		status := ProviderStatus{
			Name:    name,
			Label:   inventory.ProviderLabel(name),
			Kind:    provider.TransportKind(),
			Command: provider.Command,
			Args:    slices.Clone(provider.Args),
			Models:  slices.Clone(provider.Models),
		}
		if status.Label == "" {
			status.Label = name
		}
		if status.Kind == modelconfig.ProviderKindAPI {
			status.EnvVar = provider.APIKeyEnv
			if status.EnvVar == "" {
				status.EnvVar = modelconfig.APIKeyEnvName(name)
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

func (s *Service) providerSource(name, envVar string) string {
	if ok, _ := s.Store.SecretStatus(settings.ProviderSecretName(name)); ok {
		return sourceSecret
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
func (s *Service) providerRuntimeSource(provider modelconfig.Provider) (command, source string) {
	command = strings.TrimSpace(provider.Command)
	if command == "" && provider.TransportKind() == modelconfig.ProviderKindAntigravity {
		command = defaultAntigravityCommand
	}
	if command == "" {
		return "", ""
	}
	if !s.commandAvailable(command) {
		return command, ""
	}
	if provider.TransportKind() == modelconfig.ProviderKindAntigravity {
		return command, sourceBinary
	}
	return command, sourceCommand
}

func (s *Service) commandAvailable(command string) bool {
	lookPath := s.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	path, err := lookPath(command)
	return err == nil && strings.TrimSpace(path) != ""
}

func (s *Service) Login(provider, key string) error {
	value := strings.TrimSpace(key)
	if value == "" {
		return fmt.Errorf("configops: the %s key must not be empty", provider)
	}
	if !s.knownProvider(provider) {
		return fmt.Errorf("configops: unknown provider %q", provider)
	}
	return s.Store.SetSecret(settings.ProviderSecretName(provider), value)
}

func (s *Service) Logout(provider string) error {
	if !s.knownProvider(provider) {
		return fmt.Errorf("configops: unknown provider %q", provider)
	}
	return s.Store.DeleteSecret(settings.ProviderSecretName(provider))
}

func (s *Service) StoredProviders() ([]string, error) {
	statuses, err := s.Store.SecretStatuses()
	if err != nil {
		return nil, err
	}
	out := []string{}
	for name := range statuses {
		provider, ok := strings.CutPrefix(name, "provider/")
		if !ok || provider == "" {
			continue
		}
		out = append(out, provider)
	}
	slices.Sort(out)
	return out, nil
}

// SaveACPProvider stores an acp provider: a local agent subprocess that lists
// and runs models exactly like an api or antigravity provider. It is validated
// with the same modelconfig rules a workflow-models.json file goes through.
func (s *Service) SaveACPProvider(name, command string, args, env, models []string) error {
	if err := s.requireStore(); err != nil {
		return err
	}
	if err := modelconfig.CheckProviderName(name); err != nil {
		return fmt.Errorf("configops: provider %q: %w", name, err)
	}
	provider := modelconfig.Provider{
		Kind:    modelconfig.ProviderKindACP,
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
func (s *Service) DeleteProvider(name string) error {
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
func (s *Service) providerDoc() (map[string]json.RawMessage, error) {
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
func (s *Service) saveProvider(name string, provider modelconfig.Provider) error {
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

func (s *Service) requireStore() error {
	if s.Store == nil {
		return fmt.Errorf("configops: the settings store is required")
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

func (s *Service) knownProvider(name string) bool {
	cfg, err := s.Store.ModelConfig()
	if err != nil {
		return false
	}
	if _, ok := modelconfig.LookupProvider(cfg.Providers, name); ok {
		return true
	}
	return false
}
