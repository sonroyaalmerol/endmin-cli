package inventory_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/inventory"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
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

func listerConfig(baseURL string) modelconfig.Config {
	return modelconfig.Config{Providers: map[string]modelconfig.Provider{"fake": {BaseURL: baseURL, APIKeyEnv: "FAKE_API_KEY"}}}
}

func openAIModels(ids ...string) []byte {
	data := make([]map[string]string, 0, len(ids))
	for _, id := range ids {
		data = append(data, map[string]string{"id": id})
	}
	body, _ := json.Marshal(map[string]any{"data": data})
	return body
}

func TestProviderListerListsTheOpenAIShape(t *testing.T) {
	state, srv := newListerServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fake-key" {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
		_, _ = w.Write(openAIModels("m2", "m1"))
	})
	lister := inventory.NewProviderLister()
	cfg := listerConfig(srv.URL)
	listings := lister.Models(context.Background(), srv.Client(), cfg, stubKeys{"fake": "fake-key"})
	if len(listings) != 1 {
		t.Fatalf("listings = %+v", listings)
	}
	if listings[0].Provider != "fake" || !slices.Equal(listings[0].Models, []string{"m1", "m2"}) || listings[0].Err != "" {
		t.Fatalf("listing = %+v", listings[0])
	}
	if got := state.requests.Load(); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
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
	lister := inventory.NewProviderLister()
	listings := lister.Models(context.Background(), srv.Client(), listerConfig(srv.URL+"/v1"), stubKeys{"fake": "fake-key"})
	if len(listings) != 1 || !slices.Equal(listings[0].Models, []string{"m3"}) || listings[0].Err != "" {
		t.Fatalf("listings = %+v", listings)
	}
}

func TestProviderListerSkipsProvidersWithoutKeys(t *testing.T) {
	state, srv := newListerServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(openAIModels("m1"))
	})
	lister := inventory.NewProviderLister()
	listings := lister.Models(context.Background(), srv.Client(), listerConfig(srv.URL), stubKeys{})
	if len(listings) != 0 {
		t.Fatalf("listings = %+v", listings)
	}
	if got := state.requests.Load(); got != 0 {
		t.Fatalf("requests = %d, want 0", got)
	}
}

func TestProviderListerCachesAndKeysTheCacheOnTheKey(t *testing.T) {
	state, srv := newListerServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(openAIModels("m1"))
	})
	lister := inventory.NewProviderLister()
	cfg := listerConfig(srv.URL)
	keys := stubKeys{"fake": "first-key"}
	if got := lister.Models(context.Background(), srv.Client(), cfg, keys); len(got) != 1 {
		t.Fatalf("listings = %+v", got)
	}
	if got := lister.Models(context.Background(), srv.Client(), cfg, keys); len(got) != 1 {
		t.Fatalf("listings = %+v", got)
	}
	if got := state.requests.Load(); got != 1 {
		t.Fatalf("requests = %d, want the cached result", got)
	}
	keys["fake"] = "second-key"
	if got := lister.Models(context.Background(), srv.Client(), cfg, keys); len(got) != 1 {
		t.Fatalf("listings = %+v", got)
	}
	if got := state.requests.Load(); got != 2 {
		t.Fatalf("requests = %d, want a refetch for the new key", got)
	}
}

func TestProviderListerInvalidateRefetches(t *testing.T) {
	state, srv := newListerServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(openAIModels("m1"))
	})
	lister := inventory.NewProviderLister()
	cfg := listerConfig(srv.URL)
	keys := stubKeys{"fake": "fake-key"}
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
	lister := inventory.NewProviderLister()
	cfg := listerConfig(srv.URL)
	cfg.ExcludeProviders = []string{"fake"}
	if got := lister.Models(context.Background(), srv.Client(), cfg, stubKeys{"fake": "fake-key"}); len(got) != 0 {
		t.Fatalf("listings = %+v", got)
	}
	if got := state.requests.Load(); got != 0 {
		t.Fatalf("requests = %d, want 0", got)
	}
}

func TestParseModelIDsHandlesBothShapesAndTheCap(t *testing.T) {
	if got := inventory.ParseModelIDs([]byte(`{"data":[{"id":"b"},{"id":"a"},{"id":"a"},{"id":" "}]}`), 0); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("data shape = %v", got)
	}
	if got := inventory.ParseModelIDs([]byte(`{"models":[{"name":"d"},{"model":"c"},{"name":""}]}`), 0); !slices.Equal(got, []string{"c", "d"}) {
		t.Fatalf("models shape = %v", got)
	}
	if got := inventory.ParseModelIDs([]byte(`{"data":[{"id":"b"},{"id":"a"}]}`), 1); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("cap = %v", got)
	}
	if got := inventory.ParseModelIDs([]byte(`not json`), 0); got != nil {
		t.Fatalf("invalid body = %v", got)
	}
}

func TestProviderListerSurvivesParentCancellation(t *testing.T) {
	state, srv := newListerServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(openAIModels("m1"))
	})
	lister := inventory.NewProviderLister()
	cfg := listerConfig(srv.URL)
	keys := stubKeys{"fake": "fake-key"}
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
