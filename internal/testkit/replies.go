package testkit

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func TestPrefs() spec.ModelConfig {
	return spec.ModelConfig{
		Roles: map[spec.Role][]string{
			spec.Scout:       {"zai/glm-5.3-flash", "ollama-cloud/mimo-v2.6-flash", "opencode-go/mimo-v2.6-flash"},
			spec.Implementer: {"antigravity/gemini-4-carbon-medium", "zai/glm-5.4", "ollama-cloud/kimi-k2.7-code", "opencode-go/deepseek-v4.1-flash"},
			spec.Reviewer:    {"antigravity/gemini-4-hydrogen-low", "antigravity/gemini-4-carbon-medium", "zai/glm-5.4"},
			spec.Compactor:   {"zai/glm-5.3-flash", "zai/glm-5.4"},
			spec.Home:        {"zai/glm-5.3-flash", "zai/glm-5.4", "ollama-cloud/mimo-v2.6-flash", "opencode-go/mimo-v2.6-flash"},
		},
	}
}

func LLMStage(request map[string]any) string {
	names := map[string]bool{}
	tools, _ := request["tools"].([]any)
	enum := map[string]bool{}
	for _, item := range tools {
		tool, _ := item.(map[string]any)
		function, _ := tool["function"].(map[string]any)
		name, _ := function["name"].(string)
		names[name] = true
		if name == "submit_output" {
			params, _ := function["parameters"].(map[string]any)
			properties, _ := params["properties"].(map[string]any)
			outcome, _ := properties["outcome"].(map[string]any)
			values, _ := outcome["enum"].([]any)
			for _, value := range values {
				text, _ := value.(string)
				enum[text] = true
			}
		}
	}
	switch {
	case names["write"] && names["run_program"]:
		return "implement"
	case names["glob_files"] && enum["approve"]:
		return "review"
	case names["glob_files"]:
		return "discover"
	}
	return "discover"
}

func DefaultLLMMarkdown(stage string) string {
	switch stage {
	case "implement":
		return "## Changes\nEdited retry.go.\n\n## Checks\ngo test ./...\n"
	case "review":
		return "## Verdict\napprove\n\n## Findings\nNo actionable findings.\n"
	}
	return "## Findings\nSee retry.go:4 and retry.go:40.\n"
}

const DefaultLLMDiscoverValue = `{"paths":[{"path":"retry.go"}]}`

func DefaultLLMValue(stage string) string {
	if stage == string(spec.StageDiscover) {
		return DefaultLLMDiscoverValue
	}
	return ""
}

func DefaultLLMOutcome(stage string) string {
	switch stage {
	case "implement":
		return "done"
	case "review":
		return "approve"
	}
	return "advance"
}

func LLMSubmit(markdown, outcome string) string {
	return LLMSubmitValue(markdown, outcome, "")
}

func LLMSubmitValue(markdown, outcome, value string) string {
	submission := map[string]any{"markdown": markdown, "outcome": outcome}
	if value != "" {
		submission["value"] = json.RawMessage(value)
	}
	args, err := json.Marshal(submission)
	if err != nil {
		return `{"choices":[]}`
	}
	return LLMToolCall("call_submit", "submit_output", string(args))
}

func LLMToolCall(id, name, arguments string) string {
	return fmt.Sprintf(`{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[{"id":%q,"type":"function","function":{"name":%q,"arguments":%q}}]},"finish_reason":"tool_calls"}]}`, id, name, arguments)
}

func AgyHandoff(body, prompt string) string {
	if strings.Contains(prompt, "implement schema") {
		if strings.Contains(body, "## Changes") {
			return body
		}
		return "## Changes\n" + body + "\n\n## Checks\nnone\n\nOUTCOME: done"
	}
	if strings.Contains(body, "## Verdict") {
		return body
	}
	return "## Verdict\napprove\n\n## Findings\n" + body + "\n\nOUTCOME: approve"
}

type embeddingVector struct {
	Index     int       `json:"index"`
	Embedding []float32 `json:"embedding"`
}

type embeddingAnswer struct {
	Data []embeddingVector `json:"data"`
}

func EmbeddingServer(t testing.TB) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var asked struct {
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
			t.Error(err)
		}
		vectors := make([]embeddingVector, len(asked.Input))
		for i := range vectors {
			vectors[i] = embeddingVector{Index: i, Embedding: []float32{1, 0}}
		}
		if err := json.NewEncoder(w).Encode(embeddingAnswer{Data: vectors}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	return server
}
