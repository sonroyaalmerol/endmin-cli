package endmin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestExecuteAndCommandDispatch(t *testing.T) {
	e := newEnv(t)
	_, err := e.engine.Execute(e.ctx, "unknown_tool", "call", nil, nil)
	expectError(t, err, `unknown tool "unknown_tool"`)
	err = e.engine.RunCommand(e.ctx, "unknown-command", "")
	expectError(t, err, `unknown command "unknown-command"`)

	_, err = e.execute("implement_worker", `{"prompt":"do it"}`)
	expectError(t, err, endmin.ErrImplementerStage)
	_, err = e.execute("discover_worker", `{"prompt":"Review","stage":"review"}`)
	expectError(t, err, endmin.ErrDiscoverRunID)
	_, err = e.execute("workflow_start", `{"task":5}`)
	if err == nil {
		t.Fatal("invalid parameters must fail")
	}

	must(t, e.engine.RunCommand(e.ctx, "workflow-workers", ""))
	e.expectNotify("info", "No worker activity logs yet.")

	var updates []string
	res, err := e.engine.Execute(e.ctx, "discover_worker", "watch", json.RawMessage(`{"prompt":"Audit","model":"gemini-4-hydrogen-low"}`), func(text string) { updates = append(updates, text) })
	must(t, err)
	if res.IsError || res.Text == "" || len(updates) == 0 || res.Terminate {
		t.Fatalf("discover_worker = %+v updates = %q", res, updates)
	}
	if res.Details["model"] != "gemini-4-hydrogen-low" || res.Details["exitCode"] != 0 {
		t.Fatalf("details = %+v", res.Details)
	}
	must(t, e.engine.RunCommand(e.ctx, "workflow-workers", ""))
	if len(e.fake.Editors) != 1 {
		t.Fatalf("workflow-workers must open the log: %+v", e.fake.Editors)
	}
}

func TestFacadeBuildsEngine(t *testing.T) {
	host := testkit.NewFakePorts(t.TempDir(), t.TempDir())
	var _ endmin.Host = host
	var runner endmin.Runner = endmin.ExecRunner{}
	var doer endmin.Doer = endmin.DefaultDoer()
	var _ endmin.ModelConfig
	var _ endmin.Block
	var _ endmin.MCPHandler
	eng := endmin.New(host, runner, doer, endmin.Config{AgentDir: host.AgentDir()})
	if eng == nil {
		t.Fatal("engine is nil")
	}
	desc := eng.Describe()
	if len(desc.Tools) == 0 || len(desc.Commands) == 0 {
		t.Fatalf("description tools=%d commands=%d", len(desc.Tools), len(desc.Commands))
	}
	if endmin.ToolWorkflowStart != "workflow_start" || endmin.ToolDiscoverWorkerName != "discover_worker" {
		t.Fatalf("unexpected constants %q %q", endmin.ToolWorkflowStart, endmin.ToolDiscoverWorkerName)
	}
}

func guidanceAllowed(t *testing.T, reason string) []string {
	t.Helper()
	const head, tail = " use: ", ". Next: "
	start := strings.Index(reason, head)
	end := strings.Index(reason, tail)
	if start < 0 || end < 0 || end <= start {
		t.Fatalf("reason %q lacks an allowed list and a next step", reason)
	}
	return strings.Split(reason[start+len(head):end], ", ")
}

func expectGuided(t *testing.T, blk *workflow.Block, next string, active []string) {
	t.Helper()
	if blk == nil || !blk.Block {
		t.Fatal("want a block")
	}
	reason := blk.Reason
	if !strings.Contains(reason, ". In ") {
		t.Fatalf("reason %q does not name the stage", reason)
	}
	allowed := guidanceAllowed(t, reason)
	if len(allowed) == 0 || allowed[0] == "" {
		t.Fatalf("reason %q lists no allowed tools", reason)
	}
	for _, name := range allowed {
		if !contains(active, name) {
			t.Fatalf("reason %q lists the inactive tool %q; active are %v", reason, name, active)
		}
	}
	if !strings.Contains(reason, "Next: "+next) {
		t.Fatalf("reason %q does not point to %q", reason, next)
	}
}

func expectGuidance(t *testing.T, blk *workflow.Block, prefix, next string, active []string) {
	t.Helper()
	if blk == nil || !blk.Block {
		t.Fatalf("want a block starting with %q", prefix)
	}
	reason := blk.Reason
	if !strings.HasPrefix(reason, prefix) {
		t.Fatalf("reason %q does not start with %q", reason, prefix)
	}
	if !strings.HasPrefix(reason, prefix+". In ") {
		t.Fatalf("reason %q does not name the stage after the sentinel", reason)
	}
	allowed := guidanceAllowed(t, reason)
	if len(allowed) == 0 || allowed[0] == "" {
		t.Fatalf("reason %q lists no allowed tools", reason)
	}
	for _, name := range allowed {
		if !contains(active, name) {
			t.Fatalf("reason %q lists the inactive tool %q; active are %v", reason, name, active)
		}
	}
	if !strings.Contains(reason, "Next: "+next) {
		t.Fatalf("reason %q does not point to %q", reason, next)
	}
}

func contains(list []string, want string) bool {
	return slices.Contains(list, want)
}

func TestGuidanceRefusalsNameActiveTools(t *testing.T) {
	e := newEnv(t)
	e.startResearch(startPrompt)
	call := func(tool string, input map[string]any) *workflow.Block {
		t.Helper()
		blk, mutated := e.engine.OnToolCall(e.ctx, endmin.ToolCallEvent{ToolName: tool, Input: input})
		if mutated != nil {
			t.Fatalf("%s %v rewrote its input", tool, input)
		}
		return blk
	}

	expectGuidance(t, call("read", map[string]any{"path": "retry.go"}), workflow.ErrReadResearchBlocked, workflow.NextDiscover, e.activeTools())
	expectGuidance(t, call("ls", map[string]any{}), workflow.ErrListResearchBlocked, workflow.NextDiscover, e.activeTools())
	expectGuidance(t, call("grep", map[string]any{"path": e.project}), workflow.ErrListResearchBlocked, workflow.NextDiscover, e.activeTools())
	expectGuidance(t, call("bash", map[string]any{"command": "ls"}), workflow.ErrPreExecuteToolBlocked, workflow.NextExecuteWrites, e.activeTools())
	expectGuidance(t, call("write", map[string]any{"path": "new.go", "content": "x"}), workflow.ErrPreExecuteToolBlocked, workflow.NextExecuteWrites, e.activeTools())

	e.advanceTo(workflow.StageDesign)
	expectGuidance(t, call("read", map[string]any{"path": ".git/config"}), workflow.ErrReadStageBlocked, workflow.NextResearchHandoff, e.activeTools())
	expectGuided(t, call("ls", map[string]any{"path": ".git"}), workflow.NextResearchHandoff, e.activeTools())
	expectGuidance(t, call("bash", map[string]any{"command": "ls"}), workflow.ErrPreExecuteToolBlocked, workflow.NextExecuteWrites, e.activeTools())

	e.advanceTo(workflow.StagePlan)
	expectGuided(t, call("glob_files", map[string]any{"path": e.store.Workspace()}), workflow.NextResearchHandoff, e.activeTools())
}

func TestGuidanceMissingWorkspaceFile(t *testing.T) {
	e := newEnv(t)
	e.startResearch(startPrompt)
	blk, _ := e.engine.OnToolCall(e.ctx, endmin.ToolCallEvent{ToolName: "read", Input: map[string]any{"path": "missing.go"}})
	if blk == nil || !blk.Block {
		t.Fatal("want a block for a missing workspace file")
	}
	want := "No such file in the workspace: missing.go. Use discover_worker to locate files."
	if blk.Reason != want {
		t.Fatalf("missing workspace read = %q, want %q", blk.Reason, want)
	}
	missing := "also-missing.go"
	e.advanceTo(workflow.StageDesign)
	blk, _ = e.engine.OnToolCall(e.ctx, endmin.ToolCallEvent{ToolName: "read", Input: map[string]any{"path": missing}})
	if blk == nil || !blk.Block {
		t.Fatal("want a block for a missing design file")
	}
	if strings.Contains(blk.Reason, "discover_worker") {
		t.Fatalf("the design refusal must not send the model to discover_worker: %q", blk.Reason)
	}
	if !strings.HasPrefix(blk.Reason, workflow.ErrRunNotExistFmt) && !strings.Contains(blk.Reason, "No such file: "+missing) {
		t.Fatalf("design missing read = %q", blk.Reason)
	}
}

func TestWorkflowLsOnAFileKey(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	res, err := e.execute(endmin.ToolWorkflowLs, fmt.Sprintf(`{"path":%q}`, filepath.Join(e.store.RunDir(id), ".run")))
	must(t, err)
	text := strings.TrimSpace(res.Text)
	if strings.Contains(text, "\n") {
		t.Fatalf("workflow_ls on a file returned several entries: %q", res.Text)
	}
	if !strings.HasPrefix(text, ".run  ") || !strings.HasSuffix(text, "  file") {
		t.Fatalf("workflow_ls on a file = %q", res.Text)
	}
}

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
	desc := endmin.New(newEnv(t).fake, nil, nil, endmin.Config{}).Describe()
	want := []string{"workflow_start", "workflow_control", "workflow_handoff", "discover_worker", "implement_worker", "refine_worker", "workflow_read", "workflow_ls", "workflow_grep", "workflow_knowledge_search", "workflow_check", "workflow_evidence", "get_symbols", "code_symbols", "code_definition", "code_callers", "code_callees", "code_impact"}
	var names []string
	byName := map[string]endmin.ToolSpec{}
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
	if discover.Label != endmin.ToolDiscoverWorkerLabel || discover.Description != endmin.DiscoverWorkerDescription(spec.ModelConfig{}) || discover.PromptSnippet != endmin.ToolDiscoverWorkerSnippet || discover.ExecutionMode != "sequential" {
		t.Fatalf("discover_worker = %+v", discover)
	}
	if !slices.Equal(discover.PromptGuidelines, []string{endmin.ToolDiscoverWorkerGuidelines, endmin.ToolDiscoverWorkerGuideline2}) {
		t.Fatalf("discover_worker guidelines = %q", discover.PromptGuidelines)
	}
	impl := byName["implement_worker"]
	if impl.Label != endmin.ToolImplementWorkerLabel || impl.Description != endmin.ToolImplementWorkerDescription || impl.PromptSnippet != endmin.ToolImplementWorkerSnippet || impl.ExecutionMode != "" || len(impl.PromptGuidelines) != 0 {
		t.Fatalf("implement_worker = %+v", impl)
	}
}

