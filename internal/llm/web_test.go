package llm_test

import (
	"context"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type request struct {
	Path   string
	Query  string
	Count  string
	Token  string
	Accept string
}

func serve(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}

func TestSearchBrave(t *testing.T) {
	seen := make(chan request, 1)
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		seen <- request{Query: r.URL.Query().Get("q"), Count: r.URL.Query().Get("count"), Token: r.Header.Get("X-Subscription-Token"), Accept: r.Header.Get("Accept")}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"web":{"results":[{"title":"Go &amp; More","url":"https://go.dev/","description":"The <b>Go</b> language"}]}}`)
	})
	client := llm.NewWebClient()
	client.BraveURL = server.URL
	client.Env = func(string) string { return "secret" }
	text, err := client.Search(context.Background(), "go", 7)
	if err != nil {
		t.Fatal(err)
	}
	if text != "1. Go & More\n   https://go.dev/\n   The Go language" {
		t.Fatalf("search text = %q", text)
	}
	got := <-seen
	if got.Query != "go" || got.Count != "7" {
		t.Fatalf("request = %+v", got)
	}
	if got.Token != "secret" {
		t.Fatalf("token = %q", got.Token)
	}
	if !strings.Contains(got.Accept, "application/json") {
		t.Fatalf("accept = %q", got.Accept)
	}
}

func TestSearchDDG(t *testing.T) {
	seen := make(chan request, 1)
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		seen <- request{Query: r.URL.Query().Get("q")}
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, `<div class="result"><a class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fgo.dev%2F&amp;rut=abc">Go &amp; More</a><a class="result__snippet" href="https://go.dev/">The <b>Go</b> language &amp; tools</a></div>`)
	})
	client := llm.NewWebClient()
	client.DDGURL = server.URL
	client.Env = func(string) string { return "" }
	text, err := client.Search(context.Background(), "golang", 3)
	if err != nil {
		t.Fatal(err)
	}
	if text != "1. Go & More\n   https://go.dev/\n   The Go language & tools" {
		t.Fatalf("search text = %q", text)
	}
	if got := <-seen; got.Query != "golang" {
		t.Fatalf("query = %q", got.Query)
	}
}

func TestSearchDDGCapsCount(t *testing.T) {
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, `<a class="result__a" href="https://a.test/">A</a><a class="result__snippet">a</a><a class="result__a" href="https://b.test/">B</a><a class="result__snippet">b</a><a class="result__a" href="https://c.test/">C</a><a class="result__snippet">c</a><a class="result__a" href="https://d.test/">D</a><a class="result__snippet">d</a>`)
	})
	client := llm.NewWebClient()
	client.DDGURL = server.URL
	client.Env = func(string) string { return "" }
	text, err := client.Search(context.Background(), "letters", 2)
	if err != nil {
		t.Fatal(err)
	}
	if text != "1. A\n   https://a.test/\n   a\n2. B\n   https://b.test/\n   b" {
		t.Fatalf("search text = %q", text)
	}
	if got := strings.Count(text, "\n   https://"); got != 2 {
		t.Fatalf("results = %d", got)
	}
}

func TestSearchEnvSelectsBackend(t *testing.T) {
	paths := make(chan string, 2)
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		paths <- r.URL.Path
		switch r.URL.Path {
		case "/brave":
			_, _ = fmt.Fprint(w, `{"web":{"results":[{"title":"Brave","url":"https://brave.test/","description":"brave hit"}]}}`)
		default:
			_, _ = fmt.Fprint(w, `<a class="result__a" href="https://ddg.test/">DDG</a><a class="result__snippet">ddg hit</a>`)
		}
	})
	client := llm.NewWebClient()
	client.BraveURL = server.URL + "/brave"
	client.DDGURL = server.URL + "/ddg"
	client.Env = func(string) string { return "" }
	text, err := client.Search(context.Background(), "q", 1)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "ddg hit") {
		t.Fatalf("search text = %q", text)
	}
	if got := <-paths; got != "/ddg" {
		t.Fatalf("path = %q", got)
	}
	client.Env = func(string) string { return "secret" }
	text, err = client.Search(context.Background(), "q", 1)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "brave hit") {
		t.Fatalf("search text = %q", text)
	}
	if got := <-paths; got != "/brave" {
		t.Fatalf("path = %q", got)
	}
}

