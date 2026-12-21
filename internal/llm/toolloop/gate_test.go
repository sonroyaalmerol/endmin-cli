package toolloop_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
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
			return testkit.LLMToolCall("c3", "bash", `{"command":"test {{secret:x}} = s3cre\"\"t && echo filled in; echo is {{secret:x}}"}`)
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
	for _, want := range []string{"The key is {{secret:x}}.", "KEY={{secret:x}}", "login {{secret:x}} failed", `filled in\nis {{secret:x}}`} {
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
