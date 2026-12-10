package endmintest

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/router"
)

var livebenchCategories = []string{"reasoning", "coding", "long_agentic", "browser", "data_analysis", "research", "design"}

func Must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func Git(t testing.TB, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func LabelsFrom(options []string) []string {
	out := make([]string, 0, len(options))
	for _, option := range options {
		out = append(out, strings.SplitN(option, " — ", 2)[0])
	}
	return out
}

func TestPrefs() modelconfig.Config {
	return modelconfig.Config{
		Roles: map[role.Role][]string{
			role.Scout:       {"zai/glm-5.3-flash", "ollama-cloud/mimo-v2.6-flash", "opencode-go/mimo-v2.6-flash"},
			role.Implementer: {"antigravity/gemini-4-carbon-medium", "zai/glm-5.4", "ollama-cloud/kimi-k2.7-code", "opencode-go/deepseek-v4.1-flash"},
			role.Reviewer:    {"antigravity/gemini-4-hydrogen-low", "antigravity/gemini-4-carbon-medium", "zai/glm-5.4"},
			role.Compactor:   {"zai/glm-5.3-flash", "zai/glm-5.4"},
		},
		Preferences: []string{"zai/glm-5.3-flash", "zai/glm-5.4", "ollama-cloud/mimo-v2.6-flash", "opencode-go/mimo-v2.6-flash"},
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
	case names["write"] && names["bash"]:
		return "implement"
	case names["scout_files"] && enum["approve"]:
		return "review"
	case names["scout_files"]:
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
	return "## Findings\nSee retry.go:4 and retry.go:40.\n\n## Paths\nretry.go\n"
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
	args, err := json.Marshal(map[string]string{"markdown": markdown, "outcome": outcome})
	if err != nil {
		return `{"choices":[]}`
	}
	return LLMToolCall("call_submit", "submit_output", string(args))
}

func LLMToolCall(id, name, arguments string) string {
	return fmt.Sprintf(`{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[{"id":%q,"type":"function","function":{"name":%q,"arguments":%q}}]},"finish_reason":"tool_calls"}]}`, id, name, arguments)
}

func WriteSnapshot(t testing.TB, path string, snap router.Snapshot) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func Uniform(v float64) map[string]float64 {
	out := make(map[string]float64, len(livebenchCategories))
	for _, category := range livebenchCategories {
		out[category] = v
	}
	return out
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
