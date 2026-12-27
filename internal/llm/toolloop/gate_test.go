package toolloop_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

// hider is a middleware that knows one secret.
type hider struct{}

func (hider) ToModel(_ context.Context, in modelio.Input) string {
	return strings.ReplaceAll(in.Text, "s3cret", "{{secret:x}}")
}

func (hider) FromModel(out modelio.Output) (string, error) {
	var text strings.Builder
	rest, at := out.Text, 0
	for {
		before, after, found := strings.Cut(rest, "{{secret:x}}")
		text.WriteString(before)
		if !found {
			return text.String(), nil
		}
		value := "s3cret"
		if out.Fill != nil {
			var err error
			if value, err = out.Fill(at+len(before), value); err != nil {
				return "", err
			}
		}
		text.WriteString(value)
		at += len(before) + len("{{secret:x}}")
		rest = after
	}
}

func TestAWorkerNeverReceivesASecret(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "a.env"), []byte("KEY=s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	check, err := json.Marshal(programCall{Argv: helperArgv(t, "secret", "{{secret:x}}")})
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	_, srv := newScript(t, func(index int, request map[string]any) string {
		raw, err := json.Marshal(request)
		if err != nil {
			t.Error(err)
		}
		seen = append(seen, string(raw))
		switch index {
		case 0:
			return testkit.LLMToolCall("c1", "read_file", `{"path":"a.env"}`)
		case 1:
			return testkit.LLMToolCall("c2", "leak", `{}`)
		case 2:
			return testkit.LLMToolCall("c3", "run_program", string(check))
		}
		return testkit.LLMSubmit(executeMarkdown(), "done")
	})
	loop := testLoop(t, srv.URL, workspace, spec.StageExecute, func(l *toolloop.Loop) {
		l.Client.Gate = modelio.NewGate(hider{})
		l.Prompt = "The key is s3cret."
		l.Gate = toolloop.AllowAll
		l.Tools = []toolloop.Tool{{ToolSpec: llm.ToolSpec{Name: "leak", Parameters: json.RawMessage(`{"type":"object"}`)},
			Run: func(context.Context, json.RawMessage) (string, error) { return "", errors.New("login s3cret failed") }}}
	})
	if _, err := loop.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(seen, "\n")
	if strings.Contains(all, "s3cret") {
		t.Fatalf("a request holds the secret:\n%s", all)
	}
	for _, want := range []string{"The key is {{secret:x}}.", "KEY={{secret:x}}", "login {{secret:x}} failed", "argv=s3c {{secret:x}}"} {
		if !strings.Contains(all, want) {
			t.Errorf("no request holds %q", want)
		}
	}
}

// A tool that returns images is run another way; that way passes the gate
// as well.
func TestAToolThatReturnsImagesIsGatedToo(t *testing.T) {
	tool := toolloop.Tool{
		ToolSpec: llm.ToolSpec{Name: toolloop.ReadFileToolName},
		Run:      func(context.Context, json.RawMessage) (string, error) { return "text " + "s3cret", nil },
		RunImages: func(context.Context, json.RawMessage) (string, []llm.Image, error) {
			return "image of " + "s3cret", []llm.Image{{MediaType: "image/png"}}, nil
		},
	}
	gated := toolloop.Gated(modelio.NewGate(hider{}), t.TempDir(), tool)
	text, images, err := gated.Call(t.Context(), json.RawMessage(`{"path":"x.png"}`))
	if err != nil || strings.Contains(text, "s3cret") || len(images) != 1 {
		t.Fatalf("Call = %q, %d images, %v", text, len(images), err)
	}
}

func TestAnEditThatOnlySwapsAPlaceholderSaysTheFileIsRight(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.env"), []byte("KEY=s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gate := modelio.NewGate(hider{})
	_, _, err := toolloop.RestoreArgs(t.Context(), gate, root, toolloop.EditFileToolName, json.RawMessage(`{"path":"a.env","old":"KEY={{secret:x}}","new":"KEY=s3cret"}`))
	if err == nil || !strings.Contains(err.Error(), "right as it is") {
		t.Fatalf("err = %v", err)
	}
	if _, _, err := toolloop.RestoreArgs(t.Context(), gate, root, toolloop.EditFileToolName, json.RawMessage(`{"path":"a.env","old":"KEY={{secret:x}}","new":"NAME={{secret:x}}"}`)); err != nil {
		t.Fatal(err)
	}
}

