package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports/portstest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

type judgeStatusError struct {
	status int
}

func (e judgeStatusError) Error() string { return fmt.Sprintf("http %d", e.status) }

func (e judgeStatusError) HTTPStatusCode() int { return e.status }

func judgeModels(refs ...ports.ModelRef) *portstest.Fake {
	f := portstest.New("", "")
	f.FindFn = func(provider, id string) (ports.ModelRef, bool) {
		return ports.ModelRef{Provider: provider, ID: id}, true
	}
	f.APIKeyFn = func(context.Context, string) (string, error) { return "key", nil }
	f.AvailableFn = func(context.Context) ([]ports.Model, error) {
		out := make([]ports.Model, 0, len(refs))
		for _, ref := range refs {
			out = append(out, ports.Model{Provider: ref.Provider, ID: ref.ID})
		}
		return out, nil
	}
	return f
}

func judgeOutput() pipeline.Output {
	return pipeline.Output{
		Stage:    pipeline.StageDesign,
		Outcome:  pipeline.OutcomeAdvance,
		Markdown: "## Decision\nUse approach B.\n",
	}
}

func TestJudgeAcceptsAStrictVerdict(t *testing.T) {
	models := judgeModels(ports.ModelRef{Provider: "zai", ID: "glm-5.3-flash"})
	var calls []ports.CompleteRequest
	models.CompleteFn = func(_ context.Context, req ports.CompleteRequest) (ports.CompleteResponse, error) {
		calls = append(calls, req)
		return textReply(`{"verdict":"revise","reason":"  cite the failing tests  "}`), nil
	}
	judge := NewJudge(modelconfig.Config{}, models, t.TempDir())
	verdict, reason, err := judge.Judge(context.Background(), "Refactor the scheduler", judgeOutput())
	if err != nil {
		t.Fatal(err)
	}
	if verdict != pipeline.VerdictRevise || reason != "cite the failing tests" {
		t.Fatalf("verdict = %q %q", verdict, reason)
	}
	if len(calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(calls))
	}
	req := calls[0]
	if req.Model != (ports.ModelRef{Provider: "zai", ID: "glm-5.3-flash"}) {
		t.Fatalf("model = %+v", req.Model)
	}
	if req.ResponseFormat == nil || req.ResponseFormat.Type != "json_schema" || !req.ResponseFormat.Strict || req.ResponseFormat.Name != judgeSchemaName {
		t.Fatalf("response format = %+v, want a strict json schema", req.ResponseFormat)
	}
	if len(req.Tools) != 0 || req.ToolChoice != nil {
		t.Fatalf("a schema-capable model must not need tools: %+v %+v", req.Tools, req.ToolChoice)
	}
	if req.SystemPrompt != JudgeSystemPrompt || !strings.Contains(req.SystemPrompt, "accept") || !strings.Contains(req.SystemPrompt, "halt") {
		t.Fatalf("system prompt = %q", req.SystemPrompt)
	}
	if len(req.Messages) != 1 || req.Messages[0].Role != "user" || req.Messages[0].Timestamp == 0 {
		t.Fatalf("messages = %+v", req.Messages)
	}
	for _, want := range []string{"Refactor the scheduler", "design", "advance", "Use approach B."} {
		if !strings.Contains(req.Messages[0].Content, want) {
			t.Fatalf("judge content = %q, want %q", req.Messages[0].Content, want)
		}
	}
	var schema map[string]any
	if err := json.Unmarshal(req.ResponseFormat.Schema, &schema); err != nil {
		t.Fatal(err)
	}
	if schema["additionalProperties"] != false {
		t.Fatalf("schema must reject unknown fields: %v", schema)
	}
}

func TestJudgeRepairsAnInvalidVerdict(t *testing.T) {
	models := judgeModels(ports.ModelRef{Provider: "zai", ID: "glm-5.3-flash"})
	replies := []string{
		`{"verdict":"maybe","reason":"unsure"}`,
		`{"verdict":"accept","reason":"fits the task"}`,
	}
	var calls []ports.CompleteRequest
	models.CompleteFn = func(_ context.Context, req ports.CompleteRequest) (ports.CompleteResponse, error) {
		calls = append(calls, req)
		return textReply(replies[len(calls)-1]), nil
	}
	judge := NewJudge(modelconfig.Config{}, models, t.TempDir())
	verdict, reason, err := judge.Judge(context.Background(), "Refactor the scheduler", judgeOutput())
	if err != nil {
		t.Fatal(err)
	}
	if verdict != pipeline.VerdictAccept || reason != "fits the task" {
		t.Fatalf("verdict = %q %q", verdict, reason)
	}
	if len(calls) != 2 {
		t.Fatalf("calls = %d, want 2", len(calls))
	}
	retry := calls[1].Messages
	if len(retry) != 3 || retry[1].Role != "assistant" || !strings.Contains(retry[1].Content, "maybe") || retry[2].Role != "user" || !strings.Contains(retry[2].Content, "was rejected") {
		t.Fatalf("repair messages = %+v", retry)
	}
}

