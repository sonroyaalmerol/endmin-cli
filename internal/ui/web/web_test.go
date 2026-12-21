package web

import (
	"bufio"
	"bytes"
	"context"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

func serve(t *testing.T) (*httptest.Server, http.Handler) {
	t.Helper()
	return serveWith(t, nil)
}

type fakeDaemon struct{}

func (fakeDaemon) Status(context.Context) (app.DaemonStatus, error) {
	return app.DaemonStatus{}, nil
}

func (fakeDaemon) Restart() error { return nil }

func (fakeDaemon) Stop() error { return nil }

func (fakeDaemon) Logs(int) (string, error) { return "", nil }

func serveWith(t *testing.T, d app.Daemon) (*httptest.Server, http.Handler) {
	t.Helper()
	dir := t.TempDir()
	store, err := settings.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	agent := testkit.NewACPHost()
	agent.SetScript(testkit.Script{Delay: 5 * time.Millisecond, MessageChunks: []string{"The **parser** <script>", "alert(1)</script> is ", "[fine](javascript:alert(1))."}})
	c, err := core.New(core.WithAgentDir(dir), core.WithStarter(agent.Starter()), core.WithSettings(store), core.WithRunStore(),
		core.WithLogger(slog.New(slog.DiscardHandler)), core.WithCancelGrace(500*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	ctx, cancel := context.WithCancel(context.Background())
	screens := app.NewScreens(ctx, app.Options{Backend: app.CoreBackend(c), Config: settings.NewConfigService(store, dir, t.TempDir(), nil), AgentDir: dir, Home: testkit.GitRepo(t), Daemon: d}, nil)
	t.Cleanup(func() { cancel(); screens.Close() })
	handler, err := New(Options{Screens: screens})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server, handler
}

// follow reads a screen's changes until one has every word, and gives the
// last id with all that came.
func follow(t *testing.T, server *httptest.Server, id, since string, words ...string) (string, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/screen/"+id, nil)
	if err != nil {
		t.Fatal(err)
	}
	if since != "" {
		r.Header.Set("Last-Event-ID", since)
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var all strings.Builder
	last := ""
	for lines := bufio.NewScanner(resp.Body); ; {
		lines.Buffer(nil, 1<<20)
		for lines.Scan() {
			line := lines.Text()
			if rest, ok := strings.CutPrefix(line, "id: "); ok {
				last = rest
			}
			all.WriteString(strings.TrimPrefix(line, "data: ") + "\n")
			if line != "" {
				continue
			}
			missing := false
			for _, word := range words {
				missing = missing || !strings.Contains(all.String(), word)
			}
			if !missing {
				return last, all.String()
			}
		}
		t.Fatalf("the screen never showed %q: %s", words, all.String())
	}
}

func do(t *testing.T, server *httptest.Server, id string, fields url.Values) {
	t.Helper()
	resp, err := http.PostForm(server.URL+"/screen/"+id, fields)
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("answer = %s, %v", resp.Status, err)
	}
}

func TestAConversationInTheBrowser(t *testing.T) {
	server, _ := serve(t)
	follow(t, server, "one", "", `data-slot="write"`, "/model")
	do(t, server, "one", url.Values{"do": {"send"}, "value": {"Look <b>here</b>"}, "n": {"1"}})
	// Sent twice, as a browser does that did not hear back.
	do(t, server, "one", url.Values{"do": {"send"}, "value": {"Look <b>here</b>"}, "n": {"1"}})
	last, page := follow(t, server, "one", "", "<strong>parser</strong>", "fine", `data-op="run"`)
	if strings.Contains(page, "<script>") || strings.Contains(page, "javascript:") || strings.Contains(page, "<b>here</b>") {
		t.Errorf("what was said runs in the page: %s", page)
	}
	if n := strings.Count(page, `class="message"`); n != 1 {
		t.Errorf("the message shows %d times", n)
	}
	do(t, server, "one", url.Values{"do": {"/effort"}, "n": {"2"}})
	_, more := follow(t, server, "one", last, `class="list"`, "Thinking")
	if strings.Contains(more, "Look &lt;b&gt;") {
		t.Error("a browser that comes back is sent all of it again")
	}
	// A tab of its own has a screen of its own.
	if _, other := follow(t, server, "two", "", `data-slot="write"`); strings.Contains(other, `class="message"`) || strings.Contains(other, `class="list"`) {
		t.Error("one tab shows what another does")
	}
	do(t, server, "three", url.Values{"do": {"/nothing-like-it"}})
}

func TestFilesAreUploaded(t *testing.T) {
	server, _ := serve(t)
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for name, value := range map[string]string{"do": "send", "value": "Read [File #1: a.bin]", "label": "[File #1: a.bin]"} {
		if err := form.WriteField(name, value); err != nil {
			t.Fatal(err)
		}
	}
	file, err := form.CreateFormFile("file", "a.bin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte{0xff, 0xfe}); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(server.URL+"/screen/f", form.FormDataContentType(), &body)
	if err != nil || resp.Body.Close() != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("answer = %+v, %v", resp, err)
	}
	follow(t, server, "f", "", "a.bin is neither text nor an image", `data-do="draft"`)
}

func TestOnlyTheUserGetsIn(t *testing.T) {
	_, handler := serve(t)
	ask := func(handler http.Handler, method, from, host, origin string) int {
		r := httptest.NewRequest(method, "/screen/x", strings.NewReader("do=%2Fsession"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.RemoteAddr, r.Host = netip.MustParseAddrPort(from).String(), host
		if origin != "" {
			r.Header.Set("Origin", origin)
			r.Header.Set("Sec-Fetch-Site", "cross-site")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Code
	}
	for _, one := range []struct {
		name               string
		from, host, origin string
		tailnet            bool
		want               int
	}{
		{name: "this machine", from: "127.0.0.1:5", host: "127.0.0.1:7878", want: 204},
		{name: "by name", from: "[::1]:5", host: "localhost:7878", want: 204},
		{name: "a page whose name points here", from: "127.0.0.1:5", host: "evil.example", want: 403},
		{name: "a page of elsewhere", from: "127.0.0.1:5", host: "localhost:7878", origin: "https://evil.example", want: 403},
		{name: "another machine", from: "192.0.2.7:5", host: "192.0.2.1:7878", want: 403},
		{name: "another machine as this one", from: "192.0.2.7:5", host: "localhost:7878", want: 403},
		{name: "the tailnet", from: "100.64.0.7:5", host: "box.tail.ts.net", tailnet: true, want: 204},
	} {
		h := handler
		if one.tailnet {
			h = Trusted(handler)
		}
		if got := ask(h, http.MethodPost, one.from, one.host, one.origin); got != one.want {
			t.Errorf("%s: %d, want %d", one.name, got, one.want)
		}
	}
}

func TestDaemonStopFromLocalhostAsksForConfirmation(t *testing.T) {
	server, handler := serveWith(t, fakeDaemon{})
	r := httptest.NewRequest(http.MethodPost, "/screen/one", strings.NewReader(url.Values{"do": {"send"}, "value": {"/daemon stop"}, "n": {"1"}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.RemoteAddr, r.Host = "127.0.0.1:5", "localhost:7878"
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusNoContent {
		t.Fatalf("local POST answered %d, want %d", w.Code, http.StatusNoContent)
	}
	follow(t, server, "one", "", "Stop the daemon?")
}

func TestDaemonStopFromTailnetIsRefused(t *testing.T) {
	server, handler := serveWith(t, fakeDaemon{})
	r := httptest.NewRequest(http.MethodPost, "/screen/two", strings.NewReader(url.Values{"do": {"send"}, "value": {"/daemon stop"}, "n": {"1"}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.RemoteAddr, r.Host = "100.64.0.7:5", "box.tail.ts.net"
	w := httptest.NewRecorder()
	Trusted(handler).ServeHTTP(w, r)
	if w.Code != http.StatusNoContent {
		t.Fatalf("trusted POST answered %d, want %d", w.Code, http.StatusNoContent)
	}
	_, page := follow(t, server, "two", "", "daemon stop is only allowed from a local connection")
	if strings.Contains(page, "Stop the daemon?") {
		t.Fatal("a tailnet frontend opened the stop confirmation dialog")
	}
}

// TestEveryComponentIsDrawn draws what the terminal's tests do, so that
// neither frontend lacks one.
func TestEveryComponentIsDrawn(t *testing.T) {
	evil := `"><img src=x onerror=alert(1)>`
	for _, node := range []view.Node{
		{Kind: view.Text, Text: evil}, {Kind: view.Text, Marker: evil, State: view.Running, Text: evil}, {Kind: view.Text, Spans: []view.Span{{Text: evil, Tone: view.Error}}}, {Kind: view.Markdown, Text: evil},
		{Kind: view.Code, Text: evil}, {Kind: view.Message, Text: evil}, {Kind: view.Notice, Text: evil}, {Kind: view.Rule, Label: evil, Detail: evil},
		{Kind: view.Diff, Label: evil, Lines: []view.Line{{Op: "+", New: 1, Text: evil}, {Op: "~"}, {Op: "-", Old: 1, Text: evil}}},
		{Kind: view.Block, Label: evil, Detail: evil, Text: evil, Fold: true, Folded: true, Peek: 2, State: view.Done, Took: 5, Children: []view.Node{{Kind: view.Code, Text: evil}}},
		{Kind: view.Block, Label: evil, Fold: true, Tail: true, Peek: 2, State: view.Running, Since: 5, Children: []view.Node{{Kind: view.Notice, Text: evil}}},
		{Kind: view.Block, Label: evil, Actions: []view.Action{{Do: evil, Key: evil, Label: evil}}}, {Kind: view.Row, Children: []view.Node{{Kind: view.Text, Text: evil, End: true, Do: evil}}},
		{Kind: view.Image, Label: evil, Lang: "image/png", Data: []byte(evil)}, {Kind: view.Table, Label: evil, Columns: []view.Column{{Label: evil}}, Rows: [][]view.Cell{{{Text: evil}}}},
		{Kind: view.Chart, Points: []view.Point{{Label: evil, Value: 2, Text: evil}}}, {Kind: view.Spark, Points: []view.Point{{Value: 2, Text: evil}}},
		{Kind: view.Status, Label: evil, Detail: evil, Since: 1}, {Kind: view.List, Label: evil, Detail: evil, Text: evil, Options: []view.Option{{ID: evil, Label: evil, Detail: evil, Tag: evil, Doc: evil, Search: evil, Current: true}}},
		{Kind: view.List, Label: evil, Empty: evil}, {Kind: view.Field, Label: evil, Text: evil, Detail: evil, Value: evil, Hint: evil, URL: "javascript:alert(1)", Open: true}, {Kind: view.Field, Label: evil, Lang: "text", Value: evil},
		{Kind: view.Composer, Hint: evil, Options: []view.Option{{ID: evil, Label: evil}}, Children: []view.Node{{Kind: view.List, Value: evil, Options: []view.Option{{ID: evil, Label: evil}}}}},
		{Kind: "of a later release", Text: evil},
	} {
		node.ID = "n"
		var p page
		p.node(node)
		out := p.String()
		if !strings.Contains(out, "img src=x") && node.Kind != view.Image && node.Kind != view.Markdown {
			t.Errorf("%s leaves out what it says: %s", node.Kind, out)
		}
		if strings.Contains(out, "<img src=x") || regexp.MustCompile(`href="javascript`).MatchString(out) {
			t.Errorf("%s lets what it says run: %s", node.Kind, out)
		}
	}
}
