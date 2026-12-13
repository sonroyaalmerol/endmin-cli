package configops

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/inventory"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

type ProviderStatus struct {
	Name       string
	Label      string
	EnvVar     string
	Configured bool
	Source     string
}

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
		envVar := provider.APIKeyEnv
		if envVar == "" {
			envVar = modelconfig.APIKeyEnvName(name)
		}
		status := ProviderStatus{
			Name:   name,
			Label:  inventory.ProviderLabel(name),
			EnvVar: envVar,
		}
		status.Source = s.providerSource(name, envVar)
		status.Configured = status.Source != ""
		if status.Label == "" {
			status.Label = name
		}
		out = append(out, status)
	}
	return out, nil
}

func (s *Service) providerSource(name, envVar string) string {
	if ok, _ := s.Store.SecretStatus(settings.ProviderSecretName(name)); ok {
		return "secret"
	}
	getenv := s.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	if strings.TrimSpace(getenv(envVar)) != "" {
		return "env"
	}
	if strings.TrimSpace(s.AgentDir) != "" {
		if info, err := os.Stat(filepath.Join(s.AgentDir, llm.KeysDirName, name)); err == nil && info.Mode().IsRegular() {
			return "file"
		}
	}
	return ""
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
