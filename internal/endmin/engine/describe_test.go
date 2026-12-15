package engine_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

type schema struct {
	Type                 string            `json:"type"`
	Required             []string          `json:"required"`
	Properties           map[string]schema `json:"properties"`
	AdditionalProperties *bool             `json:"additionalProperties"`
	Enum                 []string          `json:"enum"`
	Description          string            `json:"description"`
	MinLength            *int              `json:"minLength"`
	MaxLength            *int              `json:"maxLength"`
	Pattern              string            `json:"pattern"`
	MinItems             *int              `json:"minItems"`
	MaxItems             *int              `json:"maxItems"`
	Items                *schema           `json:"items"`
}

func parseSchema(t *testing.T, raw json.RawMessage) schema {
	t.Helper()
	var s schema
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("invalid schema %s: %v", raw, err)
	}
	return s
}

func TestDescribeTools(t *testing.T) {
	desc := engine.New(newEnv(t).fake, nil, nil, engine.Config{}).Describe()
	want := []string{"workflow_start", "workflow_control", "workflow_handoff", "discover_worker", "implement_worker", "refine_worker", "workflow_read", "workflow_ls", "workflow_grep", "workflow_knowledge_search", "workflow_check", "workflow_evidence", "get_symbols", "code_symbols", "code_definition", "code_callers", "code_callees", "code_impact"}
	var names []string
	byName := map[string]engine.ToolSpec{}
	for _, tool := range desc.Tools {
		names = append(names, tool.Name)
		byName[tool.Name] = tool
	}
	if !slices.Equal(names, want) {
		t.Fatalf("tools = %q, want %q", names, want)
	}
	if byName["workflow_start"].Label != workflow.ToolWorkflowStartLabel || byName["workflow_start"].Description != workflow.ToolWorkflowStartDesc {
		t.Fatalf("workflow_start = %+v", byName["workflow_start"])
	}
	if byName["workflow_control"].Label != workflow.ToolWorkflowControlLabel || byName["workflow_control"].Description != workflow.ToolWorkflowControlDesc {
		t.Fatalf("workflow_control = %+v", byName["workflow_control"])
	}
	if byName["workflow_handoff"].Label != workflow.ToolWorkflowHandoffLabel || byName["workflow_handoff"].Description != workflow.ToolWorkflowHandoffDesc {
		t.Fatalf("workflow_handoff = %+v", byName["workflow_handoff"])
	}
	for _, name := range []string{"workflow_control", "workflow_handoff", "implement_worker", "refine_worker", "workflow_read", "workflow_ls", "workflow_grep", "workflow_knowledge_search", "workflow_check", "workflow_evidence", "get_symbols", "code_symbols", "code_definition", "code_callers", "code_callees", "code_impact"} {
		active := byName[name].DefaultActive
		if active == nil || *active {
			t.Fatalf("%s defaultActive = %v, want false", name, active)
		}
	}
	for _, name := range []string{"workflow_start", "discover_worker"} {
		if byName[name].DefaultActive != nil {
			t.Fatalf("%s defaultActive = %v, want unset", name, byName[name].DefaultActive)
		}
	}
	if len(byName["workflow_start"].PromptGuidelines) != 0 || byName["workflow_start"].PromptSnippet != "" || byName["workflow_start"].ExecutionMode != "" {
		t.Fatalf("workflow_start metadata = %+v", byName["workflow_start"])
	}
	discover := byName["discover_worker"]
	if discover.Label != worker.ToolDiscoverWorkerLabel || discover.Description != worker.DiscoverWorkerDescription(modelconfig.Config{}) || discover.PromptSnippet != worker.ToolDiscoverWorkerSnippet || discover.ExecutionMode != "sequential" {
		t.Fatalf("discover_worker = %+v", discover)
	}
	if !slices.Equal(discover.PromptGuidelines, []string{worker.ToolDiscoverWorkerGuidelines, worker.ToolDiscoverWorkerGuideline2}) {
		t.Fatalf("discover_worker guidelines = %q", discover.PromptGuidelines)
	}
	impl := byName["implement_worker"]
	if impl.Label != worker.ToolImplementWorkerLabel || impl.Description != worker.ToolImplementWorkerDescription || impl.PromptSnippet != worker.ToolImplementWorkerSnippet || impl.ExecutionMode != "" || len(impl.PromptGuidelines) != 0 {
		t.Fatalf("implement_worker = %+v", impl)
	}
}