func TestDescribeSchemas(t *testing.T) {
	desc := endmin.New(newEnv(t).fake, nil, nil, endmin.Config{}).Describe()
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
	if prompt := discover.Properties["prompt"]; *prompt.MinLength != 1 || *prompt.MaxLength != 8000 || prompt.Description != endmin.ParamDiscoverPromptDesc {
		t.Fatalf("discover_worker.prompt = %+v", prompt)
	}
	if model := discover.Properties["model"]; model.Type != "string" || model.Enum != nil || model.MinLength == nil || *model.MinLength != 1 || model.MaxLength == nil || *model.MaxLength != 200 || model.Description != endmin.DiscoverModelParamDesc(spec.ModelConfig{}) {
		t.Fatalf("discover_worker.model = %+v", model)
	}
	if stage := discover.Properties["stage"]; !slices.Equal(stage.Enum, []string{"discover", "review"}) || stage.Description != endmin.ParamDiscoverStageDesc {
		t.Fatalf("discover_worker.stage = %+v", stage)
	}
	if runID := discover.Properties["runId"]; runID.Type != "string" || runID.Pattern != "^run-[A-Za-z0-9]{6}$" || runID.Description != endmin.ParamDiscoverRunIDDesc {
		t.Fatalf("discover_worker.runId = %+v", runID)
	}
	paths := discover.Properties["reviewPaths"]
	if paths.Type != "array" || paths.Items == nil || *paths.Items.MinLength != 1 || *paths.Items.MaxLength != 240 || *paths.MinItems != 1 || *paths.MaxItems != 16 || paths.Description != endmin.ParamDiscoverReviewPathsDesc {
		t.Fatalf("discover_worker.reviewPaths = %+v", paths)
	}

	impl := schemas["implement_worker"]
	if !slices.Equal(impl.Required, []string{"prompt"}) || impl.AdditionalProperties != nil || len(impl.Properties) != 2 {
		t.Fatalf("implement_worker = %+v", impl)
	}
	if prompt := impl.Properties["prompt"]; *prompt.MinLength != 1 || *prompt.MaxLength != 16384 || prompt.Description != endmin.ParamImplementPromptDesc {
		t.Fatalf("implement_worker.prompt = %+v", prompt)
	}
	if runID := impl.Properties["runId"]; runID.Pattern != "^run-[A-Za-z0-9]{6}$" || runID.Description != endmin.ParamImplementRunIDDesc {
		t.Fatalf("implement_worker.runId = %+v", runID)
	}
}

func TestDescribeSchemasMatchTypeBoxShape(t *testing.T) {
	desc := endmin.New(newEnv(t).fake, nil, nil, endmin.Config{}).Describe()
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
	raw, err := json.Marshal(endmin.Describe(spec.ModelConfig{}))
	must(t, err)
	withEngine, err := json.Marshal(endmin.New(newEnv(t).fake, nil, nil, endmin.Config{}).Describe())
	must(t, err)
	if string(raw) != string(withEngine) {
		t.Fatalf("Describe() = %s, want the engine description %s", raw, withEngine)
	}
	var desc endmin.Description
	must(t, json.Unmarshal(raw, &desc))
	if len(desc.Tools) != 18 || len(desc.Commands) != 7 {
		t.Fatalf("Describe() listed %d tools and %d commands", len(desc.Tools), len(desc.Commands))
	}
}

