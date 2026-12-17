package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/a-h/templ"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/ui"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
)

type providerPreset struct {
	ID         string
	Label      string
	Name       string
	BaseURL    string
	KeyURL     string
	Builtin    bool
	Tools      bool
	JSONSchema bool
	Custom     bool
	Suggest    []string
}

var providerPresetTable = []providerPreset{
	{ID: "openai", Label: "OpenAI", Name: spec.ProviderOpenAI, Builtin: true, KeyURL: "https://platform.openai.com/api-keys", Suggest: []string{"gpt-5", "gpt-4.1", "gpt-4o"}},
	{ID: "anthropic", Label: "Anthropic", Name: "anthropic", BaseURL: "https://api.anthropic.com/v1/", KeyURL: "https://console.anthropic.com/settings/keys", Tools: true, Suggest: []string{"claude-sonnet-4-5", "claude-sonnet-4", "claude-3-7-sonnet"}},
	{ID: "gemini", Label: "Google Gemini", Name: "gemini", BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai/", KeyURL: "https://aistudio.google.com/apikey", Tools: true, Suggest: []string{"gemini-2.5-pro", "gemini-2.5-flash"}},
	{ID: "openrouter", Label: "OpenRouter", Name: spec.ProviderOpenRouter, Builtin: true, KeyURL: "https://openrouter.ai/keys", Suggest: []string{"claude-sonnet-4.5", "gpt-5"}},
	{ID: "deepseek", Label: "DeepSeek", Name: spec.ProviderDeepSeek, Builtin: true, KeyURL: "https://platform.deepseek.com/api_keys", Suggest: []string{"deepseek-chat"}},
	{ID: "groq", Label: "Groq", Name: "groq", BaseURL: "https://api.groq.com/openai/v1", KeyURL: "https://console.groq.com/keys", Tools: true, Suggest: []string{"llama-3.3-70b", "llama-3.1-8b"}},
	{ID: "mistral", Label: "Mistral", Name: "mistral", BaseURL: "https://api.mistral.ai/v1", KeyURL: "https://console.mistral.ai/api-keys/", Tools: true, Suggest: []string{"mistral-large-latest", "mistral-small-latest"}},
	{ID: spec.ProviderZAI, Label: "Z.ai", Name: spec.ProviderZAI, Builtin: true, KeyURL: "https://z.ai/manage-apikey/apikey-list", Suggest: []string{"glm-5", "glm-4.6"}},
	{ID: spec.ProviderOllamaCloud, Label: "Ollama Cloud", Name: spec.ProviderOllamaCloud, Builtin: true, KeyURL: "https://ollama.com/settings/keys", Suggest: []string{"kimi-k2", "deepseek-v3"}},
	{ID: spec.ProviderOpenCodeGo, Label: "OpenCode Go", Name: spec.ProviderOpenCodeGo, Builtin: true, Suggest: []string{"glm-5"}},
	{ID: "ollama-local", Label: "Ollama (this machine)", Name: "ollama", BaseURL: "http://localhost:11434/v1", Suggest: []string{"llama3.3", "qwen3"}},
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
			if provider, ok := spec.LookupProvider(cfg.Providers, preset.Name); ok {
				if baseURL := strings.TrimSpace(provider.BaseURL); baseURL != "" {
					return strings.TrimRight(baseURL, "/")
				}
			}
		}
	}
	if provider, ok := spec.LookupProvider(nil, preset.Name); ok {
		if baseURL := strings.TrimSpace(provider.BaseURL); baseURL != "" {
			return strings.TrimRight(baseURL, "/")
		}
	}
	return strings.TrimRight(strings.TrimSpace(preset.BaseURL), "/")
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
		if err := spec.CheckProviderName(name); err != nil {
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

const (
	quickKeyMaxLength     = 4 * 1024
	quickModelMaxLength   = 200
	quickTestTimeout      = 10 * time.Second
	quickTestMaxBody      = 1 << 20
	quickModelLimit       = 500
	quickInvalidDocNotice = "Your model configuration has an error; repair it in Advanced model configuration."
)

func (s *Server) configQuickProvider(r *http.Request) views.ConfigQuickCard {
	return s.quickCard(r, "", nil, "")
}

func (s *Server) quickCard(r *http.Request, selectedID string, form url.Values, errText string) views.ConfigQuickCard {
	card := views.ConfigQuickCard{Writable: s.remoteConfigWritable(r), Error: errText}
	presets := providerPresetTable
	if len(presets) == 0 {
		card.Error = "No provider presets are available on this server."
		return card
	}
	preset := presets[0]
	for _, candidate := range presets {
		if candidate.ID == selectedID {
			preset = candidate
		}
	}
	options := make([]ui.SelectOption, 0, len(presets))
	for _, candidate := range presets {
		options = append(options, ui.SelectOption{Value: candidate.ID, Label: candidate.Label, Selected: candidate.ID == preset.ID})
	}
	card.Presets = options
	fields := s.quickFields(preset)
	if fields.Custom && form != nil {
		fields.Name.Value = strings.TrimSpace(form.Get("name"))
		fields.BaseURL.Value = strings.TrimSpace(form.Get("baseURL"))
	}
	card.Fields = fields
	return card
}

func (s *Server) quickFields(preset providerPreset) views.ConfigQuickFieldSet {
	fields := views.ConfigQuickFieldSet{Preset: preset.ID, Label: preset.Label, Custom: preset.Custom}
	fields.Key = views.ConfigQuickField{
		ID:          "quick-provider-key",
		Name:        "key",
		Label:       "API key",
		Type:        "password",
		Placeholder: "Paste the provider key",
		Hint:        "Stored keys are never shown again.",
		Link:        preset.KeyURL,
		LinkText:    "Get a key",
	}
	if preset.ID == "ollama-local" {
		fields.Key.Hint = "Leave blank if this Ollama install does not need a key."
	}
	name := preset.Name
	if preset.Custom {
		name = ""
	}
	if s.opts.Settings != nil && name != "" {
		if set, hint := s.opts.Settings.SecretStatus(settings.ProviderSecretName(name)); set {
			fields.Key.Hint = "A key is already stored (" + hint + "). Leave blank to reuse it."
		}
	}
	if preset.Custom {
		fields.Name = views.ConfigQuickField{ID: "quick-provider-name", Name: "name", Label: "Provider name", Placeholder: "my-provider", Hint: "Letters, digits, dots, dashes and underscores."}
		fields.BaseURL = views.ConfigQuickField{ID: "quick-provider-base-url", Name: "baseURL", Label: "Base URL", Placeholder: "https://api.example.com/v1", Hint: "OpenAI-compatible base URL, including /v1 if the API needs it."}
	}
	return fields
}

func (s *Server) quickFieldsFor(ctx context.Context, form url.Values) views.ConfigQuickFieldSet {
	preset, ok := presetByID(strings.TrimSpace(form.Get("preset")))
	if !ok {
		presets := providerPresetTable
		if len(presets) == 0 {
			return views.ConfigQuickFieldSet{Error: "No provider presets are available on this server."}
		}
		preset = presets[0]
	}
	return s.quickFields(preset)
}

func (s *Server) handleProviderQuickFields(w http.ResponseWriter, r *http.Request) {
	if !s.configWriteGate(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.render(w, r, http.StatusOK, views.ConfigQuickFields(views.ConfigQuickFieldSet{Error: "Invalid form."}))
		return
	}
	s.render(w, r, http.StatusOK, views.ConfigQuickFields(s.quickFieldsFor(r.Context(), r.Form)))
}

func (s *Server) providerTestDoer() *http.Client {
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (s *Server) providerTestKey(name string, form url.Values) (string, error) {
	key := strings.TrimSpace(form.Get("key"))
	if key == "" {
		if s.opts.Settings != nil && name != "" {
			if stored, ok, err := s.opts.Settings.Secret(settings.ProviderSecretName(name)); err == nil && ok {
				return stored, nil
			}
		}
		return "", nil
	}
	if len(key) > quickKeyMaxLength {
		return "", errors.New("The key is too long.")
	}
	if strings.ContainsAny(key, "\r\n") {
		return "", errors.New("The key must be a single line.")
	}
	return key, nil
}

func (s *Server) handleProviderTest(w http.ResponseWriter, r *http.Request) {
	if !s.configWriteGate(w, r) {
		return
	}
	if !s.providerTestMu.TryLock() {
		s.render(w, r, http.StatusOK, views.ConfigQuickResult(views.ConfigQuickOutcome{Message: "A test is already running."}))
		return
	}
	defer s.providerTestMu.Unlock()
	if err := r.ParseForm(); err != nil {
		s.render(w, r, http.StatusOK, views.ConfigQuickResult(views.ConfigQuickOutcome{Message: "Invalid form."}))
		return
	}
	name, baseURL, preset, err := s.resolvePreset(r.Form)
	if err != nil {
		s.render(w, r, http.StatusOK, views.ConfigQuickResult(views.ConfigQuickOutcome{Message: err.Error()}))
		return
	}
	key, err := s.providerTestKey(name, r.Form)
	if err != nil {
		s.render(w, r, http.StatusOK, views.ConfigQuickResult(views.ConfigQuickOutcome{Message: err.Error()}))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), quickTestTimeout)
	defer cancel()
	s.render(w, r, http.StatusOK, views.ConfigQuickResult(s.providerTest(ctx, preset, baseURL, key)))
}

func (s *Server) providerTest(ctx context.Context, preset providerPreset, baseURL, key string) views.ConfigQuickOutcome {
	doer := s.providerTestDoer()
	status, body, err := providerRequest(ctx, doer, http.MethodGet, strings.TrimRight(baseURL, "/")+"/models", key, nil)
	if err != nil {
		return views.ConfigQuickOutcome{Message: providerTestError(err)}
	}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return views.ConfigQuickOutcome{Message: "Key rejected"}
	case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
		if len(preset.Suggest) == 0 {
			return views.ConfigQuickOutcome{Message: fmt.Sprintf("HTTP %d", status)}
		}
		return s.providerChatProbe(ctx, doer, preset, baseURL, key)
	case status < 200 || status > 299:
		return views.ConfigQuickOutcome{Message: fmt.Sprintf("HTTP %d", status)}
	}
	models := modelIDs(body)
	return views.ConfigQuickOutcome{OK: true, Message: quickConnectedMessage(len(models)), Models: quickModelOptions(models, preset.Suggest), Default: true}
}