func TestDescribeSchemas(t *testing.T) {
	desc := engine.New(newEnv(t).fake, nil, nil, engine.Config{}).Describe()
	schemas := map[string]schema{}
	for _, tool := range desc.Tools {
		schemas[tool.Name] = parseSchema(t, tool.Parameters)
	}

	start := schemas["workflow_start"]
	if start.Type != "object" || !slices.Equal(start.Required, []string{"task"}) || start.AdditionalProperties != nil || len(start.Properties) != 3 {
		t.Fatalf("workflow_start = %+v", start)
	}
	if task := start.Properties["task"]; task.Type != "string" || task.MinLength == nil || *task.MinLength != 1 || task.MaxLength == nil || *task.MaxLength != workflow.HandoffBytes || task.Description != "" {
		t.Fatalf("workflow_start.task = %+v", task)
	}
	if stage := start.Properties["stage"]; stage.Type != "string" || !slices.Equal(stage.Enum, workflow.StageNames) || stage.Description != "Entry stage; defaults to research. Use execute for small, concrete changes when context holds the plan." {
		t.Fatalf("workflow_start.stage = %+v", stage)
	}
	if context := start.Properties["context"]; context.Type != "string" || context.MaxLength == nil || *context.MaxLength != workflow.HandoffBytes || context.MinLength != nil || context.Description != "Required after research: findings, decisions, or plan the entry stage builds on." {
		t.Fatalf("workflow_start.context = %+v", context)
	}

	control := schemas["workflow_control"]
	if !slices.Equal(control.Required, []string{"action"}) || len(control.Properties) != 3 {
		t.Fatalf("workflow_control = %+v", control)
	}
	if action := control.Properties["action"]; !slices.Equal(action.Enum, []string{"jump", "pause", "resume", "stop"}) || action.Description != "" {
		t.Fatalf("workflow_control.action = %+v", action)
	}
	if stage := control.Properties["stage"]; !slices.Equal(stage.Enum, workflow.StageNames) || stage.Description != "Target stage for jump." {
		t.Fatalf("workflow_control.stage = %+v", stage)
	}
	if brief := control.Properties["brief"]; brief.Type != "string" || *brief.MaxLength != workflow.HandoffBytes || brief.Description != "For jump: when skipping ahead, everything the target stage relies on; when going back, what to change or redo." {
		t.Fatalf("workflow_control.brief = %+v", brief)
	}

	handoff := schemas["workflow_handoff"]
	if !slices.Equal(handoff.Required, []string{"markdown", "outcome"}) || len(handoff.Properties) != 2 {
		t.Fatalf("workflow_handoff = %+v", handoff)
	}
	if markdown := handoff.Properties["markdown"]; *markdown.MinLength != 1 || markdown.MaxLength != nil {
		t.Fatalf("workflow_handoff.markdown = %+v", markdown)
	}
	if outcome := handoff.Properties["outcome"]; !slices.Equal(outcome.Enum, []string{"advance", "fast", "done", "blocked"}) || outcome.Description != "advance: continue to the next stage. fast: Research only: the change is small and concrete; skip Design and Plan and go straight to Execute. Include a ## Plan with files, exact changes and checks. done: the run is complete (Research for audit-only tasks, or Execute after review). blocked: the approach cannot work; record the evidence so a recovery pass can find another safe approach." {
		t.Fatalf("workflow_handoff.outcome = %+v", outcome)
	}

	discover := schemas["discover_worker"]
	if discover.Type != "object" || !slices.Equal(discover.Required, []string{"prompt"}) || discover.AdditionalProperties == nil || *discover.AdditionalProperties || len(discover.Properties) != 5 {
		t.Fatalf("discover_worker = %+v", discover)
	}
	if prompt := discover.Properties["prompt"]; *prompt.MinLength != 1 || *prompt.MaxLength != 8000 || prompt.Description != worker.ParamDiscoverPromptDesc {
		t.Fatalf("discover_worker.prompt = %+v", prompt)
	}
	if model := discover.Properties["model"]; model.Type != "string" || model.Enum != nil || model.MinLength == nil || *model.MinLength != 1 || model.MaxLength == nil || *model.MaxLength != 200 || model.Description != worker.DiscoverModelParamDesc(modelconfig.Config{}) {
		t.Fatalf("discover_worker.model = %+v", model)
	}
	if stage := discover.Properties["stage"]; !slices.Equal(stage.Enum, []string{"discover", "review"}) || stage.Description != worker.ParamDiscoverStageDesc {
		t.Fatalf("discover_worker.stage = %+v", stage)
	}
	if runID := discover.Properties["runId"]; runID.Type != "string" || runID.Pattern != "^run-[A-Za-z0-9]{6}$" || runID.Description != worker.ParamDiscoverRunIDDesc {
		t.Fatalf("discover_worker.runId = %+v", runID)
	}
	paths := discover.Properties["reviewPaths"]
	if paths.Type != "array" || paths.Items == nil || *paths.Items.MinLength != 1 || *paths.Items.MaxLength != 240 || *paths.MinItems != 1 || *paths.MaxItems != 16 || paths.Description != worker.ParamDiscoverReviewPathsDesc {
		t.Fatalf("discover_worker.reviewPaths = %+v", paths)
	}

	impl := schemas["implement_worker"]
	if !slices.Equal(impl.Required, []string{"prompt"}) || impl.AdditionalProperties != nil || len(impl.Properties) != 2 {
		t.Fatalf("implement_worker = %+v", impl)
	}
	if prompt := impl.Properties["prompt"]; *prompt.MinLength != 1 || *prompt.MaxLength != 16384 || prompt.Description != worker.ParamImplementPromptDesc {
		t.Fatalf("implement_worker.prompt = %+v", prompt)
	}
	if runID := impl.Properties["runId"]; runID.Pattern != "^run-[A-Za-z0-9]{6}$" || runID.Description != worker.ParamImplementRunIDDesc {
		t.Fatalf("implement_worker.runId = %+v", runID)
	}
}

