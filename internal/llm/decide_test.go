package llm_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// staticKeys gives every provider the same key.
type staticKeys string

func (k staticKeys) APIKey(context.Context, string) (string, error) { return string(k), nil }

func TestADecisionModelIsAskedAtItsOwnEndpoint(t *testing.T) {
	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/systemone" || r.Header.Get("Authorization") != "Bearer key" {
			t.Errorf("asked at %s with %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &got); err != nil {
			t.Error(err)
		}
		io.WriteString(w, `{"model":"clef","answers":{"pick":{"type":"choice","choice":"ops","probabilities":{"coding":0.1,"ops":0.9},"confidence":0.6},"secret":{"type":"noul","noul":0.04}},"usage":{"input_tokens":10,"output_tokens":2}}`)
	}))
	defer server.Close()
	client := llm.NewClient(spec.ModelConfig{Providers: map[string]spec.Provider{"o": {BaseURL: server.URL + "/v1"}}}, staticKeys("key"), nil, nil)
	answers, err := client.Decide(t.Context(), llm.DecideRequest{Provider: "o", Model: "clef", State: "the text", Questions: []llm.DecideQuestion{
		{Name: "pick", Type: llm.DecideChoice, Instructions: "which?", Options: [][2]string{{"coding", "code"}, {"ops", "systems"}}},
		{Name: "secret", Type: llm.DecideYesNo, Instructions: "secret?", Yes: "a key", No: "no key"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if answers[0].Choice != "ops" || answers[0].Probabilities["ops"] != 0.9 || answers[1].Yes != 0.04 {
		t.Fatalf("answers = %+v", answers)
	}
	questions, _ := got["questions"].(map[string]any)
	pick, _ := questions["pick"].(map[string]any)
	secret, _ := questions["secret"].(map[string]any)
	if got["model"] != "clef" || got["state"] != "the text" || pick["type"] != "choice" || secret["type"] != "noul" {
		t.Fatalf("sent %v", got)
	}
	if criteria, _ := secret["criteria"].(map[string]any); criteria["true"] != "a key" || criteria["false"] != "no key" {
		t.Fatalf("yes or no criteria = %v", secret["criteria"])
	}
	if criteria, _ := pick["criteria"].(map[string]any); criteria["ops"] != "systems" || len(criteria) != 2 {
		t.Fatalf("choice criteria = %v", pick["criteria"])
	}
}

func TestDecisionModelsAreForTheClassifierOnly(t *testing.T) {
	for key, want := range map[string]bool{"ollama-cloud/clef": true, "ollama/clef:cloud": true, "ollama/clef-flash:9b": true, "ollama-cloud/deepseek-v4.1-flash": false, "cloudflare/@cf/cloudflare/clef-2": true, "cloudflare/@cf/meta/llama-3.3-70b": false} {
		if llm.IsDecisionModel(key) != want {
			t.Errorf("IsDecisionModel(%q) = %v", key, !want)
		}
	}
	if err := (spec.ModelConfig{Roles: map[spec.Role][]string{spec.Classifier: {"ollama-cloud/clef"}}}).Validate(); err != nil {
		t.Fatalf("a decision model as the classifier: %v", err)
	}
	err := (spec.ModelConfig{Roles: map[spec.Role][]string{spec.Implementer: {"ollama-cloud/clef"}}}).Validate()
	if err == nil || !strings.Contains(err.Error(), "decision model") {
		t.Fatalf("a decision model as the implementer: %v", err)
	}
}
