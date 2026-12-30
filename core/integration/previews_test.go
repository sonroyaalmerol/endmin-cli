package integration_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/preview"
)

// TestAModelShowsWhatItBuilds calls the preview tool as an agent does, over
// the session's bridge, for a user on this machine.
func TestAModelShowsWhatItBuilds(t *testing.T) {
	t.Parallel()
	app := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(app.Close)
	_, port, _ := strings.Cut(strings.TrimPrefix(app.URL, "http://"), ":")
	for _, workflow := range []string{"coding", "ops"} {
		viewers := preview.NewViewers()
		service := preview.New(t.Context(), preview.Options{Viewers: viewers})
		t.Cleanup(func() { _ = service.Close() })
		starter := testkit.NewACPHost()
		answers := make(chan string, 8)
		starter.SetScript(testkit.Script{Delay: 5 * time.Millisecond, PromptHook: func(ctx context.Context, _ acp.PromptParams) {
			path, token, ok := testkit.BridgeFrom(starter.Fake().NewSessions())
			if !ok {
				return
			}
			result, err := testkit.CallBridge(ctx, path, token, "preview", map[string]any{"action": "open", "target": port})
			text := result.Text
			if err != nil {
				text = err.Error()
			}
			select {
			case answers <- text:
			default:
			}
		}})
		c := newCore(t, starter, core.WithPreviews(service))
		run, err := c.StartRun(context.Background(), core.Task{Text: "Show me the app", Cwd: testkit.GitRepo(t), WorkflowType: workflow})
		must.OK(t, err)
		select {
		case got := <-answers:
			if !strings.Contains(got, "http://localhost:"+port) {
				t.Errorf("%s: the tool answered %q", workflow, got)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("%s: the tool was not called", workflow)
		}
		if shown := service.List(run.ID()); len(shown) != 1 {
			t.Errorf("%s: the run shows %+v", workflow, shown)
		}
		must.OK(t, run.Close(context.Background()))
		if shown := service.List(run.ID()); len(shown) != 0 {
			t.Errorf("%s: the closed run still shows %+v", workflow, shown)
		}
	}
}
