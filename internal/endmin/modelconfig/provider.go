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
	// ProviderAntigravity is the provider name every Antigravity model is
	// addressed under, so antigravity models look like every other model:
	// "antigravity/<id>".
	ProviderAntigravity = "antigravity"

	// ProviderKind* are the transport kinds a provider can declare. A provider
	// is a model source first and a transport second, so every kind answers the
	// same questions: which models does it list, can they run, how do we start a
	// runtime for them and how do we run a worker on one.
	ProviderKindAPI         = "api"
	ProviderKindAntigravity = "antigravity"
	ProviderKindACP         = "acp"

	ProviderZAI         = "zai"
	ProviderOllamaCloud = "ollama-cloud"
	ProviderOpenCodeGo  = "opencode-go"
	ProviderOpenAI      = "openai"
	ProviderDeepSeek    = "deepseek"
	ProviderOpenRouter  = "openrouter"
	ProviderMoonshot    = "moonshot"

	apiKeySuffix = "_API_KEY"

	antigravityCommand = "agy"
)

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Provider describes one source of models. Kind selects the transport; empty
// Kind means ProviderKindAPI so that every provider written before kinds
// existed keeps working.
type Provider struct {
	Kind       string   `json:"kind,omitempty"`
	BaseURL    string   `json:"baseURL,omitempty"`
	APIKeyEnv  string   `json:"apiKeyEnv,omitempty"`
	JSONSchema bool     `json:"jsonSchema,omitempty"`
	Tools      bool     `json:"tools,omitempty"`
	Command    string   `json:"command,omitempty"`
	Args       []string `json:"args,omitempty"`
	Env        []string `json:"env,omitempty"`
	Models     []string `json:"models,omitempty"`
}

// TransportKind returns the provider kind, defaulting an unset kind to "api".
func (p Provider) TransportKind() string {
	if p.Kind == "" {
		return ProviderKindAPI
	}
	return p.Kind
}

func BuiltinProviders() map[string]Provider {
	return map[string]Provider{
		ProviderAntigravity: {Kind: ProviderKindAntigravity, Command: antigravityCommand},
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
	if configured.Kind != "" {
		merged.Kind = configured.Kind
	}
	if configured.Command != "" {
		merged.Command = configured.Command
	}
	if len(configured.Args) > 0 {
		merged.Args = configured.Args
	}
	if len(configured.Env) > 0 {
		merged.Env = configured.Env
	}
	if len(configured.Models) > 0 {
		merged.Models = configured.Models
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
	kind := provider.TransportKind()
	switch kind {
	case ProviderKindAPI, ProviderKindAntigravity, ProviderKindACP:
	default:
		return fmt.Errorf("kind: %q is not %q, %q or %q", provider.Kind, ProviderKindAPI, ProviderKindAntigravity, ProviderKindACP)
	}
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
	// A provider declares one transport; fields that only make sense for
	// another transport are rejected so a typo cannot silently select it.
	switch kind {
	case ProviderKindACP:
		if strings.TrimSpace(provider.Command) == "" {
			return errors.New("command: acp providers need a command")
		}
		if provider.BaseURL != "" {
			return errors.New("baseURL: acp providers do not take a base URL")
		}
		if provider.APIKeyEnv != "" {
			return errors.New("apiKeyEnv: acp providers do not take an API key")
		}
	case ProviderKindAntigravity:
		if provider.BaseURL != "" {
			return errors.New("baseURL: antigravity providers do not take a base URL")
		}
		if provider.APIKeyEnv != "" {
			return errors.New("apiKeyEnv: antigravity providers do not take an API key")
		}
	case ProviderKindAPI:
		if provider.Command != "" {
			return errors.New("command: api providers do not take a command")
		}
		if len(provider.Args) > 0 {
			return errors.New("args: api providers do not take arguments")
		}
		if len(provider.Env) > 0 {
			return errors.New("env: api providers do not take environment variables")
		}
	}
	return nil
}