func TestEveryEditOfAListGetsItsValues(t *testing.T) {
	gate := modelio.NewGate(hider{})
	_, got, err := toolloop.RestoreArgs(t.Context(), gate, t.TempDir(), toolloop.EditFileToolName, json.RawMessage(`{"edits":[{"path":"a","old":"x","new":"y"},{"path":"b","old":"K={{secret:x}}","new":"N={{secret:x}}"}]}`))
	want := `{"edits":[{"new":"y","old":"x","path":"a"},{"new":"N=s3cret","old":"K=s3cret","path":"b"}]}`
	if err != nil || string(got) != want {
		t.Errorf("args = %s, %v, want %s", got, err, want)
	}
}

func TestAnEditOfAListThatOnlySwapsAPlaceholderIsNamed(t *testing.T) {
	gate := modelio.NewGate(hider{})
	_, _, err := toolloop.RestoreArgs(t.Context(), gate, t.TempDir(), toolloop.EditFileToolName, json.RawMessage(`{"edits":[{"path":"a","old":"x","new":"y"},{"path":"b","old":"{{secret:x}}","new":"s3cret"}]}`))
	if err == nil || !strings.Contains(err.Error(), "edits[1]") {
		t.Fatalf("err = %v, want it to name edits[1], as the other edit was not done either", err)
	}
}

func TestScriptsAndSearchesGetTheValueToo(t *testing.T) {
	root := t.TempDir()
	gate := modelio.NewGate(modelio.Func(func(_ context.Context, in modelio.Input) string { return in.Text }), hider{})
	for _, tc := range []struct{ tool, args, want string }{
		{toolloop.RunScriptToolName, `{"code":"x","args":["a","{{secret:x}}"],"stdin":"{{secret:x}}"}`, `{"args":["a","s3cret"],"code":"x","stdin":"s3cret"}`},
		{toolloop.GrepSearchToolName, `{"pattern":"K.*{{secret:x}}"}`, `{"pattern":"K.*s3cret"}`},
		{toolloop.WebFetchToolName, `{"url":"http://x/{{secret:x}}"}`, `{"url":"http://x/{{secret:x}}"}`},
	} {
		_, got, err := toolloop.RestoreArgs(t.Context(), gate, root, tc.tool, json.RawMessage(tc.args))
		if err != nil || string(got) != tc.want {
			t.Errorf("%s: %s, %v, want %s", tc.tool, got, err, tc.want)
		}
	}
	if _, _, err := toolloop.RestoreArgs(t.Context(), gate, root, toolloop.RunScriptToolName, json.RawMessage(`{"code":"p := \"{{secret:x}}\""}`)); !errors.Is(err, toolloop.ErrPlaceholderInCode) {
		t.Errorf("a value in code: %v", err)
	}
}

func deferredWrite(ran *[]string) toolloop.Tool {
	return toolloop.Tool{
		ToolSpec: llm.ToolSpec{Name: toolloop.WriteToolName, Description: prompt.Content("Writes."), Parameters: json.RawMessage(`{"type":"object","required":["path"],"properties":{"path":{"type":"string"}}}`)},
		Deferred: true,
		Run: func(_ context.Context, args json.RawMessage) (string, error) {
			*ran = append(*ran, string(args))
			return "wrote", nil
		},
	}
}

func runDeferred(t *testing.T, gate toolloop.Gate, calls ...llm.ToolCall) (ran, results []string, offered map[string]bool) {
	t.Helper()
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
		if index == 0 {
			return toolCallsReply(calls...)
		}
		return submitReply(executeMarkdown(), "done")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageExecute, func(l *toolloop.Loop) {
		l.Builtins = []string{}
		eager := deferredWrite(&ran)
		eager.Name, eager.Deferred = "peek", false
		l.Tools = []toolloop.Tool{deferredWrite(&ran), eager}
		l.Gate = gate
	})
	if _, err := loop.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	return ran, srv.request(1).toolResults(), srv.request(0).toolNames(t)
}

