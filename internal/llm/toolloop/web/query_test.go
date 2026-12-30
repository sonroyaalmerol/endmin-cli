package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

func TestFetchKeepsLinksAndLayout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if _, err := w.Write([]byte(`<html><head><title>Widgets &amp; more</title><style>p{color:red}</style></head><body><script>alert(1)</script>
<h2>Install</h2><p>See the <a href="/docs/setup">setup guide</a>.</p><img src="data:image/png;base64,AAAA"><pre><code>go get example.com/widget</code></pre>
<table><tr><th>Flag</th><th>Use</th></tr><tr><td>-v</td><td>verbose</td></tr></table></body></html>`)); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	text, err := NewWebClient().Fetch(t.Context(), srv.URL+"/start")
	must.OK(t, err)
	for _, want := range []string{"Widgets & more\n\n", "## Install", "[setup guide](" + srv.URL + "/docs/setup)", "go get example.com/widget", "| -v"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in:\n%s", want, text)
		}
	}
	for _, not := range []string{"alert", "color:red", "base64"} {
		if strings.Contains(text, not) {
			t.Errorf("%q left in:\n%s", not, text)
		}
	}
}

func TestSearchPairsEachResultWithItsOwnSnippet(t *testing.T) {
	results, err := parseDDG([]byte(`<div class="result"><a class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fone.example%2F&amp;rut=x">One</a></div>
<div class="result"><a rel="nofollow" class="result__a" href="https://two.example/">Two <b>words</b></a><a class="result__snippet" href="x">About &lt;two&gt;</a></div>`))
	if err != nil || len(results) != 2 {
		t.Fatalf("results %v, %v", results, err)
	}
	if results[0] != (searchResult{Title: "One", URL: "https://one.example/"}) || results[1] != (searchResult{Title: "Two words", URL: "https://two.example/", Snippet: "About <two>"}) {
		t.Fatalf("results %+v", results)
	}
}

func TestPlainQueryDropsOperators(t *testing.T) {
	got := plainQuery(`"NimbleMarkets/ntcharts" "v2" OR "bubbletea/v2" OR "charm.land" site:github.com -old`)
	if want := "NimbleMarkets/ntcharts v2 bubbletea/v2 charm.land"; got != want {
		t.Fatalf("plainQuery = %q, want %q", got, want)
	}
}