func (s *Server) providerChatProbe(ctx context.Context, doer *http.Client, preset providerPreset, baseURL, key string) views.ConfigQuickOutcome {
	payload, err := json.Marshal(map[string]any{
		"model":      preset.Suggest[0],
		"max_tokens": 1,
		"messages":   []map[string]string{{"role": "user", "content": "ping"}},
	})
	if err != nil {
		return views.ConfigQuickOutcome{Message: "Could not build the test request."}
	}
	status, _, err := providerRequest(ctx, doer, http.MethodPost, strings.TrimRight(baseURL, "/")+"/chat/completions", key, payload)
	if err != nil {
		return views.ConfigQuickOutcome{Message: providerTestError(err)}
	}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return views.ConfigQuickOutcome{Message: "Key rejected"}
	case status < 200 || status > 299:
		return views.ConfigQuickOutcome{Message: fmt.Sprintf("HTTP %d", status)}
	}
	model := preset.Suggest[0]
	return views.ConfigQuickOutcome{OK: true, Message: "Connected · chat check passed", Models: []ui.SelectOption{{Value: model, Label: model, Selected: true}}, Default: true}
}

func providerRequest(ctx context.Context, doer *http.Client, method, target, key string, body []byte) (status int, data []byte, err error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := doer.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer base.JoinErr(&err, resp.Body.Close)
	data, err = io.ReadAll(io.LimitReader(resp.Body, quickTestMaxBody))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, data, nil
}

