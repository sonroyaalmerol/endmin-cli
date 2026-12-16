package browser

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	_ "image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
)

type yes struct{}

func (yes) HasUI() bool { return true }
func (yes) Select(_ context.Context, _ string, options []string) (string, bool) {
	return options[0], true
}

const page = `<!doctype html><title>Counter</title>
<h1>Counter</h1><p id="n">Count: 0</p>
<button onclick="n.textContent='Count: '+(++c);console.log('clicked',c)">Add</button>
<input aria-label="Name" onkeydown="if(event.key==='Enter'){hi.textContent='Hello, '+this.value}"><p id="hi"></p>
<script>var c=0;</script>`

func TestTheBrowserReadsAndUsesAPage(t *testing.T) {
	if os.Getenv("ENDMIN_E2E_BROWSER") == "" {
		t.Skip("set ENDMIN_E2E_BROWSER to drive a real browser; it downloads Playwright and Chromium once")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if _, err := w.Write([]byte(page)); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	b := New(Deps{Approver: yes{}, Dir: t.TempDir()})
	defer func() {
		if err := b.Close(); err != nil {
			t.Error(err)
		}
	}()
	tool := b.Tool()
	run := func(args map[string]any) string {
		t.Helper()
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		out, err := tool.Run(t.Context(), raw)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		t.Logf("%v ->\n%s", args["action"], out)
		return out
	}
	ref := func(snapshot, role string) string {
		t.Helper()
		m := regexp.MustCompile(role + ` "?[^\n]*\[ref=(e\d+)\]`).FindStringSubmatch(snapshot)
		if m == nil {
			t.Fatalf("no %s in:\n%s", role, snapshot)
		}
		return m[1]
	}
	if out, err := tool.Run(t.Context(), json.RawMessage(`{"action":"open","url":"file:///etc/passwd"}`)); err == nil {
		t.Fatalf("opened a file URL: %s", out)
	}
	whole := run(map[string]any{"action": "open", "url": srv.URL})
	if !strings.Contains(whole, "Page: Counter") || !strings.Contains(whole, "Count: 0") || strings.Contains(whole, "cursor=pointer") {
		t.Fatalf("open = %s", whole)
	}
	clicked := run(map[string]any{"action": "click", "ref": ref(whole, "button")})
	if !strings.Contains(clicked, "Changed since the last snapshot") || !strings.Contains(clicked, "Count: 1") || strings.Contains(clicked, "Counter\"") {
		t.Fatalf("click did not answer with only the change: %s", clicked)
	}
	filled := run(map[string]any{"action": "fill", "ref": ref(whole, "textbox"), "text": "Ana", "submit": true})
	if !strings.Contains(filled, "Hello, Ana") {
		t.Fatalf("fill = %s", filled)
	}
	if console := run(map[string]any{"action": "console"}); !strings.Contains(console, "clicked 1") {
		t.Fatalf("console = %s", console)
	}
	_, narrow, err := tool.Call(t.Context(), json.RawMessage(`{"action":"screenshot","width":390,"theme":"dark"}`))
	if err != nil || len(narrow) != 1 {
		t.Fatalf("phone screenshot: %d images, %v", len(narrow), err)
	}
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(narrow[0].Data)); err != nil || cfg.Width != 390 {
		t.Fatalf("phone screenshot is %d wide, %v", cfg.Width, err)
	}
	if _, _, err := tool.Call(t.Context(), json.RawMessage(`{"action":"screenshot","ref":"`+ref(whole, "button")+`"}`)); err != nil {
		t.Fatal(err)
	}
	shot, images, err := tool.Call(t.Context(), json.RawMessage(`{"action":"screenshot"}`))
	if err != nil || !strings.Contains(shot, ".png") || len(images) != 1 || images[0].MediaType != "image/png" {
		t.Fatalf("screenshot = %q, %d images, %v", shot, len(images), err)
	}
}