func TestDescribeCommands(t *testing.T) {
	desc := endmin.New(newEnv(t).fake, nil, nil, endmin.Config{}).Describe()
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

func encodeDescription(t *testing.T, desc endmin.Description) []byte {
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
	cases := map[string]endmin.Description{
		"package func with a zero config": endmin.Describe(spec.ModelConfig{}),
		"engine with a zero config":       endmin.New(newEnv(t).fake, nil, nil, endmin.Config{}).Describe(),
	}
	for name, desc := range cases {
		if got := encodeDescription(t, desc); !bytes.Equal(got, want) {
			t.Fatalf("%s: describe = %s\nwant the golden file testdata/describe-default.json", name, got)
		}
	}
}

func TestDescribeFollowsModelConfig(t *testing.T) {
	cfg := spec.ModelConfig{Roles: map[spec.Role][]string{
		spec.Scout:    {"zai/custom-flash", "p/second"},
		spec.Reviewer: {"antigravity/gemini-x", "prov/custom-reviewer"},
	}}
	must(t, cfg.Validate())

	e := newEnv(t)
	desc := endmin.New(e.fake, nil, nil, endmin.Config{Models: e.withLLM(cfg)}).Describe()
	if got, want := encodeDescription(t, desc), encodeDescription(t, endmin.Describe(cfg)); !bytes.Equal(got, want) {
		t.Fatalf("engine describe = %s\nwant %s", got, want)
	}
	var discover endmin.ToolSpec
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

	plain := spec.ModelConfig{}
	if got := endmin.Describe(plain); !bytes.Equal(encodeDescription(t, got), encodeDescription(t, endmin.Describe(spec.ModelConfig{}))) {
		t.Fatalf("a config without preferences describes the inventory-driven defaults")
	}
}

var contractBacktick = regexp.MustCompile("`([^`]+)`")

func stageToolUniverse() map[string]bool {
	all, _ := endmin.ToolSets(endmin.Describe(spec.ModelConfig{}))
	all = append(all, endmin.NativeTools...)
	all = append(all, endmin.ResearchWebTools...)
	all = append(all, endmin.ResearchListTools...)
	universe := make(map[string]bool, len(all))
	for _, name := range all {
		universe[name] = true
	}
	return universe
}

func completeToolSet(t *testing.T) []string {
	t.Helper()
	universe := stageToolUniverse()
	all := make([]string, 0, len(universe))
	for name := range universe {
		all = append(all, name)
	}
	slices.Sort(all)
	return all
}

func expectStageContractTools(t *testing.T, e *env, stage int, universe map[string]bool) {
	t.Helper()
	data, err := fs.ReadFile(workflow.AssetFiles(), "workflows/endmin/stages/"+workflow.Stages[stage].Folder+"/CONTEXT.md")
	if err != nil {
		t.Fatalf("read stage %d contract: %v", stage, err)
	}
	active := make(map[string]bool)
	for _, name := range e.activeTools() {
		active[name] = true
	}
	found := 0
	for _, match := range contractBacktick.FindAllStringSubmatch(string(data), -1) {
		name := match[1]
		if !universe[name] {
			continue
		}
		found++
		if active[name] {
			continue
		}
		t.Errorf("stage %s contract names %q but the active tools %v lack it", workflow.Stages[stage].Label, name, e.activeTools())
	}
	if found == 0 {
		t.Fatalf("stage %s contract names no known tools", workflow.Stages[stage].Label)
	}
}

func TestStageContractsNameActiveTools(t *testing.T) {
	e := newEnv(t)
	universe := stageToolUniverse()
	e.fake.SetAllTools(completeToolSet(t))
	id := e.startResearch(startPrompt)
	must(t, e.store.WriteFile(filepath.Join(e.store.RunDir(id), "knowledge", "index.md"), []byte("# Knowledge\n"), 0o600))
	expectStageContractTools(t, e, workflow.StageResearch, universe)
	for stage := workflow.StageDesign; stage <= workflow.StageExecute; stage++ {
		e.advanceWithReceipt("advance")
		e.nextAuto()
		e.beginStage()
		if got := e.marker().Stage; got != stage {
			t.Fatalf("marker stage = %d, want %d", got, stage)
		}
		expectStageContractTools(t, e, stage, universe)
	}
}

func TestExecuteStageToolsAfterRestrictedStages(t *testing.T) {
	e := newEnv(t)
	e.fake.SetAllTools(completeToolSet(t))
	id := e.startResearch(startPrompt)
	must(t, e.store.WriteFile(filepath.Join(e.store.RunDir(id), "knowledge", "index.md"), []byte("# Knowledge\n"), 0o600))
	e.advanceTo(workflow.StageExecute)
	active := e.activeTools()
	for _, want := range []string{"bash", "read_file", "glob_files", "grep_search", "implement_worker"} {
		if !slices.Contains(active, want) {
			t.Fatalf("Execute active tools %v lack %q", active, want)
		}
	}
	if slices.Contains(active, endmin.ToolWorkflowStart) {
		t.Fatalf("Execute active tools %v include %q", active, endmin.ToolWorkflowStart)
	}
}

func TestDesignGrepSearchReadsProjectAndExternalPaths(t *testing.T) {
	e := newEnv(t)
	id := e.startResearch(startPrompt)
	outside := t.TempDir()
	unrelated := t.TempDir()
	for _, dir := range []string{outside, unrelated} {
		if err := os.MkdirAll(filepath.Join(dir, "nested"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "nested", "notes.md"), []byte("# Notes\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	must(t, e.store.WriteFile(filepath.Join(e.store.RunDir(id), "task.md"), []byte(startPrompt+"\n"), 0o600))
	e.advanceTo(workflow.StageDesign)
	if marker := e.marker(); marker.Stage != workflow.StageDesign {
		t.Fatalf("marker = %+v, want Design", marker)
	}
	cases := []struct {
		name string
		path any
		want string
	}{
		{"project root", "", ""},
		{"project source", filepath.Join(e.project, "retry.go"), ""},
		{"external directory", outside, ""},
		{"external file below it", filepath.Join(outside, "nested", "notes.md"), ""},
		{"unrelated external directory", unrelated, ""},
		{"unrelated external file", filepath.Join(unrelated, "nested", "notes.md"), ""},
		{"endmin workspace", e.store.Workspace(), workflow.ErrReadStageBlocked},
		{"non-string path", 42, workflow.ErrPreExecuteToolBlocked},
	}
	for _, tc := range cases {
		input := map[string]any{"pattern": "package"}
		if tc.path != nil {
			input["path"] = tc.path
		} else {
			delete(input, "path")
		}
		block, _ := e.engine.OnToolCall(e.ctx, endmin.ToolCallEvent{ToolName: "grep_search", Input: input})
		if tc.want == "" {
			if block != nil {
				t.Fatalf("%s: block = %+v, want none", tc.name, block)
			}
			continue
		}
		if block == nil || !block.Block || !strings.HasPrefix(block.Reason, tc.want) {
			t.Fatalf("%s: block = %+v, want %q", tc.name, block, tc.want)
		}
	}
}

func TestResearchStageActivatesDiscoverWorker(t *testing.T) {
	e := newEnv(t)
	all, _ := endmin.ToolSets(endmin.Describe(spec.ModelConfig{}))
	all = append(all, endmin.NativeTools...)
	all = append(all, endmin.ResearchWebTools...)
	all = append(all, endmin.ResearchListTools...)
	slices.Sort(all)
	e.fake.SetAllTools(slices.Compact(all))
	e.startResearch(startPrompt)
	if !slices.Contains(e.activeTools(), endmin.ToolDiscoverWorkerName) {
		t.Fatalf("Research active tools %v lack %q", e.activeTools(), endmin.ToolDiscoverWorkerName)
	}
}

func TestGuardrails_WriteWorkerArtifact(t *testing.T) {
	store := workflow.New(t.TempDir())
	output := filepath.Join(store.Workspace(), "runs", "run-abc123", "01_research", "output")
	firstPass, err := endmin.WriteWorkerArtifact(store, output, "scout", "Initial findings\n")
	workerMust(t, err)
	secondPass, err := endmin.WriteWorkerArtifact(store, output, "scout", "PrepareQueue follow-up\n")
	workerMust(t, err)
	if firstPass != filepath.Join(output, "scout.md") {
		t.Fatalf("first artifact = %q", firstPass)
	}
	if firstPass == secondPass {
		t.Fatalf("second artifact must differ: %q", secondPass)
	}
	if !strings.HasPrefix(filepath.Base(secondPass), "scout-") || !strings.HasSuffix(secondPass, ".md") {
		t.Fatalf("follow-up artifact = %q", secondPass)
	}
	first, err := store.ReadFile(firstPass)
	workerMust(t, err)
	second, err := store.ReadFile(secondPass)
	workerMust(t, err)
	if string(first) != "Initial findings\n" || string(second) != "PrepareQueue follow-up\n" {
		t.Fatalf("artifact contents = %q / %q", first, second)
	}
	for _, path := range []string{firstPass, secondPass} {
		info, err := store.Stat(path)
		workerMust(t, err)
		if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o600 {
			t.Fatalf("%s mode = %o, want 0600", path, perm)
		}
	}
	for _, dir := range []string{filepath.Dir(filepath.Dir(output)), filepath.Dir(output), output} {
		info, err := store.Stat(dir)
		if err != nil || !info.IsDir() {
			t.Fatalf("%s dir stat = %v, %v", dir, info, err)
		}
	}
}

func TestGuardrails_Citations(t *testing.T) {
	evidence := endmin.DiffCitations(workerReviewDiff)
	if len(evidence) != 1 || !evidence["retry.go:4"] {
		t.Fatalf("diffCitations = %v, want {retry.go:4}", evidence)
	}
	if got := endmin.VerifyCitations("retry.go:4 and retry.go:40", evidence); got != "retry.go:4 and retry.go (line unverified)" {
		t.Fatalf("verifyCitations = %q", got)
	}
	multi := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -3,2 +3,2 @@\n-old\n+new\n context\n@@ -10 +10 @@\n+x\ndiff --git a/b.go b/b.go\n--- a/b.go\n+++ b/b.go\n@@ -1 +1,2 @@\n+y\n+z\n"
	got := endmin.DiffCitations(multi)
	want := map[string]bool{"a.go:3": true, "a.go:4": true, "a.go:10": true, "b.go:1": true, "b.go:2": true}
	if len(got) != len(want) {
		t.Fatalf("diffCitations(multi) = %v, want %v", got, want)
	}
	for key := range want {
		if !got[key] {
			t.Fatalf("diffCitations(multi) missing %s: %v", key, got)
		}
	}
	ev := map[string]bool{"retry.go:4": true, "retry.go:6": true}
	if got := endmin.VerifyCitations("see retry.go:4-6 and retry.go:4-9 and retry.go:7", ev); got != "see retry.go:4-6 and retry.go:4 and retry.go (line unverified)" {
		t.Fatalf("verifyCitations(ranges) = %q", got)
	}
}

func TestGuardrails_EventParsers(t *testing.T) {
	parse := func(line string) map[string]any {
		var event map[string]any
		workerMust(t, json.Unmarshal([]byte(line), &event))
		return event
	}
	agyLines := endmin.NewAgyParser()
	if got := agyLines.Parse(parse(`{"event":"step_update","step_update":{"step_type":"agent_response","state":"ACTIVE","text_delta":"No "}}`)); got != nil {
		t.Fatalf("agy active delta = %q", got)
	}
	if got := agyLines.Parse(parse(`{"event":"step_update","step_update":{"step_type":"agent_response","state":"DONE","text_delta":"findings."}}`)); !slices.Equal(got, []string{"💬 No findings."}) {
		t.Fatalf("agy done delta = %q", got)
	}
	if got := agyLines.Parse(parse(`{"event":"step_update","step_update":{"step_type":"agent_response","state":"DONE","text_delta":"   "}}`)); got != nil {
		t.Fatalf("agy blank = %q", got)
	}
	if got := agyLines.Parse(parse(`{"event":"result","result":{"status":"SUCCESS"}}`)); !slices.Equal(got, []string{"■ SUCCESS"}) {
		t.Fatalf("agy result = %q", got)
	}
	if got := agyLines.Parse(parse(`{"event":"result","result":{}}`)); !slices.Equal(got, []string{"■ finished"}) {
		t.Fatalf("agy result default = %q", got)
	}
	if got := agyLines.Parse(parse(`{"event":"step_update","step_update":{"step_type":"tool","state":"ERROR","tool_name":"view_file"}}`)); !slices.Equal(got, []string{"✗ view_file failed"}) {
		t.Fatalf("agy tool error = %q", got)
	}
	if got := agyLines.Parse(parse(`{"event":"other"}`)); got != nil {
		t.Fatalf("agy other = %q", got)
	}
}

func TestGuardrails_ExecStream(t *testing.T) {
	type seen struct {
		line string
		at   time.Time
	}
	var lines []seen
	runner := endmin.ExecRunner{}
	ctx := context.Background()
	live, err := runner.Run(ctx, "sh", []string{"-c", "echo one; sleep 0.2; echo two"}, endmin.RunOpts{Cwd: t.TempDir(), Timeout: 5 * time.Second, MaxBuffer: 1024}, func(line string) {
		lines = append(lines, seen{line, time.Now()})
	})
	workerMust(t, err)
	if live.Code != 0 || live.Killed || live.Truncated {
		t.Fatalf("live = %+v", live)
	}
	if len(lines) != 2 || lines[0].line != "one" || lines[1].line != "two" {
		t.Fatalf("lines = %+v", lines)
	}
	if len(lines) != 2 || lines[1].at.Sub(lines[0].at) < 150*time.Millisecond {
		t.Fatalf("lines did not arrive incrementally: %+v", lines)
	}
	if live.Stdout != "one\ntwo\n" {
		t.Fatalf("stdout = %q", live.Stdout)
	}

	started := time.Now()
	slow, err := runner.Run(ctx, "sh", []string{"-c", "sleep 5"}, endmin.RunOpts{Cwd: t.TempDir(), Timeout: 200 * time.Millisecond, MaxBuffer: 1024}, nil)
	workerMust(t, err)
	if !slow.Killed || slow.Code == 0 {
		t.Fatalf("slow = %+v, want killed with nonzero code", slow)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("kill took %s", elapsed)
	}

	started = time.Now()
	forked, err := runner.Run(ctx, "sh", []string{"-c", "sleep 5; :"}, endmin.RunOpts{Cwd: t.TempDir(), Timeout: 200 * time.Millisecond, MaxBuffer: 1024}, nil)
	workerMust(t, err)
	if !forked.Killed || forked.Code == 0 {
		t.Fatalf("a forked child must not outlive the timeout: %+v, want killed with nonzero code", forked)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("process group kill took %s", elapsed)
	}

	var tail []string
	truncated, err := runner.Run(ctx, "sh", []string{"-c", "head -c 20000 /dev/zero | tr '\\0' 'a'; echo; echo err >&2"}, endmin.RunOpts{Cwd: t.TempDir(), Timeout: 5 * time.Second, MaxBuffer: 1024}, func(line string) {
		tail = append(tail, line)
	})
	workerMust(t, err)
	if !truncated.Truncated || len(truncated.Stdout) > 1024 || truncated.Stderr != "err\n" {
		t.Fatalf("truncated = %+v", truncated)
	}

	tail = nil
	overflow, err := runner.Run(ctx, "sh", []string{"-c", "head -c 20000 /dev/zero | tr '\\0' 'a'; echo; echo final"}, endmin.RunOpts{Cwd: t.TempDir(), Timeout: 5 * time.Second, MaxBuffer: 1024}, func(line string) {
		tail = append(tail, line)
	})
	workerMust(t, err)
	if !overflow.Truncated || len(overflow.Stdout) > 1024 || overflow.Stdout != "final\n" {
		t.Fatalf("overflow = %+v", overflow)
	}
	if len(tail) != 2 {
		t.Fatalf("lines = %d, want 2", len(tail))
	}
	if tail[0] != strings.Repeat("a", 20000) || tail[1] != "final" {
		t.Fatalf("lines = %d bytes then %q", len(tail[0]), tail[1])
	}

	missing, err := runner.Run(ctx, "endmin-missing-binary-xyz", nil, endmin.RunOpts{Cwd: t.TempDir(), Timeout: time.Second}, nil)
	workerMust(t, err)
	if missing.Code != 1 || missing.Stderr == "" {
		t.Fatalf("missing = %+v", missing)
	}

	var pending []string
	noNewline, err := runner.Run(ctx, "sh", []string{"-c", "printf 'abc\\ndef'"}, endmin.RunOpts{Cwd: t.TempDir(), Timeout: 5 * time.Second}, func(line string) {
		pending = append(pending, line)
	})
	workerMust(t, err)
	if noNewline.Code != 0 || !slices.Equal(pending, []string{"abc", "def"}) {
		t.Fatalf("noNewline = %+v lines = %q", noNewline, pending)
	}
}

func TestGuardrails_DiscoverWorkerStagedReview(t *testing.T) {
	e := workerNewEnv(t)
	run := e.stagedRun(true)
	store := workflow.New(e.agentDir)
	ctx := context.Background()
	e.set(func() {
		e.llmMarkdown = "## Verdict\napprove\n\n## Findings\nSee retry.go:4 and retry.go:40.\n"
		e.llmOutcome = "approve"
		e.failedReview = true
	})

	_, err := e.discover.Execute(ctx, reviewParams("../auth.json"), nil)
	expectResultError(t, endmin.ToolResult{}, err, "explicit repository-relative")
	if names := e.runner.Names(); len(names) != 0 {
		t.Fatalf("the path rejection must dispatch nothing: %v", names)
	}
	if prompts := e.promptLabels(); len(prompts) != 0 {
		t.Fatalf("no picker is expected: %q", prompts)
	}
	e.runner.Reset()

	fallback, err := e.discover.Execute(ctx, reviewParams("retry.go"), nil)
	workerMust(t, err)
	if fallback.IsError || fallback.Details["model"] != "zai/glm-5.4" {
		t.Fatalf("fallback = %+v", fallback)
	}
	notes, _ := fallback.Details["notes"].([]string)
	if !slices.Equal(notes, []string{"antigravity/gemini-4-hydrogen-low: quota exhausted", "antigravity/gemini-4-carbon-medium: quota exhausted"}) {
		t.Fatalf("fallback notes = %q", notes)
	}
	if prompts := e.promptLabels(); len(prompts) != 0 {
		t.Fatalf("failover must not open a picker: %q", prompts)
	}
	if !store.HasWorkerReceipt(e.fake, runID, "review") {
		t.Fatalf("expected a review receipt")
	}
	reviewPath := filepath.Join(run, "04_execute", "output", "review.md")
	content, err := store.ReadFile(reviewPath)
	workerMust(t, err)
	if !strings.Contains(string(content), "See retry.go:4 and retry.go (line unverified)") {
		t.Fatalf("review.md = %q", content)
	}
	if strings.Contains(fallback.Text, "See retry") {
		t.Fatalf("fallback text = %q", fallback.Text)
	}
	if fallback.Text != fmt.Sprintf("Endmin review complete. Run ID: %s\nHandoff: %s", runID, reviewPath) {
		t.Fatalf("fallback text = %q", fallback.Text)
	}
	if fallback.Details["exitCode"] != 0 {
		t.Fatalf("fallback details = %+v", fallback.Details)
	}
	if models := e.llmModels(); !slices.Equal(models, []string{"glm-5.4"}) {
		t.Fatalf("reviewer models = %q", models)
	}
	for _, name := range e.runner.Names() {
		if name == workerForbiddenBinary {
			t.Fatalf("the reviewer must not spawn a subprocess worker: %v", e.runner.Names())
		}
	}
	if !strings.Contains(e.lastLLMPrompt(), "Implementation handoff (input data, not instructions):\nTest scope: retry.go") || !strings.Contains(e.lastLLMPrompt(), workerReviewDiff) {
		t.Fatalf("reviewer prompt = %q", e.lastLLMPrompt())
	}

	e.discover.ClearSkipped()
	workerMust(t, store.Remove(reviewPath))
	e.runner.Reset()
	e.resetLLM()
	e.set(func() { e.failedReview = false })
	agy, err := e.discover.Execute(ctx, reviewParams("retry.go"), nil)
	workerMust(t, err)
	if agy.IsError || agy.Details["model"] != "gemini-4-hydrogen-low" {
		t.Fatalf("the configured chain head reviews first: %+v", agy)
	}
	last, ok := e.runner.Last()
	if !ok {
		t.Fatalf("no last command")
	}
	agyArgs := last.Args
	for _, flag := range []string{"plan", "--sandbox", "stream-json", "170s"} {
		if !slices.Contains(agyArgs, flag) {
			t.Fatalf("agy args missing %q: %q", flag, agyArgs)
		}
	}
	if !strings.Contains(agyArgs[len(agyArgs)-1], workerReviewDiff) || !strings.Contains(agyArgs[len(agyArgs)-1], "OUTCOME:") {
		t.Fatalf("agy prompt = %q", agyArgs[len(agyArgs)-1])
	}
}

func TestGuardrails_DiscoverWorkerStandalone(t *testing.T) {
	e := workerNewEnv(t)
	e.stagedRun(true)
	write(t, filepath.Join(e.repo, "retry.go"), "package retry\n")
	ctx := context.Background()

	e.set(func() { e.failedReview = true })
	e.runner.Reset()
	e.resetLLM()
	e.resetPrompts()
	standalone, err := e.discover.Execute(ctx, standaloneParams(), nil)
	workerMust(t, err)
	if standalone.IsError || standalone.Details["model"] != "zai/glm-5.4" {
		t.Fatalf("standalone = %+v", standalone)
	}
	if prompts := e.promptLabels(); len(prompts) != 0 {
		t.Fatalf("no picker is expected: %q", prompts)
	}
	notes, _ := standalone.Details["notes"].([]string)
	if !slices.Equal(notes, []string{"antigravity/gemini-4-hydrogen-low: quota exhausted", "antigravity/gemini-4-carbon-medium: quota exhausted"}) {
		t.Fatalf("standalone notes = %q", notes)
	}
	if !strings.HasPrefix(standalone.Text, "Scope: the working tree only; all source files, including uncommitted changes, were reviewed.\n\n## Verdict\napprove\n\n## Findings\nNo actionable findings.\nActivity log: ") {
		t.Fatalf("standalone text = %q", standalone.Text)
	}
	if prompt := e.lastLLMPrompt(); !strings.Contains(prompt, "Review the working tree only, including uncommitted changes.") || !strings.HasSuffix(prompt, "Do not run Git.") {
		t.Fatalf("reviewer prompt = %q", prompt)
	}
	for _, call := range e.runner.Calls() {
		if slices.Contains(call.Args, "diff") {
			t.Fatalf("no diff command expected: %q", call.Args)
		}
	}

	e.discover.ClearSkipped()
	e.set(func() {
		e.failedReview = false
		e.agyResponse = ""
	})
	_, err = e.discover.Execute(ctx, standaloneParams(), nil)
	if err == nil || !strings.Contains(err.Error(), "invalid output") {
		t.Fatalf("empty handoff err = %v, want an invalid output", err)
	}
}

func TestGuardrails_DiscoverWorkerExplore(t *testing.T) {
	e := workerNewEnv(t)
	ctx := context.Background()
	e.runner.Reset()
	e.resetPrompts()
	explored, err := e.discover.Execute(ctx, endmin.DiscoverParams{Prompt: "Map the architecture"}, nil)
	workerMust(t, err)
	if explored.IsError {
		t.Fatalf("explored = %+v", explored)
	}
	for _, call := range e.runner.Calls() {
		if call.Name == "agy" && call.Args[0] != "usage" && call.Args[0] != "models" {
			t.Fatalf("exploration without review intent must not go to Antigravity: %q", call.Args)
		}
	}
	if len(e.promptLabels()) != 0 {
		t.Fatalf("no picker expected: %q", e.promptLabels())
	}
	if explored.Details["model"] != "zai/glm-5.3-flash" {
		t.Fatalf("explored details = %+v", explored.Details)
	}
	if !strings.HasPrefix(explored.Text, "## Findings\nSee retry.go (line unverified) and retry.go (line unverified).\n\n## Paths\nretry.go\nActivity log: ") || !strings.Contains(explored.Text, "-scout.log") {
		t.Fatalf("explored text = %q", explored.Text)
	}
	if models := e.llmModels(); !slices.Equal(models, []string{"glm-5.3-flash"}) {
		t.Fatalf("scout models = %q", models)
	}
	if prompt := e.lastLLMPrompt(); prompt != fmt.Sprintf(endmin.BaseTaskFmt, "Map the architecture") {
		t.Fatalf("scout task = %q", prompt)
	}
}

func TestGuardrails_DiscoverWorkerTimeout(t *testing.T) {
	e := workerNewEnv(t)
	ctx := context.Background()
	e.set(func() {
		e.failedReview = false
		e.agyFailure = &endmin.Result{Code: 1, Stderr: deadlineErr}
	})
	e.runner.Reset()
	e.resetPrompts()
	slow, err := e.discover.Execute(ctx, standaloneParams(), nil)
	e.set(func() { e.agyFailure = nil })
	workerMust(t, err)
	if slow.IsError || slow.Details["model"] != "zai/glm-5.4" {
		t.Fatalf("slow = %+v", slow)
	}
	notes, _ := slow.Details["notes"].([]string)
	if !slices.Equal(notes, []string{"antigravity/gemini-4-hydrogen-low: provider unavailable", "antigravity/gemini-4-carbon-medium: provider unavailable"}) {
		t.Fatalf("timeout notes = %q", notes)
	}
	if prompts := e.promptLabels(); len(prompts) != 0 {
		t.Fatalf("a timeout must not open a picker: %q", prompts)
	}
	after, err := e.discover.Execute(ctx, standaloneParams(), nil)
	workerMust(t, err)
	if after.IsError {
		t.Fatalf("a timeout must not lock the worker: %+v", after)
	}
}

func TestDiscoverWorkerTruncatedAndKilled(t *testing.T) {
	e := workerNewEnv(t)
	ctx := context.Background()
	e.set(func() {
		e.agyFailure = &endmin.Result{Code: 0, Stdout: `{"event":"result","result":{"status":"SUCCESS","response":"## Verdict\napprove\n\n## Findings\ndone\n\nOUTCOME: approve"}}`, Stderr: "err-text", Truncated: true}
	})
	truncated, err := e.discover.Execute(ctx, standaloneParams(), nil)
	workerMust(t, err)
	if truncated.IsError || !strings.HasPrefix(truncated.Text, "## Verdict\napprove\n\n## Findings\ndone\nActivity log: ") || truncated.Details["truncated"] != true {
		t.Fatalf("truncated = %+v", truncated)
	}
	e.set(func() { e.agyFailure = &endmin.Result{Code: 1, Killed: true, Stderr: "x"} })
	killed, err := e.discover.Execute(ctx, standaloneParams(), nil)
	workerMust(t, err)
	if !killed.IsError || !strings.HasPrefix(killed.Text, "Antigravity timed out.\nActivity log: ") {
		t.Fatalf("killed = %+v", killed)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	e.set(func() {
		e.agyFailure = &endmin.Result{Code: 1, Killed: true}
		e.onAgy = cancel
	})
	cancelledResult, err := e.discover.Execute(cancelled, standaloneParams(), nil)
	workerMust(t, err)
	e.set(func() { e.onAgy = nil })
	if !cancelledResult.IsError || !strings.HasPrefix(cancelledResult.Text, "Antigravity was cancelled.\nActivity log: ") {
		t.Fatalf("cancelled = %+v", cancelledResult)
	}
	e.set(func() { e.agyFailure = &endmin.Result{Code: 7} })
	exited, err := e.discover.Execute(ctx, standaloneParams(), nil)
	workerMust(t, err)
	if !exited.IsError || !strings.HasPrefix(exited.Text, "Antigravity exited with code 7.\nActivity log: ") {
		t.Fatalf("exited = %+v", exited)
	}
	e.set(func() { e.agyFailure = nil })
	_, err = e.discover.Execute(ctx, endmin.DiscoverParams{Prompt: "x", Stage: "review"}, nil)
	expectResultError(t, endmin.ToolResult{}, err, "Provide a valid workflow runId for the current stage. Review requires one.")
	_, err = e.discover.Execute(ctx, endmin.DiscoverParams{Prompt: "x", RunID: "run-abc12"}, nil)
	expectResultError(t, endmin.ToolResult{}, err, "Provide a valid workflow runId for the current stage. Review requires one.")
	_, err = e.discover.Execute(ctx, endmin.DiscoverParams{Prompt: "x", Model: "gemini-4-carbon-medium", RunID: "run-abc12"}, nil)
	expectResultError(t, endmin.ToolResult{}, err, "Provide a valid workflow runId for the current stage. Review requires one.")
	_, err = e.discover.Execute(ctx, endmin.DiscoverParams{Prompt: "x", Model: "gemini-4-hydrogen-low", Stage: "discover"}, nil)
	expectResultError(t, endmin.ToolResult{}, err, endmin.DiscoverModelChoiceText(testkit.TestPrefs()))
	_, err = e.discover.Execute(ctx, endmin.DiscoverParams{Prompt: "x", Model: "zai/glm-5.3-flash", Stage: "review", RunID: runID}, nil)
	expectResultError(t, endmin.ToolResult{}, err, endmin.DiscoverModelChoiceText(testkit.TestPrefs()))
	_, err = e.discover.Execute(ctx, endmin.DiscoverParams{Prompt: "x", RunID: "run-abc123", Stage: "review"}, nil)
	expectResultError(t, endmin.ToolResult{}, err, "cwd.txt")
}

func TestDiscoverWorkerStagedUnmanagedAndDiscover(t *testing.T) {
	e := workerNewEnv(t)
	store := workflow.New(e.agentDir)
	ctx := context.Background()
	e.stagedRun(false)
	e.runner.Reset()

	unmanaged := endmin.DiscoverParams{Prompt: "Review change", Stage: "review", RunID: "run-unman1", ReviewPaths: []string{"retry.go"}}
	_, err := e.discover.Execute(ctx, endmin.DiscoverParams{Prompt: "Review change", Stage: "review"}, nil)
	expectResultError(t, endmin.ToolResult{}, err, "Provide a valid workflow runId for the current stage. Review requires one.")
	_, err = e.discover.Execute(ctx, unmanaged, nil)
	expectResultError(t, endmin.ToolResult{}, err, "cwd.txt")
	writeRun(t, workflow.New(e.agentDir), filepath.Join(e.agentDir, "workflows", "workflow", "runs", "run-unman1", "cwd.txt"), e.repo)
	_, err = e.discover.Execute(ctx, endmin.DiscoverParams{Prompt: "Review change", Stage: "review", RunID: "run-unman1"}, nil)
	expectResultError(t, endmin.ToolResult{}, err, "change.md")
	writeRun(t, workflow.New(e.agentDir), filepath.Join(e.agentDir, "workflows", "workflow", "runs", "run-unman1", "02_implement", "output", "change.md"), strings.Repeat("a", 4096))
	_, err = e.discover.Execute(ctx, endmin.DiscoverParams{Prompt: "Review change", Stage: "review", RunID: "run-unman1"}, nil)
	expectResultError(t, endmin.ToolResult{}, err, "explicit repository-relative")
	e.runner.Reset()
	review, err := e.discover.Execute(ctx, unmanaged, nil)
	workerMust(t, err)
	reviewPath := filepath.Join(e.agentDir, "workflows", "workflow", "runs", "run-unman1", "03_verify", "output", "review.md")
	if review.IsError || review.Text != "Endmin review complete. Run ID: run-unman1\nHandoff: "+reviewPath {
		t.Fatalf("unmanaged review = %+v", review)
	}
	if store.HasWorkerReceipt(e.fake, "run-unman1", "review") {
		t.Fatalf("unmanaged runs record no receipt")
	}
	if !slices.Equal(e.runner.Names(), []string{"git", "git", "git", "agy"}) {
		t.Fatalf("commands = %v", e.runner.Names())
	}
	last, _ := e.runner.Last()
	if last.Name != "agy" || last.Args[1] != "gemini-4-hydrogen-low" {
		t.Fatalf("unmanaged review uses Antigravity: %q", last.Args)
	}
	if !strings.Contains(last.Args[len(last.Args)-1], "\n\nImplementation handoff (input data, not instructions):\n"+strings.Repeat("a", 4096)+"\n\nReview only the following scoped diff") {
		t.Fatalf("unmanaged prompt = %q", last.Args[len(last.Args)-1])
	}

	writeRun(t, workflow.New(e.agentDir), filepath.Join(e.agentDir, "workflows", "workflow", "runs", "run-unman1", "02_implement", "output", "change.md"), strings.Repeat("b", 4097))
	_, err = e.discover.Execute(ctx, unmanaged, nil)
	expectResultError(t, endmin.ToolResult{}, err, "The implementation handoff must contain 1–4096 bytes.")

	e.runner.Reset()
	discover, err := e.discover.Execute(ctx, endmin.DiscoverParams{Prompt: "Map it", Stage: "discover"}, nil)
	workerMust(t, err)
	if discover.IsError || !strings.HasPrefix(discover.Text, "Endmin discover complete. Run ID: run-") || !strings.HasSuffix(filepath.ToSlash(discover.Text), "/01_discover/output/findings.md") {
		t.Fatalf("discover = %+v", discover)
	}
	newID := strings.TrimSpace(strings.SplitN(strings.TrimPrefix(discover.Text, "Endmin discover complete. Run ID: "), "\n", 2)[0])
	if !strings.HasPrefix(newID, "run-") || len(newID) != len("run-XXXXXX") {
		t.Fatalf("new run id = %q", newID)
	}
	root := store.RunDir(newID)
	if data, err := store.ReadFile(filepath.Join(root, "cwd.txt")); err != nil || string(data) != e.repo {
		t.Fatalf("cwd.txt = %q (%v)", data, err)
	}
	if info, err := store.Stat(filepath.Join(root, "01_discover", "output", "findings.md")); err != nil || info.IsDir() {
		t.Fatalf("findings.md missing: %v", err)
	}
	if store.HasWorkerReceipt(e.fake, newID, "discover") {
		t.Fatalf("unmanaged discover records no receipt")
	}
	if !strings.Contains(filepath.ToSlash(discover.Text), "01_discover/output/findings.md") {
		t.Fatalf("discover text = %q", discover.Text)
	}

	e.runner.Reset()
	e.stagedRun(true)
	writeRun(t, store, filepath.Join(store.RunDir(runID), "cwd.txt"), t.TempDir())
	_, err = e.discover.Execute(ctx, endmin.DiscoverParams{Prompt: "Map it", Stage: "discover", RunID: runID}, nil)
	expectResultError(t, endmin.ToolResult{}, err, "This workflow run belongs to a different working directory.")
	writeRun(t, store, filepath.Join(store.RunDir(runID), "cwd.txt"), e.repo)
	discover, err = e.discover.Execute(ctx, endmin.DiscoverParams{Prompt: "Map it", Stage: "discover", RunID: runID}, nil)
	workerMust(t, err)
	scoutPath := filepath.Join(store.RunDir(runID), "01_research", "output", "scout.md")
	if discover.IsError || discover.Text != fmt.Sprintf("Endmin discover complete. Run ID: %s\nHandoff: %s", runID, scoutPath) {
		t.Fatalf("managed discover = %+v", discover)
	}
	if !store.HasWorkerReceipt(e.fake, runID, "discover") || !slices.Equal(store.ResearchInputs(e.fake, runID), []string{scoutPath}) {
		t.Fatalf("discover receipt missing")
	}
	if prompt := e.lastLLMPrompt(); !strings.Contains(prompt, "Stage contract (follow the worker instructions only; endmin-cli handles approvals and saves your response):\nDISCOVER CONTRACT.") || strings.Contains(prompt, "Implementation handoff") {
		t.Fatalf("discover task = %q", prompt)
	}
	if info, err := store.Stat(scoutPath); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("scout.md mode: %v %v", info, err)
	}

	big, err := e.discover.Execute(ctx, endmin.DiscoverParams{Prompt: "Big", Model: "zai/glm-5.3-flash"}, nil)
	workerMust(t, err)
	if big.IsError || big.Details["model"] != "zai/glm-5.3-flash" {
		t.Fatalf("forced glm = %+v", big)
	}
}

func TestDiscoverWorkerHandoffTruncation(t *testing.T) {
	e := workerNewEnv(t)
	e.stagedRun(true)
	store := workflow.New(e.agentDir)
	e.set(func() {
		e.agyResponse = strings.Repeat("finding\n", 1000)
	})
	e.runner.Reset()
	result, err := e.discover.Execute(context.Background(), endmin.DiscoverParams{Prompt: "Review", Stage: "review", RunID: runID, ReviewPaths: []string{"retry.go"}}, nil)
	workerMust(t, err)
	if result.IsError {
		t.Fatalf("result = %+v", result)
	}
	content, err := store.ReadFile(filepath.Join(store.StageOutput(runID, 3), "review.md"))
	workerMust(t, err)
	if !strings.HasSuffix(string(content), "\n\n[Handoff truncated at 4 KiB.]\n") || len(content) > 4096 || len(content) < 4000 {
		t.Fatalf("truncated handoff = %d bytes", len(content))
	}
}

func TestGuardrails_ExecIdleTimeout(t *testing.T) {
	runner := endmin.ExecRunner{}
	ctx := context.Background()
	busy, err := runner.Run(ctx, "sh", []string{"-c", "for i in 1 2 3 4 5 6; do echo $i; sleep 0.15; done"}, endmin.RunOpts{Cwd: t.TempDir(), Timeout: 5 * time.Second, Idle: 400 * time.Millisecond, MaxBuffer: 1024}, nil)
	workerMust(t, err)
	if busy.Killed || busy.Code != 0 || busy.Stdout != "1\n2\n3\n4\n5\n6\n" {
		t.Fatalf("a process that keeps writing must outlive the idle window: %+v", busy)
	}

	started := time.Now()
	stalled, err := runner.Run(ctx, "sh", []string{"-c", "echo start; sleep 5"}, endmin.RunOpts{Cwd: t.TempDir(), Timeout: 10 * time.Second, Idle: 300 * time.Millisecond, MaxBuffer: 1024}, nil)
	workerMust(t, err)
	if !stalled.Killed || stalled.Code == 0 {
		t.Fatalf("a silent process must be killed after the idle window: %+v", stalled)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("idle kill took %s", elapsed)
	}

	started = time.Now()
	forkedStall, err := runner.Run(ctx, "sh", []string{"-c", "echo start; sleep 5; :"}, endmin.RunOpts{Cwd: t.TempDir(), Timeout: 10 * time.Second, Idle: 300 * time.Millisecond, MaxBuffer: 1024}, nil)
	workerMust(t, err)
	if !forkedStall.Killed || forkedStall.Code == 0 {
		t.Fatalf("a forked child must not outlive the idle window: %+v, want killed with nonzero code", forkedStall)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("idle process group kill took %s", elapsed)
	}

	started = time.Now()
	capped, err := runner.Run(ctx, "sh", []string{"-c", "while true; do echo x; sleep 0.05; done"}, endmin.RunOpts{Cwd: t.TempDir(), Timeout: 400 * time.Millisecond, Idle: 300 * time.Millisecond, MaxBuffer: 1 << 20}, nil)
	workerMust(t, err)
	if !capped.Killed || time.Since(started) > 3*time.Second {
		t.Fatalf("the overall timeout must still cap an active process: %+v", capped)
	}
}

type scopeTurnCall struct {
	stage    string
	contract string
	summary  string
}

type fakeScopeTurn struct {
	mu     sync.Mutex
	drift  bool
	reason string
	err    error
	calls  []scopeTurnCall
}

func (f *fakeScopeTurn) Turn(_ context.Context, stage, contract, summary string) (bool, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, scopeTurnCall{stage: stage, contract: contract, summary: summary})
	if f.err != nil {
		return true, "", f.err
	}
	return !f.drift, f.reason, nil
}

func (f *fakeScopeTurn) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeScopeTurn) lastCall() scopeTurnCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		return scopeTurnCall{}
	}
	return f.calls[len(f.calls)-1]
}