func TestJudgeFallsBackToTheForcedToolCall(t *testing.T) {
	t.Run("typed status", func(t *testing.T) {
		models := judgeModels(ports.ModelRef{Provider: "zai", ID: "glm-5.3-flash"})
		var calls []ports.CompleteRequest
		models.CompleteFn = func(_ context.Context, req ports.CompleteRequest) (ports.CompleteResponse, error) {
			calls = append(calls, req)
			if len(calls) == 1 {
				return ports.CompleteResponse{}, judgeStatusError{status: 400}
			}
			return ports.CompleteResponse{StopReason: "tool_use", ToolCalls: []ports.ToolCall{{
				Name:      JudgeVerdictTool,
				Arguments: `{"verdict":"halt","reason":"no usable model"}`,
			}}}, nil
		}
		judge := NewJudge(modelconfig.Config{}, models, t.TempDir())
		verdict, reason, err := judge.Judge(context.Background(), "Refactor the scheduler", judgeOutput())
		if err != nil {
			t.Fatal(err)
		}
		if verdict != pipeline.VerdictHalt || reason != "no usable model" {
			t.Fatalf("verdict = %q %q", verdict, reason)
		}
		if len(calls) != 2 {
			t.Fatalf("calls = %d, want 2", len(calls))
		}
		fallback := calls[1]
		if fallback.ResponseFormat != nil {
			t.Fatalf("fallback must drop the response format: %+v", fallback.ResponseFormat)
		}
		if len(fallback.Tools) != 1 || fallback.Tools[0].Name != JudgeVerdictTool || len(fallback.Tools[0].Parameters) == 0 {
			t.Fatalf("fallback tools = %+v", fallback.Tools)
		}
		if fallback.ToolChoice == nil || fallback.ToolChoice.Type != "function" || fallback.ToolChoice.Name != JudgeVerdictTool {
			t.Fatalf("tool choice = %+v", fallback.ToolChoice)
		}
	})
	t.Run("error message", func(t *testing.T) {
		models := judgeModels(ports.ModelRef{Provider: "zai", ID: "glm-5.3-flash"})
		var calls []ports.CompleteRequest
		models.CompleteFn = func(_ context.Context, req ports.CompleteRequest) (ports.CompleteResponse, error) {
			calls = append(calls, req)
			if len(calls) == 1 {
				return ports.CompleteResponse{StopReason: "error", ErrorMessage: "400 unsupported response_format"}, nil
			}
			return ports.CompleteResponse{StopReason: "stop", Content: []ports.ContentBlock{{Type: "text", Text: `{"verdict":"accept","reason":"fits"}`}}}, nil
		}
		judge := NewJudge(modelconfig.Config{}, models, t.TempDir())
		verdict, _, err := judge.Judge(context.Background(), "Refactor the scheduler", judgeOutput())
		if err != nil {
			t.Fatal(err)
		}
		if verdict != pipeline.VerdictAccept || len(calls) != 2 {
			t.Fatalf("verdict = %q calls = %d", verdict, len(calls))
		}
	})
}

