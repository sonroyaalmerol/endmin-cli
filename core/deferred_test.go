package core

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/policy"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/routing"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/rfc"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

const (
	probeWorkflow = "probe"
	deployProbe   = "deploy_probe"
	archiveProbe  = "archive_probe"
	lentProbe     = "lent_probe"
	probeSchema   = `{"type":"object","required":["host"],"properties":{"host":{"type":"string"}}}`
	deployPrompt  = "Deploy guidance for the model."
	runDeploy     = `{"name":"deploy_probe","arguments":{"host":"db"}}`
	probeAllow    = "Allow"
	probeRefuse   = "Refuse"
)

type probeDriver struct {
	opsDriver
	offer   func(name, guidance string) adapter.ToolSpec
	block   *adapter.Block
	confirm func(ctx context.Context, tool string) bool
	gated   []string
	ran     []string
}

func probeSpec(name, guidance string) adapter.ToolSpec {
	return adapter.ToolSpec{Name: name, Description: prompt.Content("Probes " + name + "."), Parameters: json.RawMessage(probeSchema), Prompt: prompt.Content(guidance), Deferred: true}
}

func (d *probeDriver) Describe() adapter.Description {
	return adapter.Description{Tools: []adapter.ToolSpec{d.offer(deployProbe, deployPrompt), d.offer(archiveProbe, "")}}
}

func (d *probeDriver) OnToolCall(_ context.Context, ev adapter.ToolCallEvent) (*adapter.Block, map[string]any) {
	d.gated = append(d.gated, ev.ToolName)
	return d.block, nil
}

func (d *probeDriver) Execute(ctx context.Context, tool, _ string, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
	if d.confirm != nil && !d.confirm(ctx, tool) {
		return adapter.ToolResult{Text: "denied", IsError: true}, nil
	}
	d.ran = append(d.ran, tool+" "+string(params))
	return adapter.ToolResult{Text: "ran " + tool}, nil
}

type probeHost struct {
	*hostFixture
	driver  *probeDriver
	lent    []string
	bridge  mcp.Handler
	metrics *metrics.Collector
}

func newProbeHost(t testing.TB) *probeHost {
	t.Helper()
	return newProbeHostWith(t, probeSpec)
}

func eagerSpec(name, guidance string) adapter.ToolSpec {
	eager := probeSpec(name, guidance)
	eager.Deferred = false
	return eager
}

func newProbeHostWith(t testing.TB, offer func(name, guidance string) adapter.ToolSpec, mutate ...func(*Options)) *probeHost {
	t.Helper()
	probes := &probeHost{driver: &probeDriver{offer: offer}, metrics: metrics.NewCollector()}
	typ := routing.Borrowing(adapter.Type{
		Name:     probeWorkflow,
		Title:    "Probe",
		Stages:   coding.Type().Stages,
		Lead:     spec.Orchestrator,
		Tools:    []string{deployProbe, archiveProbe},
		Describe: func(spec.ModelConfig) adapter.Description { return probes.driver.Describe() },
		New:      func(adapter.Deps) (adapter.Driver, error) { return probes.driver, nil },
	}, []adapter.Lending{{Tool: func(adapter.Deps) adapter.Tool {
		return adapter.Tool{Spec: offer(lentProbe, ""), Run: func(_ context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			probes.lent = append(probes.lent, string(params))
			return adapter.ToolResult{Text: "lent ran"}, nil
		}}
	}}})
	saved := builtinTypes
	builtinTypes = []adapter.Type{typ}
	t.Cleanup(func() { builtinTypes = saved })
	probes.hostFixture = newFixture(t, func(opts *Options) {
		opts.WorkflowType = probeWorkflow
		opts.Metrics = probes.metrics
		for _, change := range mutate {
			change(opts)
		}
	})
	probes.bridge = probes.host.bridge.ForStage(-1)
	return probes
}

func (p *probeHost) call(t testing.TB, handler mcp.Handler, tool, args string) mcp.Result {
	t.Helper()
	result, err := handler.Call(t.Context(), tool, json.RawMessage(args), nil)
	if err != nil {
		t.Fatalf("%s %s: %v", tool, args, err)
	}
	return result
}

func toolNames(tools []mcp.Tool) []string {
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	return names
}

