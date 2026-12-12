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
	"os"
	"sort"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/errs"
	"github.com/sonroyaalmerol/endmin-cli/internal/netguard"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/ui/primitives"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
)

const (
	quickKeyMaxLength = 4 * 1024
	quickTestTimeout  = 10 * time.Second
	quickTestMaxBody  = 1 << 20
	quickModelLimit   = 500
)

func (s *Server) quickGate(w http.ResponseWriter, r *http.Request) bool {
	if s.opts.Settings == nil {
		s.fail(w, r, http.StatusNotFound, "Settings are not available")
		return false
	}
	if !s.remoteConfigWritable(r) {
		s.fail(w, r, http.StatusForbidden, "Config writes are not allowed for this client")
		return false
	}
	return true
}

func (s *Server) configQuickProvider(r *http.Request) views.ConfigQuickCard {
	card := views.ConfigQuickCard{Writable: s.remoteConfigWritable(r)}
	presets := s.visiblePresets(r.Context())
	if len(presets) == 0 {
		card.Error = "No provider presets are available on this server."
		return card
	}
	options := make([]primitives.SelectOption, 0, len(presets))
	for i, preset := range presets {
		options = append(options, primitives.SelectOption{Value: preset.ID, Label: preset.Label, Selected: i == 0})
	}
	card.Presets = options
	card.Fields = s.quickFields(presets[0])
	card.DriverHint = s.quickDriverHint()
	return card
}

func (s *Server) quickDriverHint() string {
	if s.opts.Tenant == nil {
		return ""
	}
	home := s.antigravityHome()
	if home == "" {
		return ""
	}
	if _, err := os.Stat(antigravityTokenPath(home)); err == nil {
		return ""
	}
	if s.core.Driver() != "agy" {
		return ""
	}
	return "The driver is set to agy but this account has no Antigravity login. Add a provider below and switch the driver to api in Advanced model configuration, or connect Antigravity above."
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
		presets := s.visiblePresets(ctx)
		if len(presets) == 0 {
			return views.ConfigQuickFieldSet{Error: "No provider presets are available on this server."}
		}
		preset = presets[0]
	}
	return s.quickFields(preset)
}

func (s *Server) handleProviderQuickFields(w http.ResponseWriter, r *http.Request) {
	if !s.quickGate(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.render(w, r, http.StatusOK, views.ConfigQuickFields(views.ConfigQuickFieldSet{Error: "Invalid form."}))
		return
	}
	s.render(w, r, http.StatusOK, views.ConfigQuickFields(s.quickFieldsFor(r.Context(), r.Form)))
}

func (s *Server) providerTestDoer() *http.Client {
	if s.opts.Tenant != nil && s.opts.Tenant.Egress != nil {
		return s.opts.Tenant.Egress.Client()
	}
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
	if !s.quickGate(w, r) {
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
	if s.opts.Tenant != nil && s.opts.Tenant.Egress != nil {
		if err := s.opts.Tenant.Egress.CheckURL(r.Context(), baseURL, nil); err != nil {
			message := "the base URL points to a private or internal address; ask the operator to allow it"
			if guardErr := s.tenantProviderEgress(r.Context(), map[string]modelconfig.Provider{name: {BaseURL: baseURL}}); guardErr != nil {
				message = guardErr.Error()
			}
			s.render(w, r, http.StatusOK, views.ConfigQuickResult(views.ConfigQuickOutcome{Message: message}))
			return
		}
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
	return views.ConfigQuickOutcome{OK: true, Message: quickConnectedMessage(0), Default: true}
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
	defer errs.Join(&err, resp.Body.Close)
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
	case errors.Is(err, netguard.ErrBlocked):
		return "The provider address is blocked by the egress guard; ask the operator to allow it."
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
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return nil
	}
	seen := make(map[string]bool, len(payload.Data))
	out := make([]string, 0, len(payload.Data))
	for _, item := range payload.Data {
		id := strings.TrimSpace(item.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	sort.Strings(out)
	if len(out) > quickModelLimit {
		out = out[:quickModelLimit]
	}
	return out
}

func quickModelOptions(models, suggest []string) []primitives.SelectOption {
	selected := quickSuggestedModel(models, suggest)
	out := make([]primitives.SelectOption, 0, len(models))
	for _, id := range models {
		out = append(out, primitives.SelectOption{Value: id, Label: id, Selected: id == selected})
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