func TestJudgeWithoutAModelAccepts(t *testing.T) {
	t.Run("no candidates", func(t *testing.T) {
		models := judgeModels()
		models.CompleteFn = func(context.Context, ports.CompleteRequest) (ports.CompleteResponse, error) {
			t.Fatal("no model may be called")
			return ports.CompleteResponse{}, nil
		}
		judge := NewJudge(modelconfig.Config{}, models, t.TempDir())
		verdict, reason, err := judge.Judge(context.Background(), "Refactor the scheduler", judgeOutput())
		if err != nil || verdict != pipeline.VerdictAccept || reason != VerdictReasonUnavailable {
			t.Fatalf("verdict = %q %q %v", verdict, reason, err)
		}
	})
	t.Run("no api key", func(t *testing.T) {
		models := judgeModels(ports.ModelRef{Provider: "zai", ID: "glm-5.3-flash"})
		models.APIKeyFn = func(context.Context, string) (string, error) { return "", ErrNilContext }
		models.CompleteFn = func(context.Context, ports.CompleteRequest) (ports.CompleteResponse, error) {
			t.Fatal("an unavailable model may not be called")
			return ports.CompleteResponse{}, nil
		}
		judge := NewJudge(modelconfig.Config{}, models, t.TempDir())
		verdict, reason, err := judge.Judge(context.Background(), "Refactor the scheduler", judgeOutput())
		if err != nil || verdict != pipeline.VerdictAccept || reason != VerdictReasonUnavailable {
			t.Fatalf("verdict = %q %q %v", verdict, reason, err)
		}
	})
	t.Run("unsupported completion", func(t *testing.T) {
		models := judgeModels(ports.ModelRef{Provider: "zai", ID: "glm-5.3-flash"})
		models.CompleteFn = func(context.Context, ports.CompleteRequest) (ports.CompleteResponse, error) {
			return ports.CompleteResponse{}, errors.New("complete is not supported on this host")
		}
		judge := NewJudge(modelconfig.Config{}, models, t.TempDir())
		verdict, reason, err := judge.Judge(context.Background(), "Refactor the scheduler", judgeOutput())
		if err != nil || verdict != pipeline.VerdictAccept || reason != VerdictReasonUnavailable {
			t.Fatalf("verdict = %q %q %v", verdict, reason, err)
		}
	})
	t.Run("invalid after the repairs", func(t *testing.T) {
		models := judgeModels(ports.ModelRef{Provider: "zai", ID: "glm-5.3-flash"})
		calls := 0
		models.CompleteFn = func(context.Context, ports.CompleteRequest) (ports.CompleteResponse, error) {
			calls++
			return textReply(`{"verdict":"nope","reason":"x"}`), nil
		}
		judge := NewJudge(modelconfig.Config{}, models, t.TempDir())
		verdict, reason, err := judge.Judge(context.Background(), "Refactor the scheduler", judgeOutput())
		if err != nil || verdict != pipeline.VerdictAccept || reason != VerdictReasonUnavailable {
			t.Fatalf("verdict = %q %q %v", verdict, reason, err)
		}
		if calls != judgeRepairTurns+1 {
			t.Fatalf("calls = %d, want %d", calls, judgeRepairTurns+1)
		}
	})
}

func TestJudgeSkipsUnusableCandidates(t *testing.T) {
	models := judgeModels(
		ports.ModelRef{Provider: "antigravity", ID: "gemini-4"},
		ports.ModelRef{Provider: "zai", ID: "glm-5.4"},
		ports.ModelRef{Provider: "ollama-cloud", ID: "mimo-v2.6-flash"},
	)
	var calledRefs []ports.ModelRef
	models.CompleteFn = func(_ context.Context, req ports.CompleteRequest) (ports.CompleteResponse, error) {
		calledRefs = append(calledRefs, req.Model)
		return textReply(`{"verdict":"accept","reason":"fits"}`), nil
	}
	cfg := modelconfig.Config{ExcludeProviders: []string{"zai"}}
	judge := NewJudge(cfg, models, t.TempDir())
	if _, _, err := judge.Judge(context.Background(), "Refactor the scheduler", judgeOutput()); err != nil {
		t.Fatal(err)
	}
	if len(calledRefs) != 1 || calledRefs[0] != (ports.ModelRef{Provider: "ollama-cloud", ID: "mimo-v2.6-flash"}) {
		t.Fatalf("called models = %+v, want only the allowed open-weight model", calledRefs)
	}
}

func TestJudgeCandidatesSkipConfiguredGlobs(t *testing.T) {
	models := judgeModels(
		ports.ModelRef{Provider: "zai", ID: "glm-5.4"},
		ports.ModelRef{Provider: "ollama-cloud", ID: "kimi-k2.6"},
	)
	cfg := modelconfig.Config{Roles: map[role.Role][]string{
		role.Reviewer:  {"antigravity/*", "*/*"},
		role.Scout:     {"ollama-cloud/*"},
		role.Compactor: {"*/*"},
	}}
	keys := NewJudge(cfg, models, t.TempDir()).candidateKeys(context.Background())
	want := []string{"zai/glm-5.4", "ollama-cloud/kimi-k2.6"}
	if !slices.Equal(keys, want) {
		t.Fatalf("candidateKeys = %v, want %v", keys, want)
	}
	for _, key := range keys {
		if strings.Contains(key, "*") {
			t.Fatalf("candidate key %q is a pattern, not a model id", key)
		}
	}
}

