package llm_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

type listerServer struct {
	requests atomic.Int64
	handler  func(w http.ResponseWriter, r *http.Request)
}

func newListerServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) (*listerServer, *httptest.Server) {
	t.Helper()
	state := &listerServer{handler: handler}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state.requests.Add(1)
		state.handler(w, r)
	}))
	t.Cleanup(srv.Close)
	return state, srv
}

func listerConfig(baseURL string) spec.ModelConfig {
	return spec.ModelConfig{Providers: map[string]spec.Provider{"fake": {BaseURL: baseURL, APIKeyEnv: "FAKE_API_KEY"}}}
}

func openAIModels(ids ...string) []byte {
	data := make([]map[string]string, 0, len(ids))
	for _, id := range ids {
		data = append(data, map[string]string{"id": id})
	}
	body, _ := json.Marshal(map[string]any{"data": data})
	return body
}

func TestProviderListerFallsBackToAPITags(t *testing.T) {
	_, srv := newListerServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.WriteHeader(http.StatusNotFound)
		case "/api/tags":
			_, _ = w.Write([]byte(`{"models":[{"name":"m3"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	lister := llm.NewProviderLister()
	listings := lister.Models(context.Background(), srv.Client(), listerConfig(srv.URL+"/v1"), testkit.Keys{"fake": "fake-key"})
	if len(listings) != 1 || !slices.Equal(listings[0].Models, []string{"m3"}) || listings[0].Err != "" {
		t.Fatalf("listings = %+v", listings)
	}
}

func TestProviderListerSignsInTheAnthropicWay(t *testing.T) {
	_, srv := newListerServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "the-key" || r.Header.Get("anthropic-version") == "" || r.Header.Get("Authorization") != "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write(openAIModels("claude"))
	})
	cfg := spec.ModelConfig{Providers: map[string]spec.Provider{"fake": {BaseURL: srv.URL + "/v1", APIKeyEnv: "FAKE_API_KEY", API: spec.DialectAnthropicMessages}}}
	listings := llm.NewProviderLister().Models(context.Background(), srv.Client(), cfg, testkit.Keys{"fake": "the-key"})
	if len(listings) != 1 || !slices.Equal(listings[0].Models, []string{"claude"}) {
		t.Fatalf("listings = %+v", listings)
	}
}

func TestProviderListerSignsInTheOAuthWay(t *testing.T) {
	t.Setenv("ENDMIN_ANTHROPIC_CLAUDE_CODE_VERSION", "2.1.323")
	_, srv := newListerServer(t, func(w http.ResponseWriter, r *http.Request) {
		ok := r.Header.Get("Authorization") == "Bearer sk-ant-oat01-abc" &&
			r.Header.Get("x-api-key") == "" &&
			r.Header.Get("anthropic-version") == "2023-06-01" &&
			r.Header.Get("anthropic-beta") == "claude-code-20250219,oauth-2025-04-20" &&
			r.Header.Get("User-Agent") == "claude-cli/2.1.323"
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write(openAIModels("claude"))
	})
	cfg := spec.ModelConfig{Providers: map[string]spec.Provider{"fake": {BaseURL: srv.URL + "/v1", APIKeyEnv: "FAKE_API_KEY", API: spec.DialectAnthropicMessages}}}
	listings := llm.NewProviderLister().Models(context.Background(), srv.Client(), cfg, testkit.Keys{"fake": "sk-ant-oat01-abc"})
	if len(listings) != 1 || !slices.Equal(listings[0].Models, []string{"claude"}) {
		t.Fatalf("listings = %+v", listings)
	}
}

func TestProviderListerInvalidateRefetches(t *testing.T) {
	state, srv := newListerServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(openAIModels("m1"))
	})
	lister := llm.NewProviderLister()
	cfg := listerConfig(srv.URL)
	keys := testkit.Keys{"fake": "fake-key"}
	_ = lister.Models(context.Background(), srv.Client(), cfg, keys)
	lister.Invalidate()
	_ = lister.Models(context.Background(), srv.Client(), cfg, keys)
	if got := state.requests.Load(); got != 2 {
		t.Fatalf("requests = %d, want a refetch after Invalidate", got)
	}
}

func TestProviderListerSkipsExcludedProviders(t *testing.T) {
	state, srv := newListerServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(openAIModels("m1"))
	})
	lister := llm.NewProviderLister()
	cfg := listerConfig(srv.URL)
	cfg.ExcludeProviders = []string{"fake"}
	if got := lister.Models(context.Background(), srv.Client(), cfg, testkit.Keys{"fake": "fake-key"}); len(got) != 0 {
		t.Fatalf("listings = %+v", got)
	}
	if got := state.requests.Load(); got != 0 {
		t.Fatalf("requests = %d, want 0", got)
	}
}

func TestParseModelIDsHandlesBothShapesAndTheCap(t *testing.T) {
	if got := llm.ParseModelIDs([]byte(`{"data":[{"id":"b"},{"id":"a"},{"id":"a"},{"id":" "}]}`), 0); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("data shape = %v", got)
	}
	if got := llm.ParseModelIDs([]byte(`{"models":[{"name":"d"},{"model":"c"},{"name":""}]}`), 0); !slices.Equal(got, []string{"c", "d"}) {
		t.Fatalf("models shape = %v", got)
	}
	if got := llm.ParseModelIDs([]byte(`{"data":[{"id":"b"},{"id":"a"}]}`), 1); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("cap = %v", got)
	}
	if got := llm.ParseModelIDs([]byte(`not json`), 0); got != nil {
		t.Fatalf("invalid body = %v", got)
	}
}

func TestProviderListerSurvivesParentCancellation(t *testing.T) {
	state, srv := newListerServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(openAIModels("m1"))
	})
	lister := llm.NewProviderLister()
	cfg := listerConfig(srv.URL)
	keys := testkit.Keys{"fake": "fake-key"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	first := lister.Models(ctx, srv.Client(), cfg, keys)
	if len(first) != 1 || !slices.Equal(first[0].Models, []string{"m1"}) || first[0].Err != "" {
		t.Fatalf("listings = %+v", first)
	}
	second := lister.Models(context.Background(), srv.Client(), cfg, keys)
	if len(second) != 1 || !slices.Equal(second[0].Models, []string{"m1"}) || second[0].Err != "" {
		t.Fatalf("listings = %+v", second)
	}
	if got := state.requests.Load(); got != 1 {
		t.Fatalf("requests = %d, want the cancelled result to be cached", got)
	}
}
