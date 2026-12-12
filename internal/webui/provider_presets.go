package webui

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
)

type providerPreset struct {
	ID           string
	Label        string
	Name         string
	BaseURL      string
	KeyURL       string
	Builtin      bool
	Tools        bool
	JSONSchema   bool
	OperatorOnly bool
	Custom       bool
	Suggest      []string
}

var providerPresetTable = []providerPreset{
	{ID: "openai", Label: "OpenAI", Name: modelconfig.ProviderOpenAI, Builtin: true, KeyURL: "https://platform.openai.com/api-keys", Suggest: []string{"gpt-5", "gpt-4.1", "gpt-4o"}},
	{ID: "anthropic", Label: "Anthropic (compatibility API)", Name: "anthropic", BaseURL: "https://api.anthropic.com/v1/", KeyURL: "https://console.anthropic.com/settings/keys", Tools: true, Suggest: []string{"claude-sonnet-4-5", "claude-sonnet-4", "claude-3-7-sonnet"}},
	{ID: "gemini", Label: "Google Gemini", Name: "gemini", BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai/", KeyURL: "https://aistudio.google.com/apikey", Tools: true, Suggest: []string{"gemini-2.5-pro", "gemini-2.5-flash"}},
	{ID: "openrouter", Label: "OpenRouter", Name: modelconfig.ProviderOpenRouter, Builtin: true, KeyURL: "https://openrouter.ai/keys", Suggest: []string{"claude-sonnet-4.5", "gpt-5"}},
	{ID: "deepseek", Label: "DeepSeek", Name: modelconfig.ProviderDeepSeek, Builtin: true, KeyURL: "https://platform.deepseek.com/api_keys", Suggest: []string{"deepseek-chat"}},
	{ID: "groq", Label: "Groq", Name: "groq", BaseURL: "https://api.groq.com/openai/v1", KeyURL: "https://console.groq.com/keys", Tools: true, Suggest: []string{"llama-3.3-70b", "llama-3.1-8b"}},
	{ID: "mistral", Label: "Mistral", Name: "mistral", BaseURL: "https://api.mistral.ai/v1", KeyURL: "https://console.mistral.ai/api-keys/", Tools: true, Suggest: []string{"mistral-large-latest", "mistral-small-latest"}},
	{ID: modelconfig.ProviderZAI, Label: "Z.ai", Name: modelconfig.ProviderZAI, Builtin: true, KeyURL: "https://z.ai/manage-apikey/apikey-list", Suggest: []string{"glm-5", "glm-4.6"}},
	{ID: modelconfig.ProviderOllamaCloud, Label: "Ollama Cloud", Name: modelconfig.ProviderOllamaCloud, Builtin: true, KeyURL: "https://ollama.com/settings/keys", Suggest: []string{"kimi-k2", "deepseek-v3"}},
	{ID: modelconfig.ProviderOpenCodeGo, Label: "OpenCode Go", Name: modelconfig.ProviderOpenCodeGo, Builtin: true, Suggest: []string{"glm-5"}},
	{ID: "ollama-local", Label: "Ollama (this machine)", Name: "ollama", BaseURL: "http://localhost:11434/v1", OperatorOnly: true, Suggest: []string{"llama3.3", "qwen3"}},
	{ID: "custom", Label: "Other (OpenAI-compatible)", Name: "", Custom: true},
}

func presetByID(id string) (providerPreset, bool) {
	for _, preset := range providerPresetTable {
		if preset.ID == id {
			return preset, true
		}
	}
	return providerPreset{}, false
}

func (s *Server) presetBaseURL(preset providerPreset) string {
	if preset.Custom {
		return ""
	}
	if s.opts.Settings != nil {
		if cfg, err := s.opts.Settings.ModelConfig(); err == nil {
			if provider, ok := modelconfig.LookupProvider(cfg.Providers, preset.Name); ok {
				if baseURL := strings.TrimSpace(provider.BaseURL); baseURL != "" {
					return strings.TrimRight(baseURL, "/")
				}
			}
		}
	}
	if provider, ok := modelconfig.LookupProvider(nil, preset.Name); ok {
		if baseURL := strings.TrimSpace(provider.BaseURL); baseURL != "" {
			return strings.TrimRight(baseURL, "/")
		}
	}
	return strings.TrimRight(strings.TrimSpace(preset.BaseURL), "/")
}

func (s *Server) visiblePresets(ctx context.Context) []providerPreset {
	out := make([]providerPreset, 0, len(providerPresetTable))
	for _, preset := range providerPresetTable {
		if preset.OperatorOnly && s.opts.Tenant != nil {
			if s.opts.Tenant.Egress == nil {
				continue
			}
			baseURL := s.presetBaseURL(preset)
			if baseURL == "" || s.opts.Tenant.Egress.CheckURL(ctx, baseURL, nil) != nil {
				continue
			}
		}
		out = append(out, preset)
	}
	return out
}

func checkProviderBaseURL(raw string) error {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return errors.New("Enter an http:// or https:// base URL.")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return errors.New("The base URL must start with http:// or https://.")
	}
	if parsed.Host == "" {
		return errors.New("The base URL must include a host.")
	}
	return nil
}

func (s *Server) resolvePreset(form url.Values) (string, string, providerPreset, error) {
	preset, ok := presetByID(strings.TrimSpace(form.Get("preset")))
	if !ok {
		return "", "", providerPreset{}, errors.New("Choose a provider preset.")
	}
	if preset.Custom {
		name := strings.TrimSpace(form.Get("name"))
		if err := modelconfig.CheckProviderName(name); err != nil {
			return "", "", preset, fmt.Errorf("Provider name: %w", err)
		}
		baseURL := strings.TrimSpace(form.Get("baseURL"))
		if err := checkProviderBaseURL(baseURL); err != nil {
			return "", "", preset, err
		}
		return name, strings.TrimRight(baseURL, "/"), preset, nil
	}
	baseURL := s.presetBaseURL(preset)
	if baseURL == "" {
		return "", "", preset, errors.New("This provider has no base URL; set one in the advanced editor.")
	}
	return preset.Name, baseURL, preset, nil
}