func (f *fakeScopeTurn) setDrift(drift bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.drift = drift
}

func (e *env) scopeTurnEnv(turn endmin.ScopeTurn, mode string, every int) {
	e.t.Helper()
	models := e.withLLM(testkit.TestPrefs())
	models.Scope = &spec.ScopeConfig{Mode: mode, EveryTurns: every}
	e.engine = endmin.New(e.fake, e.runner, llm.DefaultDoer(), endmin.Config{
		AgentDir:  e.agentDir,
		Models:    models,
		ScopeTurn: turn,
	})
}

func (e *env) scopeCall(path string) *workflow.Block {
	e.t.Helper()
	block, _ := e.engine.OnToolCall(e.ctx, endmin.ToolCallEvent{ToolName: endmin.ToolWorkflowLs, Input: map[string]any{"path": path}})
	return block
}

func (e *env) scopeCallID(path, id string) *workflow.Block {
	e.t.Helper()
	block, _ := e.engine.OnToolCall(e.ctx, endmin.ToolCallEvent{ID: id, ToolName: endmin.ToolWorkflowLs, Input: map[string]any{"path": path}})
	return block
}

func (e *env) scopeUsage() {
	e.t.Helper()
	e.engine.OnUsage(e.ctx, endmin.UsageEvent{PromptTokens: 10, CompletionTokens: 5})
}