func providerTestError(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "The test timed out."
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "The test timed out."
	}
	return "Could not reach the provider."
}

func quickConnectedMessage(count int) string {
	return fmt.Sprintf("Connected · %d models", count)
}

func modelIDs(body []byte) []string {
	return llm.ParseModelIDs(body, quickModelLimit)
}

func quickModelOptions(models, suggest []string) []ui.SelectOption {
	selected := quickSuggestedModel(models, suggest)
	out := make([]ui.SelectOption, 0, len(models))
	for _, id := range models {
		out = append(out, ui.SelectOption{Value: id, Label: id, Selected: id == selected})
	}
	return out
}

func quickSuggestedModel(models, suggest []string) string {
	for _, hint := range suggest {
		hint = strings.ToLower(hint)
		for _, id := range models {
			if strings.Contains(strings.ToLower(id), hint) {
				return id
			}
		}
	}
	if len(models) > 0 {
		return models[0]
	}
	return ""
}

func (s *Server) handleProviderQuickSave(w http.ResponseWriter, r *http.Request) {
	if !s.configWriteGate(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "Invalid form")
		return
	}
	presetID := strings.TrimSpace(r.PostForm.Get("preset"))
	name, baseURL, preset, err := s.resolvePreset(r.PostForm)
	if err != nil {
		s.renderQuickError(w, r, presetID, r.PostForm, err.Error())
		return
	}
	key, err := s.quickSaveKey(name, preset, r.PostForm)
	if err != nil {
		s.renderQuickError(w, r, preset.ID, r.PostForm, err.Error())
		return
	}
	model := strings.TrimSpace(r.PostForm.Get("model"))
	makeDefault := quickDefaultChecked(r.PostForm)
	if makeDefault && model != "" {
		if err := checkQuickModel(model); err != nil {
			s.renderQuickError(w, r, preset.ID, r.PostForm, err.Error())
			return
		}
	}
	doc, err := s.opts.Settings.ModelConfigDoc()
	if err != nil {
		s.renderQuickError(w, r, preset.ID, r.PostForm, err.Error())
		return
	}
	cfg := spec.ModelConfig{}
	if !blankModelDoc(doc) {
		parsed, err := spec.ParseModelConfig(doc, nil)
		if err != nil {
			s.renderQuickError(w, r, preset.ID, r.PostForm, quickInvalidDocNotice)
			return
		}
		cfg = parsed
	}
	top, err := decodeModelDoc(doc)
	if err != nil {
		s.renderQuickError(w, r, preset.ID, r.PostForm, quickInvalidDocNotice)
		return
	}
	if !preset.Builtin {
		if err := applyQuickProvider(top, name, baseURL, preset); err != nil {
			s.renderQuickError(w, r, preset.ID, r.PostForm, err.Error())
			return
		}
	}
	if makeDefault && model != "" {
		if err := applyQuickPrimary(top, cfg.Chain(spec.Primary), name+"/"+model); err != nil {
			s.renderQuickError(w, r, preset.ID, r.PostForm, err.Error())
			return
		}
	}
	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		s.renderQuickError(w, r, preset.ID, r.PostForm, err.Error())
		return
	}
	if err := s.opts.Settings.SetModelConfig(out); err != nil {
		s.renderQuickError(w, r, preset.ID, r.PostForm, err.Error())
		return
	}
	if key != "" {
		if err := s.opts.Settings.SetSecret(settings.ProviderSecretName(name), key); err != nil {
			s.renderQuickError(w, r, preset.ID, r.PostForm, err.Error())
			return
		}
	}
	s.modelsMu.Lock()
	s.modelsLoaded = false
	s.modelsMu.Unlock()
	s.invalidateProviderModels()
	message := "Added " + preset.Label + "."
	if makeDefault && model != "" {
		message = "Added " + preset.Label + ". " + model + " is first in the primary assignment."
	}
	if r.Header.Get("HX-Request") != "true" {
		http.Redirect(w, r, "/config", http.StatusSeeOther)
		return
	}
	card := s.quickCard(r, preset.ID, nil, "")
	card.Result = views.ConfigQuickOutcome{OK: true, Message: message}
	s.renderAt(w, r, http.StatusOK, views.ConfigQuickProvider(card), s.quickSavedSections(r))
}