func TestSearchClampsCount(t *testing.T) {
	counts := make(chan string, 2)
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		counts <- r.URL.Query().Get("count")
		_, _ = fmt.Fprint(w, `{"web":{"results":[{"title":"A","url":"https://a.test/","description":"a"}]}}`)
	})
	client := llm.NewWebClient()
	client.BraveURL = server.URL
	client.Env = func(string) string { return "secret" }
	if _, err := client.Search(context.Background(), "a", 99); err != nil {
		t.Fatal(err)
	}
	if got := <-counts; got != "10" {
		t.Fatalf("count = %q", got)
	}
	if _, err := client.Search(context.Background(), "a", 0); err != nil {
		t.Fatal(err)
	}
	if got := <-counts; got != "5" {
		t.Fatalf("count = %q", got)
	}
}

func TestSearchEmptyQuery(t *testing.T) {
	client := llm.NewWebClient()
	if _, err := client.Search(context.Background(), "   ", 5); !errors.Is(err, llm.ErrWebEmptyQuery) {
		t.Fatalf("error = %v, want ErrEmptyQuery", err)
	}
}

func TestSearchNoResults(t *testing.T) {
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `<html><body>nothing here</body></html>`)
	})
	client := llm.NewWebClient()
	client.DDGURL = server.URL
	client.Env = func(string) string { return "" }
	if _, err := client.Search(context.Background(), "missing", 5); !errors.Is(err, llm.ErrWebNoResults) {
		t.Fatalf("error = %v, want ErrNoResults", err)
	}
}

func TestFetchHTML(t *testing.T) {
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, `<html><head><style>.x{color:red}</style><script>alert("script-content")</script></head><body><h1>Hello World</h1><p>A &amp; B</p><p>style-content</p></body></html>`)
	})
	client := llm.NewWebClient()
	text, err := client.Fetch(context.Background(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "Hello World") || !strings.Contains(text, "A & B") {
		t.Fatalf("text = %q", text)
	}
	if strings.Contains(text, "script-content") || strings.Contains(text, "color:red") {
		t.Fatalf("text keeps script or style content: %q", text)
	}
}

func TestFetchStatus(t *testing.T) {
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	client := llm.NewWebClient()
	if _, err := client.Fetch(context.Background(), server.URL); !errors.Is(err, llm.ErrWebStatus) {
		t.Fatalf("error = %v, want ErrStatus", err)
	}
}

func TestFetchScheme(t *testing.T) {
	client := llm.NewWebClient()
	if _, err := client.Fetch(context.Background(), "file:///etc/passwd"); !errors.Is(err, llm.ErrWebScheme) {
		t.Fatalf("error = %v, want ErrScheme", err)
	}
}

func TestFetchTruncates(t *testing.T) {
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = fmt.Fprint(w, "0123456789ABCDEF")
	})
	client := llm.NewWebClient()
	client.MaxText = 10
	text, err := client.Fetch(context.Background(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if text != "0123456789\n[truncated]" {
		t.Fatalf("text = %q", text)
	}
}

func TestFetchCancelled(t *testing.T) {
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "body")
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	client := llm.NewWebClient()
	if _, err := client.Fetch(ctx, server.URL); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}

func TestTools(t *testing.T) {
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/page" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprint(w, `<html><body><p>Page body</p></body></html>`)
			return
		}
		_, _ = fmt.Fprint(w, `<a class="result__a" href="https://go.dev/">Go</a><a class="result__snippet">language</a>`)
	})
	client := llm.NewWebClient()
	client.DDGURL = server.URL + "/search"
	client.Env = func(string) string { return "" }
	tools := client.Tools()
	if len(tools) != 2 {
		t.Fatalf("tools = %d, want 2", len(tools))
	}
	index := map[string]int{}
	for i, tool := range tools {
		index[tool.Name] = i
		if len(tool.Parameters) == 0 {
			t.Fatalf("%s has no schema", tool.Name)
		}
	}
	search, ok := index[llm.WebSearchToolName]
	if !ok {
		t.Fatalf("tools = %v, want %s", index, llm.WebSearchToolName)
	}
	fetch, ok := index[llm.WebFetchToolName]
	if !ok {
		t.Fatalf("tools = %v, want %s", index, llm.WebFetchToolName)
	}
	text, err := tools[search].Run(context.Background(), []byte(`{"query":"go","count":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "https://go.dev/") {
		t.Fatalf("search text = %q", text)
	}
	text, err = tools[fetch].Run(context.Background(), []byte(`{"url":"`+server.URL+`/page"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "Page body") {
		t.Fatalf("fetch text = %q", text)
	}
}