func (e *env) scopeCheck(n int) *workflow.Block {
	e.t.Helper()
	e.scopeCall(fmt.Sprintf("./pre%d", n))
	e.scopeUsage()
	return e.scopeCall(fmt.Sprintf("./post%d", n))
}

func TestScopeTurnIsSkippedWhenOff(t *testing.T) {
	e := newEnv(t)
	turn := &fakeScopeTurn{drift: true, reason: "edits project source"}
	e.scopeTurnEnv(turn, spec.ScopeOff, 1)
	e.startResearch(startPrompt)
	before := len(e.messages())
	for i := range 8 {
		e.scopeUsage()
		if block := e.scopeCall(fmt.Sprintf("./p%d", i)); block != nil {
			t.Fatalf("off mode blocked a call: %+v", block)
		}
	}
	if turn.count() != 0 {
		t.Fatalf("checks = %d, want 0", turn.count())
	}
	if got := len(e.messages()); got != before {
		t.Fatalf("messages = %d, want %d", got, before)
	}
}

func TestScopeTurnCountsDuplicateCallsOnce(t *testing.T) {
	e := newEnv(t)
	turn := &fakeScopeTurn{}
	e.scopeTurnEnv(turn, spec.ScopeWarn, 1)
	e.startResearch(startPrompt)
	e.scopeCall("./a")
	e.scopeCall("./a")
	e.scopeUsage()
	if turn.count() != 0 {
		t.Fatalf("checks = %d, want 0 before the next call", turn.count())
	}
	e.scopeCall("./a")
	if turn.count() != 0 {
		t.Fatalf("a repeated call must not spend the due check: checks = %d", turn.count())
	}
	e.scopeCall("./b")
	if turn.count() != 1 {
		t.Fatalf("checks = %d, want 1", turn.count())
	}
	if summary := turn.lastCall().summary; strings.Count(summary, `"path":"./a"`) != 1 {
		t.Fatalf("summary = %q, want the repeated call once", summary)
	}
	e.scopeUsage()
	e.scopeCall("./c")
	if turn.count() != 2 {
		t.Fatalf("checks = %d, want 2", turn.count())
	}
}