func (s *Server) quickSavedSections(r *http.Request) templ.Component {
	form := s.configModelForm(r)
	form.Saved = true
	return views.ConfigQuickSavedSections(form, s.configSecrets(r))
}

func (s *Server) renderQuickError(w http.ResponseWriter, r *http.Request, presetID string, form url.Values, errText string) {
	s.renderAt(w, r, http.StatusOK, views.ConfigQuickProvider(s.quickCard(r, presetID, form, errText)))
}

func (s *Server) quickSaveKey(name string, preset providerPreset, form url.Values) (string, error) {
	key := strings.TrimSpace(form.Get("key"))
	if key != "" {
		if len(key) > quickKeyMaxLength {
			return "", errors.New("The key is too long.")
		}
		if strings.ContainsAny(key, "\r\n") {
			return "", errors.New("The key must be a single line.")
		}
		return key, nil
	}
	if preset.ID == "ollama-local" {
		return "", nil
	}
	if name != "" && s.opts.Settings != nil {
		if _, ok, err := s.opts.Settings.Secret(settings.ProviderSecretName(name)); err == nil && ok {
			return "", nil
		}
	}
	return "", errors.New("Paste the provider key first.")
}

func quickDefaultChecked(form url.Values) bool {
	switch strings.TrimSpace(form.Get("default")) {
	case "", "false", "0", "off":
		return false
	}
	return true
}