func TestDeferredToolsAreOfferedOnlyThroughLoadAndRun(t *testing.T) {
	p := newProbeHost(t)
	tools := p.bridge.Tools()
	names := toolNames(tools)
	if slices.Contains(names, deployProbe) || slices.Contains(names, lentProbe) || !slices.Contains(names, mcp.LoadToolName) || !slices.Contains(names, mcp.RunToolName) {
		t.Fatalf("tools/list = %v, want load_tool and run_tool in place of the deferred tools", names)
	}
	description := tools[slices.Index(names, mcp.LoadToolName)].Description
	if want := strings.Join([]string{archiveProbe, deployProbe, lentProbe}, ", "); !strings.Contains(description, want) {
		t.Fatalf("load_tool says %q, want the deferred names in order: %s", description, want)
	}
	if _, err := p.host.NewSession(t.Context(), spec.NewSessionSpec{}); err != nil {
		t.Fatal(err)
	}
	if got := lastSystemPrompt(p.hostFixture); strings.Contains(got, deployPrompt) {
		t.Fatalf("the session prompt carries a deferred tool's guidance, which load_tool is to give: %q", got)
	}
}

func TestLoadToolGivesADeferredToolsDescriptionSchemaAndGuidance(t *testing.T) {
	p := newProbeHost(t)
	result := p.call(t, p.bridge, mcp.LoadToolName, `{"name":"deploy_probe"}`)
	for _, want := range []string{"Probes deploy_probe.", probeSchema, deployPrompt} {
		if result.IsError || !strings.Contains(result.Text, want) {
			t.Errorf("load_tool = %+v, want it to give %q", result, want)
		}
	}
}

func TestLoadAndRunRefuseWhatWasNotDeferred(t *testing.T) {
	p := newProbeHost(t)
	for tool, args := range map[string]string{
		mcp.LoadToolName: `{"name":"run_program"}`,
		mcp.RunToolName:  `{"name":"run_tool","arguments":{"name":"deploy_probe","arguments":{"host":"db"}}}`,
	} {
		if result := p.call(t, p.bridge, tool, args); !result.IsError {
			t.Errorf("%s %s = %+v, want a refusal", tool, args, result)
		}
	}
	if len(p.driver.gated)+len(p.driver.ran) != 0 {
		t.Fatalf("a refused call reached the driver: gated %v, ran %v", p.driver.gated, p.driver.ran)
	}
}

func TestLoadAndRunRefuseADisabledTool(t *testing.T) {
	p := newProbeHost(t)
	p.host.SetActive(nil)
	load := p.call(t, p.bridge, mcp.LoadToolName, `{"name":"deploy_probe"}`)
	run := p.call(t, p.bridge, mcp.RunToolName, runDeploy)
	if !load.IsError || !run.IsError || strings.Contains(load.Text, deployPrompt) || len(p.driver.ran) != 0 {
		t.Fatalf("load = %+v, run = %+v, ran = %v, want both refused for a disabled tool", load, run, p.driver.ran)
	}
}

func TestLoadAndRunRefuseAToolTheStageDoesNotOffer(t *testing.T) {
	p := newProbeHost(t)
	design := p.host.bridge.ForStage(workflow.StagePlan)
	load := p.call(t, design, mcp.LoadToolName, `{"name":"deploy_probe"}`)
	run := p.call(t, design, mcp.RunToolName, runDeploy)
	if !load.IsError || !run.IsError || len(p.driver.ran) != 0 {
		t.Fatalf("load = %+v, run = %+v, ran = %v, want both refused outside the stage's tools", load, run, p.driver.ran)
	}
}

func TestRunToolNamesTheArgumentThatFailsTheSchema(t *testing.T) {
	p := newProbeHost(t)
	result := p.call(t, p.bridge, mcp.RunToolName, `{"name":"deploy_probe","arguments":{"host":{"name":"db"}}}`)
	if !result.IsError || !strings.Contains(result.Text, "/host") || len(p.driver.ran) != 0 {
		t.Fatalf("run_tool = %+v, ran = %v, want a refusal that names /host and runs nothing", result, p.driver.ran)
	}
}