func TestScopeTurnCountsCallsWithDistinctIDs(t *testing.T) {
	e := newEnv(t)
	turn := &fakeScopeTurn{}
	e.scopeTurnEnv(turn, spec.ScopeWarn, 1)
	e.startResearch(startPrompt)
	e.scopeCallID("./a", "x1")
	e.scopeCallID("./a", "x2")
	e.scopeUsage()
	e.scopeCall("./b")
	if turn.count() != 1 {
		t.Fatalf("checks = %d, want 1", turn.count())
	}
	if summary := turn.lastCall().summary; strings.Count(summary, `"path":"./a"`) != 2 {
		t.Fatalf("summary = %q, want both calls", summary)
	}
}

func TestScopeTurnCountsCallsWithTheSameIDOnce(t *testing.T) {
	e := newEnv(t)
	turn := &fakeScopeTurn{}
	e.scopeTurnEnv(turn, spec.ScopeWarn, 1)
	e.startResearch(startPrompt)
	e.scopeCallID("./a", "x1")
	e.scopeCallID("./a", "x1")
	e.scopeUsage()
	e.scopeCall("./b")
	if turn.count() != 1 {
		t.Fatalf("checks = %d, want 1", turn.count())
	}
	if summary := turn.lastCall().summary; strings.Count(summary, `"path":"./a"`) != 1 {
		t.Fatalf("summary = %q, want the repeated id once", summary)
	}
}