func runWrite(arguments string) llm.ToolCall {
	return llm.ToolCall{ID: "run", Name: mcp.RunToolName, Arguments: `{"name":"write","arguments":` + arguments + "}"}
}

func TestOfferedToolsIncludeTheLoadersOfADeferredTool(t *testing.T) {
	var ran []string
	loop := &toolloop.Loop{Stage: spec.StageExecute, Workspace: t.TempDir(), Builtins: []string{}, Tools: []toolloop.Tool{deferredWrite(&ran)}}
	tools, err := loop.Offered()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	for _, want := range []string{mcp.LoadToolName, mcp.RunToolName} {
		if !slices.Contains(names, want) {
			t.Errorf("Offered = %v, want %s, which the running loop adds for a deferred tool", names, want)
		}
	}
}

func TestLoopOffersADeferredToolOnlyThroughLoadAndRun(t *testing.T) {
	_, results, offered := runDeferred(t, toolloop.AllowAll, llm.ToolCall{ID: "load", Name: mcp.LoadToolName, Arguments: `{"name":"write"}`})
	if offered[toolloop.WriteToolName] || !offered[mcp.LoadToolName] || !offered[mcp.RunToolName] {
		t.Fatalf("offered tools = %v, want load_tool and run_tool in place of the deferred write", offered)
	}
	if len(results) != 1 || !strings.Contains(results[0], "Writes.") || !strings.Contains(results[0], `"required":["path"]`) {
		t.Fatalf("load_tool results = %q, want the description and schema of write", results)
	}
}

func TestLoopRefusesToLoadOrRunAToolThatIsNotDeferred(t *testing.T) {
	for name, tc := range map[string]struct{ loader, arguments, refused string }{
		"running an unknown tool": {mcp.RunToolName, `{"name":"erase","arguments":{}}`, "erase"},
		"running run_tool":        {mcp.RunToolName, `{"name":"run_tool","arguments":{"name":"write","arguments":{"path":"a"}}}`, mcp.RunToolName},
		"running load_tool":       {mcp.RunToolName, `{"name":"load_tool","arguments":{"name":"write"}}`, mcp.LoadToolName},
		"loading an unknown tool": {mcp.LoadToolName, `{"name":"erase"}`, "erase"},
		"loading an eager tool":   {mcp.LoadToolName, `{"name":"peek"}`, "peek"},
	} {
		t.Run(name, func(t *testing.T) {
			ran, results, _ := runDeferred(t, toolloop.AllowAll, llm.ToolCall{ID: "call", Name: tc.loader, Arguments: tc.arguments})
			want := "no tool named \"" + tc.refused + "\""
			if len(ran) != 0 || len(results) != 1 || !strings.Contains(results[0], want) {
				t.Fatalf("ran %q, results %q, want %s and nothing run", ran, results, want)
			}
		})
	}
}

func TestLoopRunsParallelDeferredCallsTogether(t *testing.T) {
	reads := newMeeting(2)
	look := toolloop.Tool{
		ToolSpec: llm.ToolSpec{Name: "look", Parameters: json.RawMessage(`{"type":"object"}`)},
		Deferred: true,
		Parallel: true,
		Run: func(ctx context.Context, _ json.RawMessage) (string, error) {
			return "saw", reads.attend(ctx)
		},
	}
	call := llm.ToolCall{Name: mcp.RunToolName, Arguments: `{"name":"look","arguments":{}}`}
	first, second := call, call
	first.ID, second.ID = "first", "second"
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
		if index == 0 {
			return toolCallsReply(first, second)
		}
		return submitReply(executeMarkdown(), "done")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageExecute, func(l *toolloop.Loop) {
		l.Builtins = []string{}
		l.Tools = []toolloop.Tool{look}
	})
	if _, err := loop.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if results := srv.request(1).toolResults(); !slices.Equal(results, []string{"saw", "saw"}) {
		t.Fatalf("results = %q, want both deferred reads to have overlapped", results)
	}
}