func TestJudgeCheapestRankedModelFirst(t *testing.T) {
	snap := testSnapshot()
	snap.Prices = map[string]Price{
		"zai/strong": {In: 10, Out: 10},
		"zai/cheap":  {In: 1, Out: 1},
	}
	path := writeSnapshot(t, snap)
	models := judgeModels(
		ports.ModelRef{Provider: "zai", ID: "strong"},
		ports.ModelRef{Provider: "zai", ID: "cheap"},
	)
	var called []ports.ModelRef
	models.CompleteFn = func(_ context.Context, req ports.CompleteRequest) (ports.CompleteResponse, error) {
		called = append(called, req.Model)
		return textReply(`{"verdict":"accept","reason":"fits"}`), nil
	}
	cfg := modelconfig.Config{}
	cfg.Router = &modelconfig.Router{Enabled: true, DataPath: path}
	judge := NewJudge(cfg, models, t.TempDir())
	order := judge.ranked(context.Background(), "Refactor the scheduler", []string{"zai/strong", "zai/cheap"})
	if len(order) != 2 || order[0] != "zai/cheap" {
		t.Fatalf("order = %v, want the cheaper ranked model first", order)
	}
	if _, _, err := judge.Judge(context.Background(), "Refactor the scheduler", judgeOutput()); err != nil {
		t.Fatal(err)
	}
	if len(called) != 1 || called[0] != (ports.ModelRef{Provider: "zai", ID: "cheap"}) {
		t.Fatalf("called = %+v, want the cheapest model", called)
	}
}

func TestJudgeFallsThroughUnavailableCheapest(t *testing.T) {
	models := judgeModels(
		ports.ModelRef{Provider: "zai", ID: "glm-5.3-flash"},
		ports.ModelRef{Provider: "zai", ID: "glm-5.4"},
	)
	var called []ports.ModelRef
	models.CompleteFn = func(_ context.Context, req ports.CompleteRequest) (ports.CompleteResponse, error) {
		called = append(called, req.Model)
		return textReply(`{"verdict":"accept","reason":"fits"}`), nil
	}
	judge := NewJudge(modelconfig.Config{}, models, t.TempDir())
	judge.Available = func(_ context.Context, key string) bool { return key == "zai/glm-5.4" }
	if _, _, err := judge.Judge(context.Background(), "Refactor the scheduler", judgeOutput()); err != nil {
		t.Fatal(err)
	}
	if len(called) != 1 || called[0] != (ports.ModelRef{Provider: "zai", ID: "glm-5.4"}) {
		t.Fatalf("called = %+v", called)
	}
}

func TestJudgeSchemaIsAClosedVerdictSet(t *testing.T) {
	var schema struct {
		Required   []string `json:"required"`
		Properties struct {
			Verdict struct {
				Enum []string `json:"enum"`
			} `json:"verdict"`
			Reason struct {
				MaxLength int `json:"maxLength"`
			} `json:"reason"`
		} `json:"properties"`
	}
	if err := json.Unmarshal([]byte(judgeSchema), &schema); err != nil {
		t.Fatal(err)
	}
	want := []string{"accept", "halt", "recover", "revise"}
	slices.Sort(schema.Properties.Verdict.Enum)
	if !slices.Equal(schema.Properties.Verdict.Enum, want) {
		t.Fatalf("verdict enum = %v, want %v", schema.Properties.Verdict.Enum, want)
	}
	for _, verdict := range want {
		if _, err := pipeline.ParseVerdict(verdict); err != nil {
			t.Fatalf("pipeline does not know %q: %v", verdict, err)
		}
	}
	if !slices.Equal(schema.Required, []string{"verdict", "reason"}) {
		t.Fatalf("required = %v", schema.Required)
	}
	if schema.Properties.Reason.MaxLength != JudgeReasonMaxRunes {
		t.Fatalf("reason maxLength = %d", schema.Properties.Reason.MaxLength)
	}
}

func TestParseVerdictReplyRejectsLooseReplies(t *testing.T) {
	long := strings.Repeat("x", JudgeReasonMaxRunes+1)
	for _, tc := range []struct {
		name string
		body string
	}{
		{"no object", "accept"},
		{"unknown field", `{"verdict":"accept","reason":"ok","extra":1}`},
		{"unknown verdict", `{"verdict":"approve","reason":"ok"}`},
		{"empty reason", `{"verdict":"accept","reason":"   "}`},
		{"long reason", fmt.Sprintf(`{"verdict":"accept","reason":%q}`, long)},
		{"not json", `{"verdict":`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := parseVerdictReply(tc.body); err == nil {
				t.Fatalf("parseVerdictReply(%q) accepted a loose reply", tc.body)
			}
		})
	}
	if verdict, reason, err := parseVerdictReply(`{"verdict":" Recover ","reason":" wrong premise "}`); err != nil || verdict != pipeline.VerdictRecover || reason != "wrong premise" {
		t.Fatalf("verdict = %q %q %v", verdict, reason, err)
	}
}