func TestRunToolIsGatedAndRunUnderTheToolsOwnName(t *testing.T) {
	p := newProbeHost(t)
	result := p.call(t, p.bridge, mcp.RunToolName, runDeploy)
	if result.IsError || !slices.Equal(p.driver.gated, []string{deployProbe}) || !slices.Equal(p.driver.ran, []string{deployProbe + ` {"host":"db"}`}) {
		t.Fatalf("run_tool = %+v, gated %v, ran %v, want %s gated and run with its own arguments", result, p.driver.gated, p.driver.ran, deployProbe)
	}
}

func TestRunToolIsBlockedWhereADirectCallIs(t *testing.T) {
	p := newProbeHost(t)
	p.driver.block = &adapter.Block{Block: true, Reason: "not in this stage"}
	result := p.call(t, p.bridge, mcp.RunToolName, runDeploy)
	if !result.IsError || !strings.Contains(result.Text, "not in this stage") || len(p.driver.ran) != 0 {
		t.Fatalf("run_tool = %+v, ran = %v, want the driver's refusal and nothing run", result, p.driver.ran)
	}
}

func TestRunToolSendsABorrowedToolToItsLender(t *testing.T) {
	p := newProbeHost(t)
	p.driver.block = &adapter.Block{Block: true, Reason: "not in this stage"}
	result := p.call(t, p.bridge, mcp.RunToolName, `{"name":"lent_probe","arguments":{"host":"db"}}`)
	if result.IsError || !slices.Equal(p.lent, []string{`{"host":"db"}`}) || len(p.driver.ran) != 0 {
		t.Fatalf("run_tool = %+v, lender ran %v, driver ran %v, want only the lender to run it", result, p.lent, p.driver.ran)
	}
}

func TestPolicyKnowsLoadAndRunAsTheBridgesOwnTools(t *testing.T) {
	p := newProbeHost(t)
	for _, name := range []string{mcp.LoadToolName, mcp.RunToolName} {
		if tool, ok := policy.BridgeCall(acp.ToolCallUpdate{Name: "mcp__" + BridgeServerURL + "__" + name}, p.host.bridgeToolCatalog()); !ok || tool != name {
			t.Errorf("a call of %s is %q, %v to the policy, want it taken for a bridge call, which the bridge gates", name, tool, ok)
		}
	}
}

func TestAnEndedTurnRefusesAndRecordsLoadTool(t *testing.T) {
	p := newProbeHost(t)
	p.host.queue.SetTerminate()
	result := p.call(t, p.bridge, mcp.LoadToolName, `{"name":"deploy_probe"}`)
	if totals := p.metrics.Snapshot().Totals; result.Text != endedTurnText || !result.IsError || totals.ToolCalls != 1 || totals.ToolErrors != 1 {
		t.Fatalf("load_tool = %+v, recorded %d calls and %d errors, want the ended-turn refusal recorded once", result, totals.ToolCalls, totals.ToolErrors)
	}
}

func TestAnEndedTurnRefusesAndRecordsAnInvalidRunTool(t *testing.T) {
	p := newProbeHost(t)
	p.host.queue.SetTerminate()
	result := p.call(t, p.bridge, mcp.RunToolName, `{"name":"run_program","arguments":{}}`)
	if totals := p.metrics.Snapshot().Totals; result.Text != endedTurnText || !result.IsError || totals.ToolCalls != 1 || totals.ToolErrors != 1 {
		t.Fatalf("run_tool = %+v, recorded %d calls and %d errors, want the ended-turn refusal recorded once", result, totals.ToolCalls, totals.ToolErrors)
	}
}

func TestALiveTurnRecordsASuccessfulLoadTool(t *testing.T) {
	p := newProbeHost(t)
	result := p.call(t, p.bridge, mcp.LoadToolName, `{"name":"deploy_probe"}`)
	if totals := p.metrics.Snapshot().Totals; result.IsError || totals.ToolCalls != 1 || totals.ToolErrors != 0 {
		t.Fatalf("load_tool = %+v, recorded %d calls and %d errors, want one successful call recorded", result, totals.ToolCalls, totals.ToolErrors)
	}
}

