package modelconfig

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

const (
	ProviderZAI         = "zai"
	ProviderOllamaCloud = "ollama-cloud"
	ProviderOpenCodeGo  = "opencode-go"
	ProviderOpenAI      = "openai"
	ProviderDeepSeek    = "deepseek"
	ProviderOpenRouter  = "openrouter"
	ProviderMoonshot    = "moonshot"

	apiKeySuffix = "_API_KEY"
)

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type Provider struct {
	BaseURL    string `json:"baseURL,omitempty"`
	APIKeyEnv  string `json:"apiKeyEnv,omitempty"`
	JSONSchema bool   `json:"jsonSchema,omitempty"`
	Tools      bool   `json:"tools,omitempty"`
}

func BuiltinProviders() map[string]Provider {
	return map[string]Provider{
		ProviderZAI:         {BaseURL: "https://api.z.ai/api/paas/v4", APIKeyEnv: "ZAI_API_KEY", Tools: true},
		ProviderOllamaCloud: {BaseURL: "https://ollama.com/v1", APIKeyEnv: "OLLAMA_CLOUD_API_KEY", Tools: true},
		ProviderOpenCodeGo:  {BaseURL: "https://opencode.ai/inference/go/v1", APIKeyEnv: "OPENCODE_GO_API_KEY", Tools: true},
		ProviderOpenAI:      {BaseURL: "https://api.openai.com/v1", APIKeyEnv: "OPENAI_API_KEY", Tools: true, JSONSchema: true},
		ProviderDeepSeek:    {BaseURL: "https://api.deepseek.com/v1", APIKeyEnv: "DEEPSEEK_API_KEY", Tools: true},
		ProviderOpenRouter:  {BaseURL: "https://openrouter.ai/api/v1", APIKeyEnv: "OPENROUTER_API_KEY", Tools: true},
	}
}

func LookupProvider(providers map[string]Provider, name string) (Provider, bool) {
	builtin, hasBuiltin := BuiltinProviders()[name]
	configured, hasConfigured := providers[name]
	switch {
	case !hasBuiltin && !hasConfigured:
		return Provider{}, false
	case !hasConfigured:
		return builtin, true
	case !hasBuiltin:
		return configured, true
	}
	merged := builtin
	if configured.BaseURL != "" {
		merged.BaseURL = configured.BaseURL
	}
	if configured.APIKeyEnv != "" {
		merged.APIKeyEnv = configured.APIKeyEnv
	}
	merged.JSONSchema = merged.JSONSchema || configured.JSONSchema
	merged.Tools = merged.Tools || configured.Tools
	return merged, true
}

func (c Config) Provider(name string) (Provider, bool) {
	return LookupProvider(c.Providers, name)
}

func APIKeyEnvName(provider string) string {
	upper := strings.ToUpper(provider)
	mapped := strings.Map(func(r rune) rune {
		switch {
		case r >= 'A' && r <= 'Z':
			return r
		case r >= '0' && r <= '9':
			return r
		default:
			return '_'
		}
	}, upper)
	return mapped + apiKeySuffix
}

func validateProviders(providers map[string]Provider) error {
	names := make([]string, 0, len(providers))
	for name := range providers {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if err := CheckProviderName(name); err != nil {
			return fmt.Errorf("providers: %q: %w", name, err)
		}
		if err := checkProvider(providers[name]); err != nil {
			return fmt.Errorf("providers: %q: %w", name, err)
		}
	}
	return nil
}

func CheckProviderName(name string) error {
	switch {
	case name == "":
		return errors.New("must be non-empty")
	case strings.ContainsAny(name, `/\`):
		return errors.New("must not contain a path separator")
	case strings.IndexFunc(name, func(r rune) bool { return r <= ' ' || r == 0x7f }) >= 0:
		return errors.New("must not contain whitespace")
	case name == "." || name == "..":
		return errors.New("must be a plain name")
	}
	return nil
}

func checkProvider(provider Provider) error {
	if provider.BaseURL != "" {
		parsed, err := url.Parse(provider.BaseURL)
		if err != nil {
			return fmt.Errorf("baseURL: %w", err)
		}
		if parsed.Scheme != "http" && parsed.Scheme != "https" {
			return fmt.Errorf("baseURL: scheme %q is not http or https", parsed.Scheme)
		}
		if parsed.Host == "" {
			return errors.New("baseURL: must name a host")
		}
	}
	if provider.APIKeyEnv != "" && !envNameRE.MatchString(provider.APIKeyEnv) {
		return fmt.Errorf("apiKeyEnv: %q is not an environment variable name", provider.APIKeyEnv)
	}
	return nil
}