func TestLoopShowsAndWatchesRunToolAsTheRealTool(t *testing.T) {
	var ran, events, watched []string
	_, hts := newScript(t, func(index int, _ wireRequest) string {
		if index == 0 {
			return toolCallsReply(runWrite(`{"path":"a"}`))
		}
		return submitReply(executeMarkdown(), "done")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageExecute, func(l *toolloop.Loop) {
		l.Builtins = []string{}
		l.Tools = []toolloop.Tool{deferredWrite(&ran)}
		l.Gate = toolloop.AllowAll
		l.OnEvent = func(event toolloop.LoopEvent) {
			if event.Kind == toolloop.LoopToolStart {
				events = append(events, event.Name+" "+event.Text)
			}
		}
		l.Watch = func(_ context.Context, tool string, args json.RawMessage) func() {
			watched = append(watched, tool+" "+string(args))
			return func() {}
		}
	})
	if _, err := loop.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := []string{`write {"path":"a"}`}
	if !slices.Equal(events, want) || !slices.Equal(watched, want) {
		t.Fatalf("events %q, watched %q, want both to be %q", events, watched, want)
	}
}

func TestLoopRefusesOnlyTheDeferredToolWhoseSchemaDoesNotParse(t *testing.T) {
	var ran []string
	broken := deferredWrite(&ran)
	broken.Name, broken.Parameters = "broken", nil
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
		if index == 0 {
			return toolCallsReply(llm.ToolCall{ID: "bad", Name: mcp.RunToolName, Arguments: `{"name":"broken","arguments":{"path":"b"}}`}, runWrite(`{"path":"a"}`))
		}
		return submitReply(executeMarkdown(), "done")
	})
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageExecute, func(l *toolloop.Loop) {
		l.Builtins = []string{}
		l.Tools = []toolloop.Tool{broken, deferredWrite(&ran)}
		l.Gate = toolloop.AllowAll
	})
	if _, err := loop.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if offered := srv.request(0).toolNames(t); offered["broken"] {
		t.Fatalf("offered tools = %v, want the deferred broken tool to stay hidden", offered)
	}
	results := srv.request(1).toolResults()
	if !slices.Equal(ran, []string{`{"path":"a"}`}) || len(results) != 2 || !strings.Contains(results[0], "broken: ") {
		t.Fatalf("ran %q, results %q, want the schema error of broken and only write run", ran, results)
	}
}

func TestLoopGatesRunToolUnderTheRealToolsNameAndArguments(t *testing.T) {
	var gated []llm.ToolCall
	ran, results, _ := runDeferred(t, func(_ context.Context, call llm.ToolCall) error {
		gated = append(gated, call)
		return errors.New("refused by the stage")
	}, runWrite(`{"path":"a"}`))
	if len(gated) != 1 || gated[0].Name != toolloop.WriteToolName || gated[0].Arguments != `{"path":"a"}` {
		t.Fatalf("gated = %+v, want write with its own arguments", gated)
	}
	if len(ran) != 0 || len(results) != 1 || !strings.Contains(results[0], "refused by the stage") {
		t.Fatalf("ran %q, results %q, want the gate's refusal and nothing run", ran, results)
	}
}

func TestLoopRefusesRunToolArgumentsThatFailTheSchema(t *testing.T) {
	ran, results, _ := runDeferred(t, toolloop.AllowAll, runWrite(`{"path":{"name":"a"}}`))
	if len(ran) != 0 || len(results) != 1 || !strings.Contains(results[0], "/path") {
		t.Fatalf("ran %q, results %q, want a refusal that names /path and nothing run", ran, results)
	}
}