func TestALiveTurnRecordsAnInvalidRunToolAsAnError(t *testing.T) {
	p := newProbeHost(t)
	result := p.call(t, p.bridge, mcp.RunToolName, `{"name":"deploy_probe","arguments":{"host":{"name":"db"}}}`)
	if totals := p.metrics.Snapshot().Totals; !result.IsError || totals.ToolCalls != 1 || totals.ToolErrors != 1 {
		t.Fatalf("run_tool = %+v, recorded %d calls and %d errors, want one failed call recorded", result, totals.ToolCalls, totals.ToolErrors)
	}
}

func newAskingProbeHost(t testing.TB, prefix string) (*probeHost, *selectAnswerer) {
	t.Helper()
	answers := &selectAnswerer{prefix: prefix}
	p := newProbeHostWith(t, probeSpec, func(opts *Options) {
		opts.HasUI = true
		opts.Events = answers.sink
	})
	answers.mu.Lock()
	answers.host = p.host
	answers.mu.Unlock()
	p.driver.confirm = func(ctx context.Context, tool string) bool {
		answer, ok := p.host.Select(ctx, "Run "+tool+"?", []string{probeAllow, probeRefuse})
		return ok && answer == probeAllow
	}
	return p, answers
}

func TestADeniedApprovalOfRunToolRunsNothing(t *testing.T) {
	p, answers := newAskingProbeHost(t, probeRefuse)
	result := p.call(t, p.bridge, mcp.RunToolName, runDeploy)
	asked := answers.shown()
	if !result.IsError || len(asked) != 1 || !strings.Contains(asked[0], deployProbe) || strings.Contains(asked[0], mcp.RunToolName) || len(p.driver.ran) != 0 {
		t.Fatalf("run_tool = %+v, asked %q, ran %v, want one request naming %s and nothing run", result, asked, p.driver.ran, deployProbe)
	}
}

func TestAnApprovedRunToolRunsTheToolOnce(t *testing.T) {
	p, answers := newAskingProbeHost(t, probeAllow)
	result := p.call(t, p.bridge, mcp.RunToolName, runDeploy)
	asked := answers.shown()
	if result.IsError || len(asked) != 1 || !strings.Contains(asked[0], deployProbe) || strings.Contains(asked[0], mcp.RunToolName) || len(p.driver.ran) != 1 {
		t.Fatalf("run_tool = %+v, asked %q, ran %v, want one request naming %s and one run", result, asked, p.driver.ran, deployProbe)
	}
}

func TestASessionWithNothingDeferredIsNotOfferedLoadOrRun(t *testing.T) {
	names := toolNames(newProbeHostWith(t, eagerSpec).bridge.Tools())
	if !slices.Contains(names, deployProbe) || slices.Contains(names, mcp.LoadToolName) || slices.Contains(names, mcp.RunToolName) {
		t.Fatalf("tools/list = %v, want %s offered directly and neither load_tool nor run_tool", names, deployProbe)
	}
}

func TestLoadingADeferredToolLeavesTheAdvertisedToolsUnchanged(t *testing.T) {
	bridge := newFixture(t, nil).host.bridge.ForStage(-1)
	advertised := func() []byte {
		listed, err := json.Marshal(bridge.Tools())
		if err != nil {
			t.Fatal(err)
		}
		return listed
	}
	before := advertised()
	if slices.Contains(toolNames(bridge.Tools()), rfc.Name) {
		t.Fatalf("tools/list offers %s directly, want it deferred", rfc.Name)
	}
	result, err := bridge.Call(t.Context(), mcp.LoadToolName, json.RawMessage(`{"name":"`+rfc.Name+`"}`), nil)
	if err != nil || result.IsError {
		t.Fatalf("load_tool = %+v, %v, want %s loaded", result, err, rfc.Name)
	}
	if after := advertised(); !bytes.Equal(before, after) {
		t.Fatalf("tools/list is %d bytes after load_tool and %d before, want the same bytes so the prompt cache holds", len(after), len(before))
	}
}

func BenchmarkDeferredDispatch(b *testing.B) {
	p := newProbeHost(b)
	for _, bench := range []struct{ name, tool, args string }{
		{"direct", deployProbe, `{"host":"db"}`},
		{"run_tool", mcp.RunToolName, runDeploy},
	} {
		b.Run(bench.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				p.call(b, p.bridge, bench.tool, bench.args)
				p.driver.gated, p.driver.ran = p.driver.gated[:0], p.driver.ran[:0]
			}
		})
	}
}
