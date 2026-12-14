package configops_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/configops"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

func newCatalogService(t *testing.T, baseURL, envName string) *configops.Service {
	t.Helper()
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open settings: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close settings: %v", err)
		}
	})
	if baseURL != "" {
		doc := fmt.Sprintf(`{"providers":{"testp":{"baseURL":%q,"apiKeyEnv":%q}}}`, baseURL, envName)
		if err := store.SetModelConfig([]byte(doc)); err != nil {
			t.Fatalf("model config: %v", err)
		}
	}
	s := configops.New(store, t.TempDir(), t.TempDir(), nil)
	s.Getenv = func(name string) string {
		if envName != "" && name == envName {
			return "sk-test"
		}
		return ""
	}
	return s
}

func TestCatalogListsConfiguredProviders(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/models" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer sk-test" {
			t.Errorf("authorization = %q", got)
		}
		_, _ = fmt.Fprint(w, `{"data":[{"id":"beta"},{"id":"alpha"}]}`)
	}))
	defer server.Close()
	s := newCatalogService(t, server.URL, "TESTP_KEY")
	models, err := s.Catalog(t.Context())
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	ids := make([]string, 0, len(models))
	for _, model := range models {
		ids = append(ids, model.ID)
	}
	want := []string{"testp/alpha", "testp/beta"}
	if !slices.Equal(ids, want) {
		t.Fatalf("ids = %v, want %v", ids, want)
	}
	for _, model := range models {
		if model.Provider != "testp" {
			t.Fatalf("provider = %q", model.Provider)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}
}

func TestCatalogReportsProviderFailures(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	s := newCatalogService(t, server.URL, "TESTP_KEY")
	models, err := s.Catalog(t.Context())
	if err == nil {
		t.Fatalf("Catalog succeeded with models %v", models)
	}
	if !strings.Contains(err.Error(), "testp") {
		t.Fatalf("error = %v", err)
	}
}

func TestCatalogSkipsUnconfiguredProviders(t *testing.T) {
	s := newCatalogService(t, "", "")
	models, err := s.Catalog(t.Context())
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	if len(models) != 0 {
		t.Fatalf("models = %v", models)
	}
}