func TestDescribeSchemasMatchTypeBoxShape(t *testing.T) {
	desc := engine.New(newEnv(t).fake, nil, nil, engine.Config{}).Describe()
	want := map[string]string{
		"workflow_start":   `{"type":"object","required":["task"],"properties":{"task":{"type":"string","minLength":1,"maxLength":16384},"stage":{"type":"string","enum":["research","design","plan","execute"],"description":"Entry stage; defaults to research. Use execute for small, concrete changes when context holds the plan."},"context":{"type":"string","maxLength":16384,"description":"Required after research: findings, decisions, or plan the entry stage builds on."}}}`,
		"workflow_control": `{"type":"object","required":["action"],"properties":{"action":{"type":"string","enum":["jump","pause","resume","stop"]},"stage":{"type":"string","enum":["research","design","plan","execute"],"description":"Target stage for jump."},"brief":{"type":"string","maxLength":16384,"description":"For jump: when skipping ahead, everything the target stage relies on; when going back, what to change or redo."}}}`,
		"workflow_handoff": `{"type":"object","required":["markdown","outcome"],"properties":{"markdown":{"type":"string","minLength":1},"outcome":{"type":"string","enum":["advance","fast","done","blocked"],"description":"advance: continue to the next stage. fast: Research only: the change is small and concrete; skip Design and Plan and go straight to Execute. Include a ## Plan with files, exact changes and checks. done: the run is complete (Research for audit-only tasks, or Execute after review). blocked: the approach cannot work; record the evidence so a recovery pass can find another safe approach."}}}`,
		"implement_worker": `{"type":"object","required":["prompt"],"properties":{"prompt":{"type":"string","minLength":1,"maxLength":16384,"description":"Focused instructions for this pass: name the single plan step or targeted fix to implement and its scope. Do not bundle all plan tasks or several unrelated steps into one prompt."},"runId":{"type":"string","pattern":"^run-[A-Za-z0-9]{6}$","description":"Filled in automatically in the Execute stage."}}}`,
		"refine_worker":    `{"type":"object","properties":{"focus":{"type":"string","maxLength":4000,"description":"Optional: files or concerns the refinement pass should focus on."},"runId":{"type":"string","pattern":"^run-[A-Za-z0-9]{6}$","description":"Filled in automatically in the Execute stage."}}}`,
	}
	for _, tool := range desc.Tools {
		if want[tool.Name] == "" {
			continue
		}
		if string(tool.Parameters) != want[tool.Name] {
			t.Fatalf("%s schema = %s\nwant %s", tool.Name, tool.Parameters, want[tool.Name])
		}
	}
	for _, tool := range desc.Tools {
		if tool.Name != "discover_worker" {
			continue
		}
		var generic map[string]any
		if err := json.Unmarshal(tool.Parameters, &generic); err != nil {
			t.Fatal(err)
		}
		props := generic["properties"].(map[string]any)
		if len(props) != 5 || generic["additionalProperties"] != false {
			t.Fatalf("discover_worker schema = %s", tool.Parameters)
		}
	}
}

func TestDescribeWithoutEngine(t *testing.T) {
	raw, err := json.Marshal(engine.Describe(modelconfig.Config{}))
	must(t, err)
	withEngine, err := json.Marshal(engine.New(newEnv(t).fake, nil, nil, engine.Config{}).Describe())
	must(t, err)
	if string(raw) != string(withEngine) {
		t.Fatalf("Describe() = %s, want the engine description %s", raw, withEngine)
	}
	var desc engine.Description
	must(t, json.Unmarshal(raw, &desc))
	if len(desc.Tools) != 18 || len(desc.Commands) != 7 {
		t.Fatalf("Describe() listed %d tools and %d commands", len(desc.Tools), len(desc.Commands))
	}
}

