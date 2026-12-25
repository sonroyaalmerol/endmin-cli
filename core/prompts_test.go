package core

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

// TestEveryPromptStatesOnlyWhatTheCodeDecides: core links every workflow
// type, so here every prompt meets every fact the code registers.
func TestEveryPromptStatesOnlyWhatTheCodeDecides(t *testing.T) {
	sources := prompt.Sources()
	if len(sources) == 0 {
		t.Fatal("no prompt is registered")
	}
	for _, source := range sources {
		if _, err := source.Render(); err != nil {
			t.Error(err)
		}
		for _, problem := range source.Check() {
			t.Error(problem)
		}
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
		for _, problem := range unofferedToolNames(typ) {
			t.Error(problem)
		}
	}
}

func TestAPromptNamingAWorkspaceToolTheTypeIsNotOfferedFails(t *testing.T) {
	ops := prompt.New("test/ops", `Use {{tool "read_file"}} to look.`)
	typ := adapter.Type{Name: "ops", Prompt: ops.Text(), Describe: func(spec.ModelConfig) adapter.Description { return adapter.Description{} }}
	if problems := unofferedToolNames(typ); len(problems) != 1 {
		t.Fatalf("problems = %q; want one, for read_file, which the type is not offered", problems)
	}
}

func TestAPromptArgumentOfAnUnofferedToolFails(t *testing.T) {
	ops := prompt.New("test/ops", `Set {{arg "read_file" "path" "x"}} first.`)
	typ := adapter.Type{Name: "ops", Prompt: ops.Text(), Describe: func(spec.ModelConfig) adapter.Description { return adapter.Description{} }}
	if problems := unofferedToolNames(typ); len(problems) != 1 {
		t.Fatalf("problems = %q; want one, for read_file, whose argument the type is not offered", problems)
	}
}

func TestAnOfferedToolsPromptNamingAnUnofferedToolFails(t *testing.T) {
	tool := prompt.New("test/tool", `Use {{tool "grep_search"}} first.`)
	typ := adapter.Type{Name: "test", Tools: []string{"lend"}, Describe: func(spec.ModelConfig) adapter.Description {
		return adapter.Description{Tools: []adapter.ToolSpec{{Name: "lend", Prompt: tool.Text()}}}
	}}
	if problems := unofferedToolNames(typ); len(problems) != 1 {
		t.Fatalf("problems = %q; want one, for grep_search named by the offered tool lend", problems)
	}
}

func unofferedToolNames(typ adapter.Type) []string {
	desc := typ.Describe(spec.ModelConfig{})
	known, _ := adapter.DescribedToolSets(desc)
	if typ.ToolSets != nil {
		known, _ = typ.ToolSets(desc)
	}
	offered := slices.Concat(known, typ.Tools, PassthroughToolNames, []string{WaitToolName})
	texts := []prompt.Text{typ.Prompt, bridgeGuidance.Text()}
	for _, tool := range desc.Tools {
		if slices.Contains(offered, tool.Name) {
			texts = append(texts, tool.Prompt)
		}
	}
	var problems []string
	for _, source := range prompt.Join(texts...).Sources() {
		named := source.Tools()
		for _, arg := range source.Args() {
			named = append(named, arg.Tool)
		}
		for _, name := range named {
			if !slices.Contains(offered, name) {
				problems = append(problems, fmt.Sprintf("the %s workflow prompt %s names %s, which its session is not offered", typ.Name, source.Name(), name))
			}
		}
	}
	return problems
}

// TestEveryPromptArgumentFitsItsTool: an argument a prompt names is one the
// tool's schema has, and a value it gives is one the schema takes.
func TestEveryPromptArgumentFitsItsTool(t *testing.T) {
	schemas := map[string]json.RawMessage{}
	// The host supplies workspace tools separately from workflow descriptions.
	workspace, err := toolloop.WorkspaceTools(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range workspace {
		if slices.Contains(WorkspaceToolNames, tool.Name) {
			schemas[tool.Name] = tool.Parameters
		}
	}
	for _, typ := range builtinTypes {
		for _, tool := range typ.Describe(spec.ModelConfig{}).Tools {
			schemas[tool.Name] = tool.Parameters
		}
	}
	for _, source := range prompt.Sources() {
		for _, arg := range source.Args() {
			raw, ok := schemas[arg.Tool]
			if !ok {
				t.Errorf("%s gives %s an argument, but no workspace or workflow schema describes that tool", source.Name(), arg.Tool)
				continue
			}
			var schema struct {
				Properties map[string]struct {
					Type any   `json:"type"`
					Enum []any `json:"enum"`
				} `json:"properties"`
			}
			if err := json.Unmarshal(raw, &schema); err != nil {
				t.Fatal(err)
			}
			property, ok := schema.Properties[arg.Name]
			if !ok {
				t.Errorf("%s names %s of %s, which its schema does not have", source.Name(), arg.Name, arg.Tool)
				continue
			}
			if len(arg.Value) == 0 {
				continue
			}
			var value any
			if err := json.Unmarshal(arg.Value, &value); err != nil {
				t.Errorf("%s gives %s of %s the value %s, which is no JSON", source.Name(), arg.Name, arg.Tool, arg.Value)
				continue
			}
			if len(property.Enum) > 0 && !slices.Contains(property.Enum, value) {
				t.Errorf("%s gives %s of %s the value %v, not one of %v", source.Name(), arg.Name, arg.Tool, value, property.Enum)
			}
			if kind, ok := property.Type.(string); ok && kind != jsonKind(value) {
				t.Errorf("%s gives %s of %s the value %v, not a %s", source.Name(), arg.Name, arg.Tool, value, kind)
			}
		}
	}
}

func jsonKind(value any) string {
	switch value.(type) {
	case bool:
		return "boolean"
	case float64:
		return "number"
	case string:
		return "string"
	}
	return "object"
}