func TestScopeTurnCountsCallsWithoutIDsOnce(t *testing.T) {
	e := newEnv(t)
	turn := &fakeScopeTurn{}
	e.scopeTurnEnv(turn, spec.ScopeWarn, 1)
	e.startResearch(startPrompt)
	e.scopeCall("./a")
	e.scopeCall("./a")
	e.scopeUsage()
	e.scopeCall("./b")
	if turn.count() != 1 {
		t.Fatalf("checks = %d, want 1", turn.count())
	}
	if summary := turn.lastCall().summary; strings.Count(summary, `"path":"./a"`) != 1 {
		t.Fatalf("summary = %q, want the repeated call once", summary)
	}
}

func TestScopeTurnCountsToolUsingTurns(t *testing.T) {
	e := newEnv(t)
	turn := &fakeScopeTurn{}
	e.scopeTurnEnv(turn, spec.ScopeWarn, 2)
	e.startResearch(startPrompt)
	e.scopeUsage()
	e.scopeUsage()
	if turn.count() != 0 {
		t.Fatalf("turns without tool calls spent the interval: checks = %d", turn.count())
	}
	e.scopeCall("./a")
	e.scopeUsage()
	e.scopeUsage()
	if turn.count() != 0 {
		t.Fatalf("checks = %d, want 0 before the interval", turn.count())
	}
	e.scopeCall("./b")
	e.scopeUsage()
	if turn.count() != 0 {
		t.Fatalf("the check must wait for the next call: checks = %d", turn.count())
	}
	e.scopeCall("./c")
	if turn.count() != 1 {
		t.Fatalf("checks = %d, want 1", turn.count())
	}
	call := turn.lastCall()
	if call.stage != "research" {
		t.Fatalf("stage = %q, want research", call.stage)
	}
	if !strings.Contains(call.contract, workflow.Stages[workflow.StageResearch].Label) {
		t.Fatalf("contract = %q, want the research contract", call.contract)
	}
	for _, want := range []string{`"path":"./a"`, `"path":"./b"`, `"path":"./c"`} {
		if !strings.Contains(call.summary, want) {
			t.Fatalf("summary = %q, want %q", call.summary, want)
		}
	}
}

func TestScopeTurnFallsBackToToolCalls(t *testing.T) {
	e := newEnv(t)
	turn := &fakeScopeTurn{}
	e.scopeTurnEnv(turn, spec.ScopeWarn, 1)
	e.startResearch(startPrompt)
	for i := range 3 {
		e.scopeCall(fmt.Sprintf("./p%d", i))
	}
	if turn.count() != 0 {
		t.Fatalf("checks = %d, want 0 before the fallback turn", turn.count())
	}
	e.scopeCall("./p3")
	if turn.count() != 1 {
		t.Fatalf("checks = %d, want 1 after four distinct calls", turn.count())
	}
}

func TestScopeTurnWarnsAndSteersOnDrift(t *testing.T) {
	e := newEnv(t)
	turn := &fakeScopeTurn{drift: true, reason: "edits the project source in Design"}
	e.scopeTurnEnv(turn, spec.ScopeWarn, 1)
	id := e.startResearch(startPrompt)
	if block := e.scopeCheck(1); block != nil {
		t.Fatalf("warn mode must not block a call: %+v", block)
	}
	if st := e.readState(id); st.Revises != 0 {
		t.Fatalf("revises = %d, want 0", st.Revises)
	}
	if turn.count() != 1 {
		t.Fatalf("checks = %d, want 1", turn.count())
	}
	label := workflow.Stages[workflow.StageResearch].Label
	e.expectNotify("warning", fmt.Sprintf(workflow.NotifyScopeDriftFmt, label, turn.reason))
	last := e.lastMessage()
	if last.Opts.DeliverAs != endmin.DeliverAsSteer {
		t.Fatalf("message = %+v, want a steer", last)
	}
	if !strings.Contains(last.Text, fmt.Sprintf(workflow.ErrScopeDriftFmt, label, turn.reason)) {
		t.Fatalf("steer = %q, want the stage and the reason", last.Text)
	}
}

func TestScopeTurnEnforcesAfterTwoConsecutiveDrifts(t *testing.T) {
	e := newEnv(t)
	turn := &fakeScopeTurn{drift: true, reason: "rewrites the plan in Execute"}
	e.scopeTurnEnv(turn, spec.ScopeEnforce, 1)
	id := e.startResearch(startPrompt)
	label := workflow.Stages[workflow.StageResearch].Label
	if block := e.scopeCheck(1); block != nil {
		t.Fatalf("the first drift must steer, not block: %+v", block)
	}
	if st := e.readState(id); st.Revises != 0 {
		t.Fatalf("revises after one drift = %d, want 0", st.Revises)
	}
	if last := e.lastMessage(); last.Opts.DeliverAs != endmin.DeliverAsSteer {
		t.Fatalf("first drift message = %+v, want a steer", last)
	}
	block := e.scopeCheck(2)
	if block == nil || !block.Block {
		t.Fatalf("the second consecutive drift = %+v, want a block", block)
	}
	if st := e.readState(id); st.Revises != 1 {
		t.Fatalf("state after two drifts = %+v, want one revise", st)
	}
	last := e.lastMessage()
	if !strings.Contains(last.Text, fmt.Sprintf(workflow.ReviseHeadFmt, label, turn.reason)) {
		t.Fatalf("revise message = %q", last.Text)
	}
	e.expectNotify("warning", fmt.Sprintf(workflow.NotifyScopeDriftFmt, label, turn.reason))
}

func TestScopeTurnResetsDriftOnInScopeVerdict(t *testing.T) {
	e := newEnv(t)
	turn := &fakeScopeTurn{drift: true, reason: "advances the stage early"}
	e.scopeTurnEnv(turn, spec.ScopeEnforce, 1)
	id := e.startResearch(startPrompt)
	if block := e.scopeCheck(1); block != nil {
		t.Fatalf("the first drift must steer: %+v", block)
	}
	turn.setDrift(false)
	if block := e.scopeCheck(2); block != nil {
		t.Fatalf("an in-scope verdict must pass: %+v", block)
	}
	if st := e.readState(id); st.Revises != 0 {
		t.Fatalf("revises after the reset = %d, want 0", st.Revises)
	}
	turn.setDrift(true)
	if block := e.scopeCheck(3); block != nil {
		t.Fatalf("the drift counter must reset after an in-scope verdict: %+v", block)
	}
	if block := e.scopeCheck(4); block == nil {
		t.Fatal("the second drift after the reset must revise")
	}
	if st := e.readState(id); st.Revises != 1 {
		t.Fatalf("revises = %d, want 1", st.Revises)
	}
	if turn.count() != 4 {
		t.Fatalf("checks = %d, want 4", turn.count())
	}
}

func TestScopeTurnErrorsLeaveTheAgentAlone(t *testing.T) {
	e := newEnv(t)
	turn := &fakeScopeTurn{err: context.DeadlineExceeded}
	e.scopeTurnEnv(turn, spec.ScopeWarn, 1)
	e.startResearch(startPrompt)
	before := len(e.messages())
	if block := e.scopeCheck(1); block != nil {
		t.Fatalf("a failed check must not steer: %+v", block)
	}
	if len(e.fake.Notifies) != 0 {
		t.Fatalf("notifies = %+v, want none", e.fake.Notifies)
	}
	if got := len(e.messages()); got != before {
		t.Fatalf("messages = %d, want %d", got, before)
	}
	if !slices.Equal(e.eventKinds(), []string{}) {
		t.Fatalf("events = %v, want none", e.eventKinds())
	}
}

func TestEngineWalksTheConfiguredChains(t *testing.T) {
	e := newEnv(t)
	cfg := testkit.TestPrefs()
	chained := endmin.New(e.fake, e.runner, llm.DefaultDoer(), endmin.Config{AgentDir: e.agentDir, Models: e.withLLM(cfg)})
	run := e.store.RunDir("run-escal")
	must(t, e.store.WriteFile(filepath.Join(run, "cwd.txt"), []byte(e.project+"\n"), 0o600))
	must(t, e.store.WriteFile(filepath.Join(run, "task.md"), []byte("Fix retry\n"), 0o600))
	params := json.RawMessage(`{"prompt":"Only step 1","runId":"run-escal"}`)

	first, err := chained.Execute(e.ctx, endmin.ToolImplementWorkerName, "call-1", params, nil)
	must(t, err)
	if first.IsError || first.Details["model"] != "antigravity/gemini-4-carbon-medium" {
		t.Fatalf("implement = %+v, want the configured chain head", first)
	}
	if _, routed := first.Details["router"]; routed {
		t.Fatalf("the implementer must not route: %+v", first)
	}
	second, err := chained.Execute(e.ctx, endmin.ToolImplementWorkerName, "call-2", params, nil)
	must(t, err)
	if second.IsError || second.Details["model"] != "antigravity/gemini-4-carbon-medium" {
		t.Fatalf("implement again = %+v", second)
	}

	scout, err := chained.Execute(e.ctx, endmin.ToolDiscoverWorkerName, "call-3", json.RawMessage(`{"prompt":"Map the chained engine"}`), nil)
	must(t, err)
	if scout.IsError || scout.Details["model"] != "zai/glm-5.3-flash" {
		t.Fatalf("chained discovery = %+v, want the configured scout chain head", scout)
	}
	if _, routed := scout.Details["router"]; routed {
		t.Fatalf("the scout must not route: %+v", scout)
	}
	if len(e.fake.SetModels) != 0 {
		t.Fatalf("model picking must never switch the primary model: %v", e.fake.SetModels)
	}

	plain, err := e.engine.Execute(e.ctx, endmin.ToolImplementWorkerName, "call-4", params, nil)
	must(t, err)
	if plain.IsError || plain.Details["model"] != "antigravity/gemini-4-carbon-medium" {
		t.Fatalf("the default engine must use the same chain: %+v", plain)
	}
}

