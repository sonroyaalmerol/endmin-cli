package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/ops"
)

// TestEveryPromptStatesOnlyWhatTheCodeDecides: core links every workflow
// type, so here every prompt meets every fact the code registers.
func TestEveryPromptStatesOnlyWhatTheCodeDecides(t *testing.T) {
	sources := harnessSources()
	if len(sources) == 0 {
		t.Fatal("no prompt is registered")
	}
	for _, problem := range sourceProblems(sources) {
		t.Error(problem)
	}
}

var testSources sync.Map

func testSource(t *testing.T, name, text string, keys ...string) *prompt.Source {
	t.Helper()
	source := prompt.New(name, text, keys...)
	testSources.Store(source, nil)
	return source
}

func isTestSource(source *prompt.Source) bool {
	_, made := testSources.Load(source)
	return made
}

func harnessSources() []*prompt.Source {
	return slices.DeleteFunc(prompt.Sources(), isTestSource)
}

func sourceProblems(sources []*prompt.Source) []string {
	var problems []string
	for _, source := range sources {
		if _, err := source.Render(); err != nil {
			problems = append(problems, err.Error())
		}
		problems = append(problems, source.Check()...)
	}
	return problems
}

func TestAnUntrackedSourceNamedLikeATestSourceIsStillChecked(t *testing.T) {
	production := prompt.New("test/production", "Wait 5 seconds.")
	t.Cleanup(func() { testSources.Store(production, nil) })
	problems := sourceProblems(harnessSources())
	if !slices.ContainsFunc(problems, func(problem string) bool { return strings.HasPrefix(problem, "test/production ") }) {
		t.Fatalf("problems = %q; want one for test/production, only its name looks like a test's", problems)
	}
}

func TestASourceATestMadeIsNotCheckedAsAHarnessPrompt(t *testing.T) {
	made := testSource(t, "test/made", "Wait 5 seconds.")
	if slices.Contains(harnessSources(), made) {
		t.Fatal("harness sources hold a source a test made; want it left out, it breaks the rules on purpose")
	}
}

// TestEveryOfferedToolIsKnownToPrompts: a tool a session can be offered is
// one prompts can name, so renaming or adding one reaches them.
func TestEveryOfferedToolIsKnownToPrompts(t *testing.T) {
	for _, typ := range builtinTypes {
		desc := typ.Describe(spec.ModelConfig{})
		known, _ := adapter.DescribedToolSets(desc)
		if typ.ToolSets != nil {
			known, _ = typ.ToolSets(desc)
		}
		for _, name := range known {
			if !prompt.IsTool(name) {
				t.Errorf("the %s workflow offers %q, which no package registers with prompt.Tools", typ.Name, name)
			}
		}
	}
}

func TestEveryModePromptNamesOnlyToolsItsSessionIsOffered(t *testing.T) {
	for _, typ := range builtinTypes {
		for _, problem := range unofferedToolNames(typ, servedTools(t, typ.Name)) {
			t.Error(problem)
		}
	}
}

func TestAServedToolsDescriptionNamingAnUnofferedToolFails(t *testing.T) {
	typ := adapter.Type{Name: "test", Describe: func(spec.ModelConfig) adapter.Description { return adapter.Description{} }}
	served := []mcp.Tool{{Name: WaitToolName, Description: "Wait for `grep_search`."}}
	if problems := unofferedToolNames(typ, served); len(problems) != 1 {
		t.Fatalf("problems = %q; want one, for grep_search named by the served tool", problems)
	}
}

func TestAnOpsSessionsScriptToolDoesNotOfferToRunPrograms(t *testing.T) {
	if got := servedDescription(t, ops.Name, toolloop.RunScriptToolName); strings.Contains(got, "run(argv") {
		t.Fatalf("description = %q; want no run(argv...), an ops session refuses programs", got)
	}
}

func TestACodingSessionsScriptToolOffersToRunPrograms(t *testing.T) {
	if got := servedDescription(t, TypeCoding, toolloop.RunScriptToolName); !strings.Contains(got, "run(argv") {
		t.Fatalf("description = %q; want run(argv...), a coding session runs programs in Execute", got)
	}
}

