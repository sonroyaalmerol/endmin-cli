package mcp_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

const probeSchema = `{"type":"object","properties":{"hostname":{"type":"string","description":"the machine","enum":["staging"]}}}`

func probe(name, description string) mcp.DeferredTool {
	return mcp.DeferredTool{Tool: mcp.Tool{Name: name, Description: description, InputSchema: json.RawMessage(probeSchema)}}
}

func numbered(t *testing.T, count int) mcp.DeferredSet {
	t.Helper()
	tools := make([]mcp.DeferredTool, count)
	for i := range tools {
		tools[i] = probe(fmt.Sprintf("probe_%02d", i), "Checks a queue.")
	}
	return deferredSet(t, tools...)
}

func deferredSet(t *testing.T, tools ...mcp.DeferredTool) mcp.DeferredSet {
	t.Helper()
	set, err := mcp.NewDeferredSet(tools)
	must.OK(t, err)
	return set
}

func load(set mcp.DeferredSet, args string) mcp.Result {
	_, result := set.Load(json.RawMessage(args))
	return result
}

func search(set mcp.DeferredSet, query string) mcp.Result {
	return load(set, fmt.Sprintf(`{"query":%q}`, query))
}

func TestASearchReadsEveryPartOfATool(t *testing.T) {
	tool := probe("deploy_probe", "Ships a build.")
	tool.Label = "Rollout"
	tool.Prompt = prompt.New("mcp_test/searchGuidance", "Drain traffic first.").Text()
	set := deferredSet(t, tool)
	for part, query := range map[string]string{
		"name":                  "deploy",
		"label":                 "rollout",
		"description":           "build",
		"parameter name":        "hostname",
		"parameter description": "machine",
		"parameter choice":      "staging",
		"guidance":              "traffic",
	} {
		if result := search(set, query); !strings.Contains(result.Text, "deploy_probe") {
			t.Errorf("search %q = %q, want the tool found by its %s", query, result.Text, part)
		}
	}
}

func TestASearchReadsNestedParametersOfASchemaWithValuesItDoesNotRead(t *testing.T) {
	tool := probe("deploy_probe", "Ships a build.")
	tool.InputSchema = json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"hosts":{"type":"array","items":{"type":"object","properties":{"region":{"enum":[1,2]}}}}}}`)
	if result := search(deferredSet(t, tool), "region"); !strings.Contains(result.Text, "deploy_probe") {
		t.Fatalf("search = %q, want the tool found by a nested parameter name", result.Text)
	}
}

func TestASearchRanksStrongerPartsFirstAndTiesByName(t *testing.T) {
	guided := probe("a_guided", "Other.")
	guided.Prompt = prompt.New("mcp_test/rankGuidance", "Restarts the queue.").Text()
	set := deferredSet(t, guided, probe("b_described", "Restarts the queue."), probe("queue_z", "Other."), probe("queue_c", "Other."))
	text := search(set, "queue").Text
	order := []int{strings.Index(text, "queue_c"), strings.Index(text, "queue_z"), strings.Index(text, "b_described"), strings.Index(text, "a_guided")}
	if order[0] != 0 || order[1] < order[0] || order[2] < order[1] || order[3] < order[2] {
		t.Fatalf("search = %q, want queue_c, queue_z, b_described, a_guided in that order", text)
	}
}

func TestASearchMatchesPluralsCamelCaseAndLongPrefixes(t *testing.T) {
	set := deferredSet(t, probe("listEntries", "Deploys jobs."))
	for _, query := range []string{"entry", "list", "depl", "job"} {
		if result := search(set, query); !strings.Contains(result.Text, "listEntries") {
			t.Errorf("search %q = %q, want listEntries", query, result.Text)
		}
	}
}

func TestASearchWithNoMatchingWordSaysSo(t *testing.T) {
	set := deferredSet(t, probe("deploy_probe", "Ships the build."))
	for _, query := range []string{"dep", "the", "invoice"} {
		if result := search(set, query); result.IsError || !strings.Contains(result.Text, "No tool matches") {
			t.Errorf("search %q = %+v, want no match", query, result)
		}
	}
}

func TestASearchGivesNoSchemaOrGuidance(t *testing.T) {
	tool := probe("deploy_probe", "Ships a build.")
	tool.Prompt = prompt.New("mcp_test/hiddenGuidance", "Drain traffic first.").Text()
	text := search(deferredSet(t, tool), "deploy").Text
	if strings.Contains(text, "hostname") || strings.Contains(text, "Drain traffic") {
		t.Fatalf("search = %q, want names and descriptions only", text)
	}
}

func TestASearchListsTenMatchesWithoutARemainder(t *testing.T) {
	text := search(numbered(t, 10), "queue").Text
	if !strings.Contains(text, "probe_09") || strings.Contains(text, "not shown") {
		t.Fatalf("search = %q, want all ten and no remainder", text)
	}
}

func TestASearchCountsTheMatchesPastTen(t *testing.T) {
	text := search(numbered(t, 11), "queue").Text
	if strings.Contains(text, "probe_10") || !strings.Contains(text, "not shown: 1.") {
		t.Fatalf("search = %q, want ten listed and one counted", text)
	}
}

func TestASearchTakesAQueryUpToItsLimit(t *testing.T) {
	set := numbered(t, 1)
	longest := "queue" + strings.Repeat(" ", 294) + "x"
	if result := search(set, longest); result.IsError {
		t.Fatalf("search of 300 characters = %+v, want it run", result)
	}
	if result := search(set, longest+"x"); !result.IsError {
		t.Fatalf("search of 301 characters = %+v, want a refusal", result)
	}
}

func TestLoadToolTakesExactlyOneOfNameAndQuery(t *testing.T) {
	set := numbered(t, 1)
	for _, args := range []string{`{}`, `{"query":"  "}`, `{"name":"probe_00","query":"queue"}`} {
		if result := load(set, args); !result.IsError || !strings.Contains(result.Text, "either name or query") {
			t.Errorf("load_tool %s = %+v, want a refusal that asks for one of them", args, result)
		}
	}
}

func TestAToolThatIsNotPermittedIsNeitherFoundNorDescribed(t *testing.T) {
	set := deferredSet(t, probe("deploy_probe", "Ships a build."), probe("status_probe", "Reads a build.")).
		PermittingOnly(func(name string) bool { return name == "status_probe" })
	found := search(set, "build").Text
	if !strings.Contains(found, "status_probe") || strings.Contains(found, "deploy_probe") {
		t.Fatalf("search = %q, want only the permitted status_probe", found)
	}
	if result := load(set, `{"name":"deploy_probe"}`); !result.IsError || strings.Contains(result.Text, "Ships a build.") {
		t.Fatalf("load = %+v, want a refusal without the description", result)
	}
}

func TestLoadToolNamesAtMostFiftyTools(t *testing.T) {
	whole := numbered(t, 50).Description(mcp.LoadToolName).String()
	if !strings.Contains(whole, "probe_49") || strings.Contains(whole, "more that query finds") {
		t.Fatalf("description = %q, want all fifty names", whole)
	}
	cut := numbered(t, 51).Description(mcp.LoadToolName).String()
	if strings.Contains(cut, "probe_50") || !strings.Contains(cut, "and 1 more that query finds") {
		t.Fatalf("description = %q, want fifty names and one counted", cut)
	}
}