func TestDescribeCommands(t *testing.T) {
	desc := engine.New(newEnv(t).fake, nil, nil, engine.Config{}).Describe()
	want := []struct {
		Name        string
		Description string
	}{
		{"workflow", "Start a durable workflow in a fresh Research session"},
		{"workflow-begin", "Start a pending stage with the inherited primary model"},
		{"workflow-next", "Apply the saved stage outcome now (used automatically between stages)"},
		{"workflow-pause", "Stop the autonomous workflow after the current stage"},
		{"workflow-continue", "Resume the autonomous workflow after a pause or escalation"},
		{"workflow-override", "Give the autonomous workflow an instruction that applies now and to every later stage"},
		{"workflow-workers", "Browse subagent activity logs (scout, implementer, reviewer)"},
	}
	if len(desc.Commands) != len(want) {
		t.Fatalf("commands = %+v", desc.Commands)
	}
	for i, cmd := range desc.Commands {
		if cmd.Name != want[i].Name || cmd.Description != want[i].Description {
			t.Fatalf("command[%d] = %+v, want %+v", i, cmd, want[i])
		}
	}
	raw, err := json.Marshal(desc)
	must(t, err)
	var round map[string]any
	must(t, json.Unmarshal(raw, &round))
	if len(round["tools"].([]any)) != 18 || len(round["commands"].([]any)) != 7 {
		t.Fatalf("json = %s", raw)
	}
}

func encodeDescription(t *testing.T, desc engine.Description) []byte {
	t.Helper()
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	must(t, encoder.Encode(desc))
	return buf.Bytes()
}

func TestDescribeDefaultGolden(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("testdata", "describe-default.json"))
	must(t, err)
	cases := map[string]engine.Description{
		"package func with a zero config": engine.Describe(modelconfig.Config{}),
		"engine with a zero config":       engine.New(newEnv(t).fake, nil, nil, engine.Config{}).Describe(),
	}
	for name, desc := range cases {
		if got := encodeDescription(t, desc); !bytes.Equal(got, want) {
			t.Fatalf("%s: describe = %s\nwant the golden file testdata/describe-default.json", name, got)
		}
	}
}

func TestDescribeFollowsModelConfig(t *testing.T) {
	cfg := modelconfig.Config{Roles: map[role.Role][]string{
		role.Scout:    {"zai/custom-flash", "p/second"},
		role.Reviewer: {"antigravity/gemini-x", "prov/custom-reviewer"},
	}}
	must(t, cfg.Validate())

	e := newEnv(t)
	desc := engine.New(e.fake, nil, nil, engine.Config{Models: e.withLLM(cfg)}).Describe()
	if got, want := encodeDescription(t, desc), encodeDescription(t, engine.Describe(cfg)); !bytes.Equal(got, want) {
		t.Fatalf("engine describe = %s\nwant %s", got, want)
	}
	var discover engine.ToolSpec
	for _, tool := range desc.Tools {
		if tool.Name == "discover_worker" {
			discover = tool
		}
	}
	want := "Read-only worker. Models come from the configured worker providers and what the agy CLI lists. Exploration and questions about committed source go to the fast quota-checked scout (zai/custom-flash first, then the other preferred scouts). Reviews (staged, or with reviewPaths, or an explicit Antigravity model) go to the best-value listed review model, chosen by the decider when one is configured, else the first listed review preference (Antigravity gemini-x; reviewer prov/custom-reviewer); the picker can offer the other listed review models for a scoped tracked diff."
	if discover.Description != want {
		t.Fatalf("discover_worker description = %q\nwant %q", discover.Description, want)
	}
	model := parseSchema(t, discover.Parameters).Properties["model"]
	want = "Optional. A model the worker inventory or the agy CLI lists, as provider/id or a bare agy id; an unlisted model is rejected. Omit for automatic selection by quota and preference. Discovery takes a worker model (preferred: zai/custom-flash or p/second). Review takes an Antigravity model or a worker reviewer; without a model the decider picks the best-value listed review model when one is configured, else the first listed review preference (Antigravity gemini-x; reviewer prov/custom-reviewer). An explicit Antigravity model or preferred reviewer makes a standalone call a review."
	if model.Description != want || model.Enum != nil {
		t.Fatalf("discover_worker.model = %+v\nwant description %q", model, want)
	}

	plain := modelconfig.Config{}
	if got := engine.Describe(plain); !bytes.Equal(encodeDescription(t, got), encodeDescription(t, engine.Describe(modelconfig.Config{}))) {
		t.Fatalf("a config without preferences describes the inventory-driven defaults")
	}
}