func TestAnOpsTechniciansScriptToolDoesNotOfferToRunPrograms(t *testing.T) {
	scopes := promptScopesOf(t, ops.Type())
	if len(scopes) == 0 {
		t.Fatal("ops has no prompt scopes; want its technician's tools checked")
	}
	i := slices.IndexFunc(scopes[0].Tools, func(tool llm.ToolSpec) bool { return tool.Name == toolloop.RunScriptToolName })
	if i < 0 {
		t.Fatal("a technician is not offered run_script; want it, so its description can be checked")
	}
	if got := scopes[0].Tools[i].Description.String(); strings.Contains(got, "run(argv") {
		t.Fatalf("description = %q; want no run(argv...), a technician has no program runner", got)
	}
}

func servedDescription(t *testing.T, typeName, name string) string {
	t.Helper()
	served := servedTools(t, typeName)
	i := slices.IndexFunc(served, func(tool mcp.Tool) bool { return tool.Name == name })
	if i < 0 {
		t.Fatalf("a %s session is not served %s; want it, so its description can be checked", typeName, name)
	}
	return served[i].Description
}

func TestAPromptNamingAWorkspaceToolTheTypeIsNotOfferedFails(t *testing.T) {
	ops := testSource(t, "test/ops", `Use {{tool "read_file"}} to look.`)
	typ := adapter.Type{Name: "ops", Prompt: ops.Text(), Describe: func(spec.ModelConfig) adapter.Description { return adapter.Description{} }}
	if problems := unofferedToolNames(typ, nil); len(problems) != 1 {
		t.Fatalf("problems = %q; want one, for read_file, which the type is not offered", problems)
	}
}

func TestAPromptArgumentOfAnUnofferedToolFails(t *testing.T) {
	ops := testSource(t, "test/ops", `Set {{arg "read_file" "path" "x"}} first.`)
	typ := adapter.Type{Name: "ops", Prompt: ops.Text(), Describe: func(spec.ModelConfig) adapter.Description { return adapter.Description{} }}
	if problems := unofferedToolNames(typ, nil); len(problems) != 1 {
		t.Fatalf("problems = %q; want one, for read_file, whose argument the type is not offered", problems)
	}
}

func TestAnOfferedToolsPromptNamingAnUnofferedToolFails(t *testing.T) {
	tool := testSource(t, "test/tool", `Use {{tool "grep_search"}} first.`)
	typ := adapter.Type{Name: "test", Tools: []string{"lend"}, Describe: func(spec.ModelConfig) adapter.Description {
		return adapter.Description{Tools: []adapter.ToolSpec{{Name: "lend", Prompt: tool.Text()}}}
	}}
	if problems := unofferedToolNames(typ, nil); len(problems) != 1 {
		t.Fatalf("problems = %q; want one, for grep_search named by the offered tool lend", problems)
	}
}

func TestAnOfferedToolsDescriptionNamingAnUnofferedToolFails(t *testing.T) {
	description := testSource(t, "test/description", `Use {{tool "grep_search"}} first.`)
	typ := adapter.Type{Name: "test", Tools: []string{"lend"}, Describe: func(spec.ModelConfig) adapter.Description {
		return adapter.Description{Tools: []adapter.ToolSpec{{Name: "lend", Description: description.Text()}}}
	}}
	if problems := unofferedToolNames(typ, nil); len(problems) != 1 {
		t.Fatalf("problems = %q; want one, for grep_search named by the description of the offered tool lend", problems)
	}
}