func checkQuickModel(model string) error {
	switch {
	case len(model) > quickModelMaxLength:
		return errors.New("The model id is too long.")
	case strings.IndexFunc(model, func(r rune) bool { return r <= ' ' || r == 0x7f }) >= 0:
		return errors.New("The model id must not contain whitespace.")
	}
	return nil
}

func applyQuickProvider(doc map[string]json.RawMessage, name, baseURL string, preset providerPreset) error {
	providers := map[string]map[string]any{}
	if raw, ok := doc["providers"]; ok {
		if err := json.Unmarshal(raw, &providers); err != nil {
			return errors.New("The stored providers are not a JSON object; repair them in Advanced model configuration.")
		}
	}
	if providers == nil {
		providers = map[string]map[string]any{}
	}
	entry := providers[name]
	if entry == nil {
		entry = map[string]any{}
	}
	entry["baseURL"] = baseURL
	if preset.Custom {
		keepQuickFlag(entry, "tools", preset.Tools)
		keepQuickFlag(entry, "jsonSchema", preset.JSONSchema)
	} else {
		entry["tools"] = preset.Tools
		entry["jsonSchema"] = preset.JSONSchema
	}
	providers[name] = entry
	return setModelValue(doc, "providers", providers)
}

func keepQuickFlag(entry map[string]any, key string, value bool) {
	if _, ok := entry[key]; !ok {
		entry[key] = value
	}
}

func applyQuickPrimary(doc map[string]json.RawMessage, existing []string, key string) error {
	chain := make([]string, 0, len(existing)+1)
	chain = append(chain, key)
	for _, entry := range existing {
		if entry == key {
			continue
		}
		chain = append(chain, entry)
	}
	roles := map[string][]string{}
	if raw, ok := doc["roles"]; ok {
		if err := json.Unmarshal(raw, &roles); err != nil {
			return err
		}
	}
	roles["primary"] = chain
	delete(doc, "preferences")
	return setModelValue(doc, "roles", roles)
}