func TestLoopGatesRunToolWithAMisspelledArgumentsKey(t *testing.T) {
	var gated []string
	ran, results, _ := runDeferred(t, func(_ context.Context, call llm.ToolCall) error {
		gated = append(gated, call.Name)
		return nil
	}, llm.ToolCall{ID: "run", Name: mcp.RunToolName, Arguments: `{"name":"write","Argu_ments":{"path":"a"}}`})
	if !slices.Equal(gated, []string{toolloop.WriteToolName}) || !slices.Equal(ran, []string{`{"path":"a"}`}) {
		t.Fatalf("gated %q, ran %q, results %q, want write gated and run with the renamed arguments", gated, ran, results)
	}
}

func TestLoopGatesAProgramWithAMisspelledArgvKeyUnderTheSchemasName(t *testing.T) {
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
		if index == 0 {
			return toolReply("call_0", toolloop.RunProgramToolName, `{"arg_v":["git","commit","-m","x"]}`)
		}
		return submitValueReply(discoverMarkdown(), "advance", discoverValue)
	})
	var gated []string
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageDiscover, func(l *toolloop.Loop) {
		l.Gate = func(_ context.Context, call llm.ToolCall) error {
			gated = append(gated, call.Arguments)
			return errors.New("refused by the stage")
		}
	})
	if _, err := loop.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if want := []string{`{"argv":["git","commit","-m","x"]}`}; !slices.Equal(gated, want) {
		t.Fatalf("gate saw %q, want %q so that a gate reading argv cannot be bypassed by a misspelled key", gated, want)
	}
	if results := srv.request(1).toolResults(); len(results) != 1 || !strings.Contains(results[0], "refused by the stage") {
		t.Fatalf("tool results = %q, want the gate's refusal", results)
	}
}

func TestLoopOffersNoLoadOrRunWhenNothingIsDeferred(t *testing.T) {
	var ran []string
	srv, hts := newScript(t, func(index int, _ wireRequest) string {
		if index == 0 {
			return toolCallsReply(runWrite(`{"path":"a"}`))
		}
		return submitReply(executeMarkdown(), "done")
	})
	eager := deferredWrite(&ran)
	eager.Deferred = false
	loop := testLoop(t, hts.URL, t.TempDir(), spec.StageExecute, func(l *toolloop.Loop) {
		l.Builtins = []string{}
		l.Tools = []toolloop.Tool{eager}
		l.Gate = toolloop.AllowAll
	})
	if _, err := loop.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	offered := srv.request(0).toolNames(t)
	if offered[mcp.LoadToolName] || offered[mcp.RunToolName] {
		t.Fatalf("offered tools = %v, want neither load_tool nor run_tool", offered)
	}
	if results := srv.request(1).toolResults(); len(ran) != 0 || len(results) != 1 || !strings.Contains(results[0], toolloop.ErrUnknownTool.Error()) {
		t.Fatalf("ran %q, results %q, want run_tool taken for an unknown tool", ran, results)
	}
}

func TestTheStderrOfAFailedScriptRunIsGated(t *testing.T) {
	root := t.TempDir()
	tools, err := toolloop.WorkspaceTools(root)
	if err != nil {
		t.Fatal(err)
	}
	program := tools[slices.IndexFunc(tools, func(tool toolloop.Tool) bool { return tool.Name == toolloop.RunProgramToolName })]
	program = toolloop.Gated(modelio.NewGate(hider{}), root, program)
	script := tools[slices.IndexFunc(tools, func(tool toolloop.Tool) bool { return tool.Name == toolloop.RunScriptToolName })]
	ctx := toolloop.WithScriptHost(t.Context(), func(ctx context.Context, _ string, args json.RawMessage) (string, int, error) {
		out, err := program.Run(ctx, args)
		return out, 0, err
	})
	got, err := script.Run(ctx, json.RawMessage(`{"code":"_, _, err := run(\"go\", \"help\", \"s3c\" + \"ret\")\nfmt.Println(strings.Contains(err.Error(), \"help {{secret:x}}\"), strings.Contains(err.Error(), \"s3c\" + \"ret\"))"}`))
	if err != nil || !strings.HasPrefix(got, "true false\n") {
		t.Fatalf("run_script = %q with error %v, want the error to hold stderr with the secret replaced", got, err)
	}
}
