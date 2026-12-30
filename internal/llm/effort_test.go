package llm

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func TestTheLeastThinkingIsFoundOnceAndRemembered(t *testing.T) {
	yes := true
	for name, tc := range map[string]struct {
		provider spec.Provider
		as       string
		takes    string
		want     []string
	}{
		"an OpenAI model without none":  {spec.Provider{Compat: &spec.ProviderCompat{SupportsReasoningEffort: &yes}}, "custom", `"reasoning_effort":"low"`, []string{`"reasoning_effort":"none"`, `"reasoning_effort":"minimal"`, `"reasoning_effort":"low"`, `"reasoning_effort":"low"`}},
		"OpenRouter":                    {spec.Provider{}, "openrouter", `"reasoning":{"effort":"none"}`, []string{`"reasoning":{"effort":"none"}`, `"reasoning":{"effort":"none"}`}},
		"GLM":                           {spec.Provider{}, "zai", `"thinking":{"type":"disabled"}`, []string{`"thinking":{"type":"disabled"}`, `"thinking":{"type":"disabled"}`}},
		"a Claude that always thinks":   {spec.Provider{API: spec.DialectAnthropicMessages}, "anthropic", `"output_config":{"effort":"low"}`, []string{`"thinking":{"type":"disabled"}`, `"output_config":{"effort":"low"}`, `"output_config":{"effort":"low"}`}},
		"a server nobody knows":         {spec.Provider{}, "mine", `"model"`, []string{"", ""}},
		"a model that refuses them all": {spec.Provider{Compat: &spec.ProviderCompat{SupportsReasoningEffort: &yes}}, "strict", "nothing", []string{`"reasoning_effort":"none"`, `"reasoning_effort":"minimal"`, `"reasoning_effort":"low"`, "", ""}},
	} {
		t.Run(name, func(t *testing.T) {
			var asked []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				body, setting := string(raw), ""
				for _, want := range tc.want {
					if want != "" && strings.Contains(body, want) {
						setting = want
					}
				}
				asked = append(asked, setting)
				var request struct {
					MaxTokens int `json:"max_tokens"`
				}
				if err := json.Unmarshal(raw, &request); err != nil || request.MaxTokens < thinkRoom {
					t.Errorf("no room to think in %s", body)
				}
				reply := `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`
				if setting != "" && !strings.Contains(body, tc.takes) {
					w.WriteHeader(http.StatusBadRequest)
					reply = `{"error":{"message":"unsupported value for reasoning effort"}}`
				}
				if _, err := io.WriteString(w, reply); err != nil {
					t.Error(err)
				}
			}))
			defer srv.Close()
			t.Setenv("LEAST_KEY", "k")
			tc.provider.BaseURL, tc.provider.APIKeyEnv = srv.URL, "LEAST_KEY"
			providers := map[string]spec.Provider{tc.as: tc.provider}
			client := NewClient(spec.ModelConfig{Providers: providers}, KeyResolver{Providers: providers}, nil, nil)
			for range 2 {
				answer, err := client.Complete(t.Context(), ChatRequest{Provider: tc.as, Model: "m", MaxTokens: 300, ReasoningEffort: spec.LeastEffort, Messages: []Message{{Role: "user", Content: "hi"}}})
				if err != nil || answer.Content != "ok" {
					t.Fatalf("%+v, %v", answer, err)
				}
			}
			must.EqualSlices(t, asked, tc.want)
		})
	}
}

func TestAModelEntryRunsAtItsEffort(t *testing.T) {
	yes := true
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Model  string `json:"model"`
			Effort string `json:"reasoning_effort"`
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil || json.Unmarshal(raw, &request) != nil {
			t.Errorf("read %s: %v", raw, err)
		}
		if request.Model != "m" {
			t.Errorf("model sent as %q", request.Model)
		}
		asked = append(asked, request.Effort)
		if request.Effort == "max" || request.Effort == "xhigh" {
			w.WriteHeader(http.StatusBadRequest)
			if _, err := io.WriteString(w, `{"error":{"message":"unsupported reasoning_effort"}}`); err != nil {
				t.Error(err)
			}
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if _, err := io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	t.Setenv("EFFORT_KEY", "k")
	providers := map[string]spec.Provider{"stepped": {BaseURL: srv.URL, APIKeyEnv: "EFFORT_KEY", Compat: &spec.ProviderCompat{SupportsReasoningEffort: &yes}}}
	client := NewClient(spec.ModelConfig{Providers: providers}, KeyResolver{Providers: providers}, nil, nil)
	for _, entry := range []string{"m:max", "m:max", "m:low", "m:none"} {
		answer, err := client.Stream(t.Context(), ChatRequest{Provider: "stepped", Model: entry, ReasoningEffort: "medium", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
		if err != nil || answer.Content != "ok" {
			t.Fatalf("%s: %+v, %v", entry, answer, err)
		}
	}
	if want := []string{"max", "xhigh", "high", "high", "low", "none"}; !slices.Equal(asked, want) {
		t.Fatalf("asked at %q, want %q", asked, want)
	}
}
