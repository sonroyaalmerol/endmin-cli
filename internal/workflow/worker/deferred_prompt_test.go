package worker

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

func TestAWorkerIsToldOfADeferredToolByNameAndNotGivenItsPrompt(t *testing.T) {
	const guidance = "Deploy guidance for the model."
	var sent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		sent = string(body)
		w.Header().Set("Content-Type", "application/json")
		if _, err := io.WriteString(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"s","type":"function","function":{"name":"submit_output","arguments":"{\"markdown\":\"## Changes\\nnone\\n\\n## Checks\\nnone\\n\",\"outcome\":\"done\"}"}}]}}]}`); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	deferred := func(name string) toolkit.Tool {
		return toolkit.Tool{Spec: adapter.ToolSpec{Name: name, Parameters: []byte(`{"type":"object"}`), Prompt: prompt.Content(guidance), Deferred: true}}
	}
	cfg := Config{
		Client:    &llm.Client{Providers: map[string]spec.Provider{"test": {BaseURL: server.URL, Tools: spec.BoolPtr(true)}}, Keys: testkit.Keys{"test": testkit.TestKey}},
		Stage:     spec.StageImplement,
		Tools:     []toolkit.Tool{deferred("deploy_probe"), deferred("archive_probe")},
		Workspace: t.TempDir(),
	}
	feed := &Feed{monitor: NewMonitor(nil, ""), role: spec.Scout, model: "test/model"}
	if _, err := RunLoop(context.Background(), nil, feed, loopFor(cfg, "test/model", "deploy", func(string) {})); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sent, "The tools: archive_probe, deploy_probe.") {
		t.Fatalf("request = %s, want load_tool to list the deferred names in order", sent)
	}
	if strings.Contains(sent, guidance) {
		t.Fatalf("request = %s, want a deferred tool's prompt left for load_tool to give", sent)
	}
}