func TestEveryBuiltinToolDescriptionUsesPromptSource(t *testing.T) {
	var hosted []llm.ToolSpec
	for _, typ := range buildTypes() {
		for _, tool := range typ.Describe(spec.ModelConfig{}).Tools {
			hosted = append(hosted, llm.ToolSpec{Name: typ.Name + "/" + tool.Name, Description: tool.Description})
		}
	}
	checkDescriptionSources(t, "a built-in workflow", hosted)
	for _, typ := range []adapter.Type{coding.Type(), ops.Type()} {
		var specs []llm.ToolSpec
		for _, scope := range promptScopesOf(t, typ) {
			specs = append(specs, scope.Tools...)
		}
		checkDescriptionSources(t, "a prompt scope of the "+typ.Name+" workflow", specs)
	}
	workspace, err := toolloop.WorkspaceTools(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var specs []llm.ToolSpec
	for _, tool := range workspace {
		specs = append(specs, tool.ToolSpec)
	}
	checkDescriptionSources(t, "the workspace", specs)
}

func checkDescriptionSources(t *testing.T, offeredBy string, tools []llm.ToolSpec) {
	t.Helper()
	described := 0
	for _, tool := range tools {
		if tool.Description.Empty() {
			continue
		}
		described++
		if len(tool.Description.Sources()) == 0 {
			t.Errorf("%s describes %s with unchecked content; want a prompt.Source", offeredBy, tool.Name)
		}
	}
	if described == 0 {
		t.Errorf("%s has no described tool; want some, so their sources can be checked", offeredBy)
	}
}

func TestEveryWorkerAndStagePromptNamesOnlyOfferedTools(t *testing.T) {
	for _, name := range []string{TypeCoding, ops.Name} {
		if !slices.ContainsFunc(builtinTypes, func(typ adapter.Type) bool {
			return typ.Name == name && typ.PromptScopes != nil && len(promptScopesOf(t, typ)) > 0
		}) {
			t.Errorf("the %s workflow has no prompt scopes; want its worker prompts checked", name)
		}
	}
	for _, typ := range builtinTypes {
		if typ.PromptScopes == nil {
			continue
		}
		for _, problem := range unofferedScopeToolNames(t, typ, servedTools(t, typ.Name), lentToolNames(t, typ.Name)) {
			t.Error(problem)
		}
	}
}

func TestAWorkersToolDescriptionNamingAnUnofferedToolFails(t *testing.T) {
	typ := adapter.Type{Name: "test", PromptScopes: func(string) ([]adapter.PromptScope, error) {
		return []adapter.PromptScope{{Name: "worker", Offered: []string{"read_file"}, Tools: []llm.ToolSpec{{Name: "read_file", Description: prompt.Content("Use `grep_search`.")}}}}, nil
	}}
	if problems := unofferedScopeToolNames(t, typ, nil, nil); len(problems) != 1 {
		t.Fatalf("problems = %q; want one, for grep_search named by the worker's read_file", problems)
	}
}

func TestAWorkersToolDescriptionTakingAnUnofferedToolsArgumentFails(t *testing.T) {
	description := testSource(t, "test/argument", `Set {{arg "grep_search" "path"}} first.`)
	typ := adapter.Type{Name: "test", PromptScopes: func(string) ([]adapter.PromptScope, error) {
		return []adapter.PromptScope{{Name: "worker", Offered: []string{"read_file"}, Tools: []llm.ToolSpec{{Name: "read_file", Description: description.Text()}}}}, nil
	}}
	if problems := unofferedScopeToolNames(t, typ, nil, nil); len(problems) != 1 {
		t.Fatalf("problems = %q; want one, for grep_search, whose argument the worker's read_file description takes", problems)
	}
}

func TestAStagesToolDescriptionNamingAnUnofferedToolFails(t *testing.T) {
	typ := adapter.Type{Name: "test", Describe: func(spec.ModelConfig) adapter.Description { return adapter.Description{} }, PromptScopes: func(string) ([]adapter.PromptScope, error) {
		return []adapter.PromptScope{{Name: "stage", Offered: []string{"read_file"}, FromSession: true}}, nil
	}}
	served := []mcp.Tool{{Name: "read_file", Description: "Use `grep_search`."}}
	if problems := unofferedScopeToolNames(t, typ, served, nil); len(problems) != 1 {
		t.Fatalf("problems = %q; want one, for grep_search named by the stage's read_file", problems)
	}
}

func TestABareUnofferedToolNameInADescriptionIsReported(t *testing.T) {
	if problems := unofferedMentions("run_script", "Call grep_search, git_inspectors aside.", []string{"run_script"}); len(problems) != 1 {
		t.Fatalf("problems = %q; want one, for grep_search written without backticks", problems)
	}
}

func TestAToolAnotherWorkflowLendsCountsAsLent(t *testing.T) {
	lent := lentToolNames(t, TypeCoding)
	if !slices.Contains(lent, ops.TaskName) {
		t.Fatalf("lent = %v; want %s, which ops lends to a coding session", lent, ops.TaskName)
	}
	if slices.Contains(lent, coding.ToolImplementWorkerName) {
		t.Fatalf("lent = %v; want no %s, which the coding workflow owns", lent, coding.ToolImplementWorkerName)
	}
}

func TestAWorkerPromptNamingAnUnofferedToolFails(t *testing.T) {
	typ := workerReading(testSource(t, "test/worker", `Use {{tool "grep_search"}} first.`), "read_file")
	if problems := unofferedScopeToolNames(t, typ, nil, nil); len(problems) != 1 {
		t.Fatalf("problems = %q; want one, for grep_search, which the worker is not offered", problems)
	}
}

func TestAWorkerPromptArgumentOfAnUnofferedToolFails(t *testing.T) {
	typ := workerReading(testSource(t, "test/worker", `Set {{arg "grep_search" "path" "x"}} first.`), "read_file")
	if problems := unofferedScopeToolNames(t, typ, nil, nil); len(problems) != 1 {
		t.Fatalf("problems = %q; want one, for grep_search, whose argument the worker is not offered", problems)
	}
}

func TestAWorkerPromptNamingItsOfferedToolPasses(t *testing.T) {
	typ := workerReading(testSource(t, "test/worker", `Use {{tool "read_file"}} with {{arg "read_file" "path"}}.`), "read_file")
	if problems := unofferedScopeToolNames(t, typ, nil, nil); len(problems) != 0 {
		t.Fatalf("problems = %q; want none, the worker is offered read_file", problems)
	}
}

func workerReading(brief *prompt.Source, offered ...string) adapter.Type {
	return adapter.Type{Name: "test", PromptScopes: func(string) ([]adapter.PromptScope, error) {
		return []adapter.PromptScope{{Name: "worker", Prompt: brief.Text(), Offered: offered}}, nil
	}}
}

func TestTheOperatorsSystemPromptIsPassedOnUnrendered(t *testing.T) {
	const operator = `Keep {{tool "no_such_tool"}} as written.`
	fx := newFixture(t, func(opts *Options) {
		opts.AgentDir = t.TempDir()
		opts.SystemPrompt = operator
	})
	system := fx.host.driver.SystemPrompt()
	if got := system.String(); got != operator {
		t.Fatalf("system prompt = %q; want the operator's %q, untemplated", got, operator)
	}
	if sources := system.Sources(); len(sources) != 0 {
		t.Fatalf("system prompt has %d sources; want none, the harness did not write it", len(sources))
	}
}

func unofferedNames(text prompt.Text, offered []string) []string {
	var problems []string
	for _, source := range text.Sources() {
		named := source.Tools()
		for _, arg := range source.Args() {
			named = append(named, arg.Tool)
		}
		for _, name := range named {
			if !slices.Contains(offered, name) {
				problems = append(problems, fmt.Sprintf("prompt %s names %s", source.Name(), name))
			}
		}
	}
	return problems
}

func promptScopesOf(t *testing.T, typ adapter.Type) []adapter.PromptScope {
	t.Helper()
	if typ.PromptScopes == nil {
		return nil
	}
	scopes, err := typ.PromptScopes(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return scopes
}

func servedTools(t *testing.T, typeName string) []mcp.Tool {
	t.Helper()
	fx := newFixture(t, func(opts *Options) {
		opts.AgentDir = t.TempDir()
		opts.WorkflowType = typeName
	})
	return newBridgeHandler(fx.host).Tools()
}

var toolMentionRe = regexp.MustCompile("`([a-z]+)`|\\b([a-z]+(?:_[a-z]+)+)\\b")

func unofferedMentions(tool, description string, offered []string) []string {
	var problems []string
	for _, match := range toolMentionRe.FindAllStringSubmatch(description, -1) {
		if name := match[1] + match[2]; prompt.IsTool(name) && !slices.Contains(offered, name) {
			problems = append(problems, fmt.Sprintf("description of %s names %s", tool, name))
		}
	}
	return problems
}

func unofferedScopeToolNames(t *testing.T, typ adapter.Type, served []mcp.Tool, lent []string) []string {
	t.Helper()
	var problems []string
	for _, scope := range promptScopesOf(t, typ) {
		found := unofferedNames(scope.Prompt, scope.Offered)
		if scope.FromSession {
			offered := slices.Concat(scope.Offered, lent, []string{WaitToolName})
			for _, tool := range served {
				if slices.Contains(offered, tool.Name) {
					found = append(found, unofferedMentions(tool.Name, tool.Description, offered)...)
				}
			}
		} else {
			for _, tool := range scope.Tools {
				found = append(found, unofferedNames(tool.Description, scope.Offered)...)
				found = append(found, unofferedMentions(tool.Name, tool.Description.String(), scope.Offered)...)
			}
		}
		for _, problem := range found {
			problems = append(problems, fmt.Sprintf("the %s workflow's %s %s, which its reader is not offered", typ.Name, scope.Name, problem))
		}
	}
	return problems
}

func lentToolNames(t *testing.T, typeName string) []string {
	t.Helper()
	fx := newFixture(t, func(opts *Options) {
		opts.AgentDir = t.TempDir()
		opts.WorkflowType = typeName
	})
	return slices.DeleteFunc(slices.Clone(fx.host.driver.Tools()), func(name string) bool { return !fx.host.driver.Borrows(name) })
}

func unofferedToolNames(typ adapter.Type, served []mcp.Tool) []string {
	desc := typ.Describe(spec.ModelConfig{})
	known, _ := adapter.DescribedToolSets(desc)
	if typ.ToolSets != nil {
		known, _ = typ.ToolSets(desc)
	}
	offered := slices.Concat(known, typ.Tools, PassthroughToolNames, []string{WaitToolName})
	texts := []prompt.Text{typ.Prompt, bridgeGuidance.Text()}
	for _, tool := range desc.Tools {
		if slices.Contains(offered, tool.Name) {
			texts = append(texts, tool.Description, tool.Prompt)
		}
	}
	found := unofferedNames(prompt.Join(texts...), offered)
	for _, tool := range served {
		if slices.Contains(offered, tool.Name) {
			found = append(found, unofferedMentions(tool.Name, tool.Description, offered)...)
		}
	}
	var problems []string
	for _, problem := range found {
		problems = append(problems, fmt.Sprintf("the %s workflow %s, which its session is not offered", typ.Name, problem))
	}
	return problems
}

// TestEveryPromptArgumentFitsItsTool: an argument a prompt names is one the
// tool's schema has, and a value it gives is one the schema takes.
func TestEveryPromptArgumentFitsItsTool(t *testing.T) {
	for _, problem := range misfitArgs(schemaOwners(t, builtinTypes), harnessSources()) {
		t.Error(problem)
	}
}

func TestAPromptArgumentItsSchemaDoesNotTakeIsReported(t *testing.T) {
	for name, arg := range map[string]prompt.Arg{
		"an empty name":                  {Name: ""},
		"an unknown name":                {Name: "missing"},
		"an unknown nested name":         {Name: "options.missing"},
		"a path below a leaf":            {Name: "text.more"},
		"a value outside the enum":       {Name: "mode", Value: json.RawMessage(`"slow"`)},
		"an array for a string":          {Name: "text", Value: json.RawMessage(`[]`)},
		"nil for a string":               {Name: "text", Value: json.RawMessage(`nil`)},
		"a fraction for an integer":      {Name: "count", Value: json.RawMessage(`1.5`)},
		"a boolean for a union":          {Name: "either", Value: json.RawMessage(`true`)},
		"an object without required key": {Name: "options", Value: json.RawMessage(`{"depth":1}`)},
		"a value that is no JSON":        {Name: "text", Value: json.RawMessage(`word`)},
		"a wrong nested type":            {Name: "options", Value: json.RawMessage(`{"name":5}`)},
		"an unknown key and wrong type":  {Name: "options", Value: json.RawMessage(`{"name":5,"bogus":1}`)},
		"an unknown key":                 {Name: "options", Value: json.RawMessage(`{"name":"x","bogus":1}`)},
		"a nested value outside enum":    {Name: "options", Value: json.RawMessage(`{"name":"x","speed":"slow"}`)},
		"a nested object lacking a key":  {Name: "options", Value: json.RawMessage(`{"name":"x","inner":{}}`)},
		"a wrong array item":             {Name: "list", Value: json.RawMessage(`["x"]`)},
		"an unknown name in array items": {Name: "rows.missing"},
		"an array item value off enum":   {Name: "rows.status", Value: json.RawMessage(`"lost"`)},
	} {
		if misfit := argMisfit(fittingSchema, arg); misfit == "" {
			t.Errorf("%s passed; want it reported, the schema does not take it", name)
		}
	}
}

func TestAPromptArgumentItsSchemaTakesPasses(t *testing.T) {
	for name, arg := range map[string]prompt.Arg{
		"a name alone":                 {Name: "text"},
		"a nested name":                {Name: "options.depth"},
		"a value in the enum":          {Name: "mode", Value: json.RawMessage(`"fast"`)},
		"an array":                     {Name: "list", Value: json.RawMessage(`[1]`)},
		"a value in array items":       {Name: "rows.status", Value: json.RawMessage(`"done"`)},
		"a whole number for integer":   {Name: "count", Value: json.RawMessage(`2`)},
		"a whole number for number":    {Name: "ratio", Value: json.RawMessage(`2`)},
		"a fraction for number":        {Name: "ratio", Value: json.RawMessage(`1.5`)},
		"nil for a union with null":    {Name: "either", Value: json.RawMessage(`nil`)},
		"a string for a union":         {Name: "either", Value: json.RawMessage(`"x"`)},
		"an object with required keys": {Name: "options", Value: json.RawMessage(`{"name":"x"}`)},
		"a fitting nested object":      {Name: "options", Value: json.RawMessage(`{"name":"x","speed":"fast","inner":{"id":1}}`)},
		"an open object's extra key":   {Name: "open", Value: json.RawMessage(`{"bogus":1}`)},
	} {
		if misfit := argMisfit(fittingSchema, arg); misfit != "" {
			t.Errorf("%s was reported %s; want it to pass, the schema takes it", name, misfit)
		}
	}
}

func TestAPromptArgumentIsCheckedAgainstTheSchemaOfItsReader(t *testing.T) {
	brief := testSource(t, "test/reader", `Set {{arg "read_file" "path"}}.`)
	owners := []schemaOwner{
		{text: brief.Text(), schemas: map[string]json.RawMessage{"read_file": json.RawMessage(`{"properties":{"path":{}}}`)}},
		{schemas: map[string]json.RawMessage{"read_file": json.RawMessage(`{"properties":{"file":{}}}`)}},
	}
	if problems := misfitArgs(owners, []*prompt.Source{brief}); len(problems) != 0 {
		t.Fatalf("problems = %q; want none, the reader's schema has path though another one does not", problems)
	}
}

func TestAnUnreadPromptNamingAToolWithDifferingSchemasIsReported(t *testing.T) {
	unread := testSource(t, "test/unread", `Set {{arg "workflow_start" "task"}}.`)
	owners := []schemaOwner{
		{schemas: map[string]json.RawMessage{"workflow_start": json.RawMessage(`{"properties":{"task":{}}}`)}},
		{schemas: map[string]json.RawMessage{"workflow_start": json.RawMessage(`{"properties":{"task":{"type":"string"}}}`)}},
	}
	if problems := misfitArgs(owners, []*prompt.Source{unread}); len(problems) != 1 {
		t.Fatalf("problems = %q; want one, nothing says which workflow_start schema applies", problems)
	}
}

func TestAnUnreadPromptNamingAToolWithOneSchemaPasses(t *testing.T) {
	unread := testSource(t, "test/unread", `Set {{arg "workflow_start" "task"}}.`)
	schemas := map[string]json.RawMessage{"workflow_start": json.RawMessage(`{"properties":{"task":{}}}`)}
	owners := []schemaOwner{{schemas: schemas}, {schemas: schemas}}
	if problems := misfitArgs(owners, []*prompt.Source{unread}); len(problems) != 0 {
		t.Fatalf("problems = %q; want none, every owner has the same schema", problems)
	}
}

func TestAPromptArgumentOfAToolNothingDescribesIsReported(t *testing.T) {
	unread := testSource(t, "test/unread", `Set {{arg "workflow_start" "task"}}.`)
	if problems := misfitArgs(nil, []*prompt.Source{unread}); len(problems) != 1 {
		t.Fatalf("problems = %q; want one, no schema describes workflow_start", problems)
	}
}

var fittingSchema = json.RawMessage(`{"type":"object","properties":{
	"text":{"type":"string"},
	"mode":{"type":"string","enum":["fast"]},
	"list":{"type":"array","items":{"type":"integer"}},
	"rows":{"type":"array","items":{"type":"object","properties":{"status":{"type":"string","enum":["done"]}}}},
	"open":{"type":"object"},
	"count":{"type":"integer"},
	"ratio":{"type":"number"},
	"either":{"type":["string","null"]},
	"options":{"type":"object","additionalProperties":false,"required":["name"],"properties":{"name":{"type":"string"},"depth":{"type":"integer"},"speed":{"type":"string","enum":["fast"]},"inner":{"type":"object","required":["id"],"properties":{"id":{"type":"integer"}}}}}
}}`)

type schemaOwner struct {
	text    prompt.Text
	schemas map[string]json.RawMessage
}

func schemaOwners(t *testing.T, types []adapter.Type) []schemaOwner {
	t.Helper()
	// The host supplies workspace tools separately from workflow descriptions.
	workspace, err := toolloop.WorkspaceTools(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hosted := map[string]json.RawMessage{}
	for _, tool := range workspace {
		if slices.Contains(WorkspaceToolNames, tool.Name) {
			hosted[tool.Name] = tool.Parameters
		}
	}
	hosted[TodoToolName] = todoTool(nil).Parameters
	owners := []schemaOwner{{schemas: hosted}}
	for _, typ := range types {
		schemas := maps.Clone(hosted)
		texts := []prompt.Text{typ.Prompt, bridgeGuidance.Text()}
		for _, tool := range typ.Describe(spec.ModelConfig{}).Tools {
			schemas[tool.Name] = tool.Parameters
			texts = append(texts, tool.Description, tool.Prompt)
		}
		owners = append(owners, schemaOwner{text: prompt.Join(texts...), schemas: schemas})
		for _, scope := range promptScopesOf(t, typ) {
			scoped := maps.Clone(schemas)
			for _, tool := range scope.Tools {
				scoped[tool.Name] = tool.Parameters
			}
			owners = append(owners, schemaOwner{text: scope.Prompt, schemas: scoped})
		}
	}
	return owners
}

func misfitArgs(owners []schemaOwner, sources []*prompt.Source) []string {
	var problems []string
	for _, source := range sources {
		for _, arg := range source.Args() {
			candidates := schemasOf(arg.Tool, owners, source)
			unread := len(candidates) == 0
			if unread {
				candidates = schemasOf(arg.Tool, owners, nil)
			}
			switch {
			case len(candidates) == 0:
				problems = append(problems, fmt.Sprintf("%s gives %s an argument, but no schema describes that tool", source.Name(), arg.Tool))
			case unread && len(candidates) > 1:
				problems = append(problems, fmt.Sprintf("%s gives %s an argument, but no reader of it says which of the tool's %d schemas applies", source.Name(), arg.Tool, len(candidates)))
			default:
				for _, schema := range candidates {
					if misfit := argMisfit(schema, arg); misfit != "" {
						problems = append(problems, fmt.Sprintf("%s names %s of %s, %s", source.Name(), arg.Name, arg.Tool, misfit))
					}
				}
			}
		}
	}
	return problems
}

func schemasOf(tool string, owners []schemaOwner, reading *prompt.Source) []json.RawMessage {
	var schemas []json.RawMessage
	for _, owner := range owners {
		if reading != nil && !slices.Contains(owner.text.Sources(), reading) {
			continue
		}
		schema, ok := owner.schemas[tool]
		if ok && !slices.ContainsFunc(schemas, func(seen json.RawMessage) bool { return bytes.Equal(seen, schema) }) {
			schemas = append(schemas, schema)
		}
	}
	return schemas
}

type argSchema struct {
	Type                 any                  `json:"type"`
	Enum                 []any                `json:"enum"`
	Required             []string             `json:"required"`
	Properties           map[string]argSchema `json:"properties"`
	Items                *argSchema           `json:"items"`
	AdditionalProperties json.RawMessage      `json:"additionalProperties"`
}

func argMisfit(raw json.RawMessage, arg prompt.Arg) string {
	var schema argSchema
	if err := json.Unmarshal(raw, &schema); err != nil {
		return "whose tool schema does not parse: " + err.Error()
	}
	for _, name := range strings.Split(arg.Name, ".") {
		property, ok := schema.Properties[name]
		if !ok && schema.Items != nil {
			property, ok = schema.Items.Properties[name]
		}
		if !ok {
			return "which its schema does not have"
		}
		schema = property
	}
	given := string(arg.Value)
	if given == "" {
		return ""
	}
	if given == "nil" {
		given = "null"
	}
	var value any
	if err := json.Unmarshal([]byte(given), &value); err != nil {
		return "with the value " + given + ", which is no JSON"
	}
	if misfit := valueMisfit(schema, value); misfit != "" {
		return "with the value " + given + ", " + misfit
	}
	return ""
}

func valueMisfit(schema argSchema, value any) string {
	if len(schema.Enum) > 0 && !slices.ContainsFunc(schema.Enum, func(allowed any) bool { return reflect.DeepEqual(allowed, value) }) {
		return fmt.Sprintf("where %v is not one of %v", value, schema.Enum)
	}
	if !takesKind(schema.Type, jsonKind(value)) {
		return fmt.Sprintf("where %v is not a %v", value, schema.Type)
	}
	switch value := value.(type) {
	case map[string]any:
		return objectMisfit(schema, value)
	case []any:
		if schema.Items == nil {
			return ""
		}
		for _, item := range value {
			if misfit := valueMisfit(*schema.Items, item); misfit != "" {
				return misfit
			}
		}
	}
	return ""
}

func objectMisfit(schema argSchema, object map[string]any) string {
	for _, key := range schema.Required {
		if _, ok := object[key]; !ok {
			return "which lacks the required " + key
		}
	}
	for key, value := range object {
		property, ok := schema.Properties[key]
		if !ok {
			if string(schema.AdditionalProperties) == "false" {
				return "which has the unknown key " + key
			}
			continue
		}
		if misfit := valueMisfit(property, value); misfit != "" {
			return misfit
		}
	}
	return ""
}

func takesKind(declared any, kind string) bool {
	switch declared := declared.(type) {
	case string:
		return declared == kind || declared == "number" && kind == "integer"
	case []any:
		return slices.ContainsFunc(declared, func(one any) bool { return takesKind(one, kind) })
	}
	return true
}

func jsonKind(value any) string {
	switch value := value.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case float64:
		if value == math.Trunc(value) {
			return "integer"
		}
		return "number"
	case string:
		return "string"
	case []any:
		return "array"
	}
	return "object"
}
