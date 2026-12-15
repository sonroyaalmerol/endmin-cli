package webui

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/core"
)

func TestFlowJSONEndpoint(t *testing.T) {
	s, _, _ := newTestServer(t)
	addSyntheticRecord(t, s, "run-flow", core.Event{Type: "policy_violation", Data: map[string]any{"reason": "writes outside cwd"}})
	resp := get(t, s, "/runs/run-flow/flow", nil)
	if resp.Code != http.StatusOK {
		t.Fatalf("GET flow status = %d", resp.Code)
	}
	if ct := resp.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("content type = %q", ct)
	}
	var delta flowDelta
	if err := json.Unmarshal(resp.Body.Bytes(), &delta); err != nil {
		t.Fatalf("decode flow delta: %v", err)
	}
	if delta.RunID != "run-flow" {
		t.Fatalf("run id = %q", delta.RunID)
	}
	if len(delta.Nodes) < 1 {
		t.Fatalf("nodes = %d, want >= 1", len(delta.Nodes))
	}
	if !delta.Ended {
		t.Fatal("delta ended = false")
	}
	if !strings.Contains(resp.Body.String(), `"title"`) {
		t.Fatalf("flow snapshot missing title field: %s", resp.Body.String())
	}
	unknown := get(t, s, "/runs/missing/flow", nil)
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("unknown flow status = %d", unknown.Code)
	}
}

func TestFlowPages(t *testing.T) {
	s, _, _ := newTestServer(t)
	addSyntheticRecord(t, s, "run-flow")
	list := get(t, s, "/flows", nil)
	if list.Code != http.StatusOK {
		t.Fatalf("GET /flows status = %d", list.Code)
	}
	body := list.Body.String()
	for _, want := range []string{"Agent Flows", historyBanner, "run-flow", "/flows/run-flow"} {
		if !strings.Contains(body, want) {
			t.Fatalf("flow list missing %q", want)
		}
	}
	page := get(t, s, "/flows/run-flow", nil)
	if page.Code != http.StatusOK {
		t.Fatalf("GET /flows/run-flow status = %d", page.Code)
	}
	pageBody := page.Body.String()
	for _, want := range []string{"data-flow-run", "data-flow-snapshot=\"/runs/run-flow/flow\"", "data-flow-stream=\"/runs/run-flow/flow/stream\"", "id=\"flow-app\"", "class=\"flow-app\"", "id=\"flow-duration\"", "data-started", "/static/flow.js", "/static/flow.css"} {
		if !strings.Contains(pageBody, want) {
			t.Fatalf("flow page missing %q", want)
		}
	}
	for _, unwanted := range []string{"vendor/cytoscape", "id=\"flow-canvas\"", "flow-swatch-running"} {
		if strings.Contains(pageBody, unwanted) {
			t.Fatalf("flow page still contains %q", unwanted)
		}
	}
	unknown := get(t, s, "/flows/missing", nil)
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("unknown flow page status = %d", unknown.Code)
	}
}

func TestFlowStreamEndsForFinishedRun(t *testing.T) {
	s, _, _ := newTestServer(t)
	addSyntheticRecord(t, s, "run-flow", core.Event{Type: "tools_update", Data: map[string]any{"tools": []string{"read_file"}}})
	resp := get(t, s, "/runs/run-flow/flow/stream", map[string]string{"Last-Event-ID": "0"})
	if resp.Code != http.StatusOK {
		t.Fatalf("GET flow stream status = %d", resp.Code)
	}
	body := resp.Body.String()
	if !strings.Contains(body, "event: flow") {
		t.Fatalf("stream missing flow event: %q", body)
	}
	if !strings.Contains(body, "event: end") {
		t.Fatalf("stream missing end event: %q", body)
	}
	data := ""
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "data: ") && strings.Contains(line, "runId") {
			data = strings.TrimPrefix(line, "data: ")
			break
		}
	}
	if data == "" {
		t.Fatalf("stream missing flow payload: %q", body)
	}
	var delta flowDelta
	if err := json.Unmarshal([]byte(data), &delta); err != nil {
		t.Fatalf("decode stream payload: %v", err)
	}
	if len(delta.Nodes) < 1 {
		t.Fatalf("stream nodes = %d, want >= 1", len(delta.Nodes))
	}
}

func TestFlowPagesKeepCSP(t *testing.T) {
	s, _, _ := newTestServer(t)
	resp := get(t, s, "/flows", nil)
	const want = "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; connect-src 'self'"
	if got := resp.Header().Get("Content-Security-Policy"); got != want {
		t.Fatalf("CSP = %q", got)
	}
}

func TestFlowAssets(t *testing.T) {
	s, _, _ := newTestServer(t)
	css := get(t, s, "/static/flow.css", nil)
	if css.Code != http.StatusOK {
		t.Fatalf("GET /static/flow.css status = %d", css.Code)
	}
	if ct := css.Header().Get("Content-Type"); !strings.Contains(ct, "text/css") {
		t.Fatalf("flow.css content type = %q", ct)
	}
	if css.Body.Len() == 0 {
		t.Fatal("flow.css body empty")
	}
	js := get(t, s, "/static/flow.js", nil)
	if js.Code != http.StatusOK {
		t.Fatalf("GET /static/flow.js status = %d", js.Code)
	}
	if ct := js.Header().Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Fatalf("flow.js content type = %q", ct)
	}
	if js.Body.Len() == 0 {
		t.Fatal("flow.js body empty")
	}
}