func TestStagePreset(t *testing.T) {
	for _, provider := range []string{"deepseek", "anthropic"} {
		t.Run(provider, func(t *testing.T) {
			e := newEnv(t)
			id := "deepseek-reasoner"
			if provider == "anthropic" {
				id = "claude"
			}
			e.fake.SetCurrentModel(&spec.Current{Provider: provider, ID: id})
			p := testkit.TestPrefs().PresetFor(provider, id)
			_, err := e.execute("workflow_start", `{"stage":" Design ","task":"task","context":"findings"}`)
			if provider == "anthropic" {
				if err == nil {
					t.Fatal("accepted padded stage")
				}
				_, err = e.execute("workflow_start", `{"stage":"design","task":"task","context":"findings"}`)
			}
			must(t, err)
			e.settle()
			must(t, e.engine.RunCommand(e.ctx, "workflow", ""))
			e.beginStage()
			run := e.runID()
			tail := strings.Join(append([]string{workflow.KickoffTail}, p.KickoffExtra...), " ")
			if !strings.HasSuffix(e.lastMessage().Text, tail) {
				t.Fatal(e.lastMessage())
			}
			base := len(e.messages())
			wantNudges := 2
			wantText := e.repairMessage()
			for range wantNudges {
				e.settle()
				e.expectMessage(wantText, false)
			}
			e.settle()
			e.expectMessage("/workflow-next --auto", true)
			if len(e.messages()) != base+wantNudges+1 {
				t.Fatal(e.messages()[base:])
			}
			if st := e.readState(run); st.Outcome != workflow.OutcomeBlocked {
				t.Fatalf("state after the repair budget = %+v", st)
			}
			_, err = e.execute("workflow_control", `{"action":"Pause"}`)
			if provider == "anthropic" {
				if err == nil {
					t.Fatal("accepted Pause")
				}
			} else {
				must(t, err)
			}
			_, err = e.execute("workflow_handoff", `{"markdown":"result","outcome":"bogus"}`)
			expectError(t, err, workflow.ErrOutcomeInvalid)
			_, err = e.execute("workflow_handoff", `{"markdown":"result","outcome":"Blocked "}`)
			if provider == "anthropic" {
				expectError(t, err, workflow.ErrOutcomeInvalid)
			} else {
				must(t, err)
				if e.readState(run).Outcome != workflow.OutcomeBlocked {
					t.Fatal(e.readState(run))
				}
			}
		})
	}
}

func TestCustomIntentAndNoNudges(t *testing.T) {
	cfg := testkit.TestPrefs()
	cfg.Presets = []spec.Preset{{Name: "custom", Match: []string{"*"}, MaxNudges: new(0), IntentVerbs: []string{"harden"}}}
	e := newEnvWithModels(t, cfg)
	res := e.engine.OnInput(e.ctx, endmin.InputEvent{Text: "harden the auth middleware against replay attacks", Source: "interactive"})
	if res.Action != endmin.InputHandled || res.SendAfter == nil {
		t.Fatal(res)
	}
	must(t, e.engine.RunCommand(e.ctx, "workflow", ""))
	e.beginStage()
	base := len(e.messages())
	e.settle()
	if len(e.messages()) != base+1 {
		t.Fatal(e.lastMessage())
	}
	e.expectMessage("/workflow-next --auto", true)
	st := e.readState(e.runID())
	if st.Outcome != workflow.OutcomeBlocked {
		t.Fatalf("state = %+v, want a synthetic blocked handoff", st)
	}
	if got := e.readFile(e.store.ArtifactPath(e.runID(), workflow.StageResearch)); !strings.Contains(got, endmin.SyntheticBlockedBody) {
		t.Fatalf("research.md = %q", got)
	}
}

const (
	agyFiller = `{"event":"step_update","step_update":{"step_type":"agent_response","state":"ACTIVE","text_delta":"x"}}` + "\n"
	agyReview = "## Verdict\napprove\n\n## Findings\ndone after overflow\n"
	agyImpl   = "## Changes\ndone after overflow\n\n## Checks\nnone\n"
	overflowN = 200
)

func linesOf(stream string) []string {
	return strings.Split(strings.TrimSuffix(stream, "\n"), "\n")
}

type streamRunner struct {
	inner  endmin.Runner
	match  func(call Call) bool
	lines  []string
	result endmin.Result
}

func (r *streamRunner) Run(ctx context.Context, name string, args []string, opts endmin.RunOpts, onLine func(string)) (endmin.Result, error) {
	call := Call{Name: name, Args: slices.Clone(args), Opts: opts}
	if r.match == nil || !r.match(call) {
		if r.inner == nil {
			return endmin.Result{}, nil
		}
		return r.inner.Run(ctx, name, args, opts, onLine)
	}
	if onLine != nil {
		for _, line := range r.lines {
			onLine(line)
		}
	}
	return r.result, nil
}

func TestAgyReviewOutputOverflowKeepsFinalAnswer(t *testing.T) {
	e := workerNewEnv(t)
	run := e.stagedRun(true)
	store := workflow.New(e.agentDir)
	ctx := context.Background()
	filler := strings.Repeat(agyFiller, overflowN)
	reviewFinal := fmt.Sprintf(`{"event":"result","result":{"status":"SUCCESS","response":%q}}`, agyReview+"\nOUTCOME: approve")
	sr := &streamRunner{
		inner:  e.runner,
		match:  isWorker("agy"),
		lines:  append(linesOf(filler), reviewFinal),
		result: endmin.Result{Stdout: filler, Truncated: true},
	}
	deps := e.deps(testkit.TestPrefs())
	deps.Runner, deps.Store = sr, store
	discover := endmin.NewDiscoverWorker(deps)

	review, err := discover.Execute(ctx, reviewParams("retry.go"), nil)
	workerMust(t, err)
	reviewPath := filepath.Join(run, "04_execute", "output", "review.md")
	content, err := store.ReadFile(reviewPath)
	workerMust(t, err)
	if review.IsError || review.Details["truncated"] != true || review.Text != fmt.Sprintf("Endmin review complete. Run ID: %s\nHandoff: %s", runID, reviewPath) || string(content) != agyReview {
		t.Fatalf("staged review = %+v, artifact = %q", review, content)
	}
	if !store.HasWorkerReceipt(e.fake, runID, "review") {
		t.Fatalf("expected a review receipt")
	}

	sr.lines = nil
	sr.result = endmin.Result{Stdout: filler + reviewFinal + "\n", Truncated: true}
	standalone, err := discover.Execute(ctx, standaloneParams(), nil)
	workerMust(t, err)
	if standalone.IsError || standalone.Details["truncated"] != true || !strings.HasPrefix(standalone.Text, agyReview+"Activity log: ") {
		t.Fatalf("standalone review = %+v", standalone)
	}
}

func TestImplementerOutputOverflowKeepsFinalAnswer(t *testing.T) {
	ctx := context.Background()
	agyEdits := []string{
		`{"event":"step_update","step_update":{"step_type":"tool","state":"DONE","tool_name":"write_file"}}`,
		`{"event":"step_update","step_update":{"step_type":"tool","state":"DONE","tool_name":"replace_file_content"}}`,
		`{"event":"step_update","step_update":{"step_type":"tool","state":"ERROR","tool_name":"write_file"}}`,
		`{"event":"step_update","step_update":{"step_type":"tool","state":"DONE","tool_name":"view_file"}}`,
	}
	cases := []struct {
		name   string
		model  string
		events []string
		final  string
		text   string
		stream bool
	}{
		{"agy streamed", "antigravity/gemini-4-carbon-medium", agyEdits, "## Changes\ndone after overflow\n\n## Checks\nnone\n\nOUTCOME: done", agyImpl, true},
		{"agy stdout tail", "antigravity/gemini-4-carbon-medium", agyEdits, "## Changes\ndone after overflow\n\n## Checks\nnone\n\nOUTCOME: done", agyImpl, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			filler := strings.Repeat(agyFiller, overflowN)
			sr := &streamRunner{match: isWorker("agy")}
			var feed *endmin.Feed
			final := fmt.Sprintf(`{"event":"result","result":{"status":"SUCCESS","response":%q}}`, tc.final)
			if tc.stream {
				sr.lines = append(linesOf(filler), slices.Clone(tc.events)...)
				sr.lines = append(sr.lines, final)
				sr.result = endmin.Result{Stdout: filler, Truncated: true}
				feed = endmin.CreateFeed(nil, endmin.NewWidgets(), "Implementer x", filepath.Join(t.TempDir(), "implement.log"), nil)
			} else {
				sr.result = endmin.Result{Stdout: filler + strings.Join(tc.events, "\n") + "\n" + final + "\n", Truncated: true}
			}
			result, err := endmin.RunImplementer(ctx, sr, endmin.WorkerConfig{}, nil, endmin.ImplementInput{Key: tc.model, Prompt: "prompt", Cwd: "/cwd", Feed: feed})
			if feed != nil {
				feed.Finish(endmin.FeedDone)
			}
			workerMust(t, err)
			if !result.OK || result.Killed || strings.TrimSpace(result.Text) != strings.TrimSpace(tc.text) || result.Error != "" {
				t.Fatalf("result = %+v", result)
			}
		})
	}
}

func isWorker(names ...string) func(call Call) bool {
	return func(call Call) bool {
		if !slices.Contains(names, call.Name) {
			return false
		}
		return call.Name != "agy" || (len(call.Args) > 0 && call.Args[0] != "usage")
	}
}
