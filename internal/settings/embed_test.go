package settings_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

func newEmbedStore(t *testing.T, values map[string]string) *settings.Store {
	t.Helper()
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	for key, value := range values {
		if err := store.Set(key, value); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

type embedRequest struct {
	path          string
	authorization string
	model         string
}

func embedRequestOf(t *testing.T, store *settings.Store) embedRequest {
	t.Helper()
	requests := make(chan embedRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		requests <- embedRequest{path: r.URL.Path, authorization: r.Header.Get("Authorization"), model: body.Model}
		if _, err := w.Write([]byte(`{"data":[{"index":0,"embedding":[1,2]}]}`)); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	if err := store.Set("memory.embed.base_url", " "+server.URL+"/v1 "); err != nil {
		t.Fatal(err)
	}
	embedder, err := store.Embedder(server.Client())
	if err != nil || embedder == nil {
		t.Fatalf("Embedder = %v, %v, want one for a configured endpoint", embedder, err)
	}
	if _, err := embedder.Embed(t.Context(), []string{"text"}); err != nil {
		t.Fatal(err)
	}
	return <-requests
}

type deadlineDoer struct {
	remaining time.Duration
}

var errNotSent = errors.New("not sent")

func (d *deadlineDoer) Do(r *http.Request) (*http.Response, error) {
	if deadline, ok := r.Context().Deadline(); ok {
		d.remaining = time.Until(deadline)
	}
	return nil, errNotSent
}

func TestEmbedderIsAbsentWithoutASettingsStore(t *testing.T) {
	var store *settings.Store
	embedder, err := store.Embedder(nil)
	if err != nil || embedder != nil {
		t.Fatalf("Embedder = %v, %v, want none and no error for a host without settings", embedder, err)
	}
}

func TestEmbedderRejectsAnEndpointThatIsNotHTTP(t *testing.T) {
	store := newEmbedStore(t, map[string]string{"memory.embed.base_url": "ftp://localhost/v1", "memory.embed.model": "small"})
	embedder, err := store.Embedder(nil)
	if embedder != nil || err == nil {
		t.Fatalf("Embedder = %v, %v, want none and the constructor's error for a URL that is not HTTP", embedder, err)
	}
}

func TestEmbedderRequestsTheConfiguredModel(t *testing.T) {
	store := newEmbedStore(t, map[string]string{"memory.embed.model": " small "})
	if model := embedRequestOf(t, store).model; model != "small" {
		t.Fatalf("model = %q, want the trimmed configured model", model)
	}
}

func TestEmbedderLimitsARequestToTheConfiguredTimeout(t *testing.T) {
	store := newEmbedStore(t, map[string]string{
		"memory.embed.base_url": "http://localhost/v1",
		"memory.embed.model":    "small",
		"memory.embed.timeout":  "2h",
	})
	doer := &deadlineDoer{}
	embedder, err := store.Embedder(doer)
	if err != nil || embedder == nil {
		t.Fatalf("Embedder = %v, %v, want one for a configured endpoint", embedder, err)
	}
	if _, err := embedder.Embed(t.Context(), []string{"text"}); !errors.Is(err, errNotSent) {
		t.Fatalf("Embed error = %v, want the doer's", err)
	}
	if doer.remaining <= time.Hour || doer.remaining > 2*time.Hour {
		t.Fatalf("time left for the request = %v, want the configured 2h", doer.remaining)
	}
}

func TestEmbedderIsAbsentWhenNothingIsConfigured(t *testing.T) {
	embedder, err := newEmbedStore(t, nil).Embedder(nil)
	if err != nil || embedder != nil {
		t.Fatalf("Embedder = %v, %v, want none and no error, so recall uses words only", embedder, err)
	}
}

func TestEmbedderNamesTheModelThatIsMissing(t *testing.T) {
	store := newEmbedStore(t, map[string]string{"memory.embed.base_url": "http://localhost/v1"})
	embedder, err := store.Embedder(nil)
	var missing *settings.MissingSettingError
	if embedder != nil || !errors.As(err, &missing) || missing.Given != "memory.embed.base_url" || missing.Missing != "memory.embed.model" {
		t.Fatalf("Embedder = %v, %v, want none and an error naming the model that the endpoint needs", embedder, err)
	}
}

func TestEmbedderNamesTheEndpointThatIsMissing(t *testing.T) {
	store := newEmbedStore(t, map[string]string{"memory.embed.model": "small"})
	embedder, err := store.Embedder(nil)
	var missing *settings.MissingSettingError
	if embedder != nil || !errors.As(err, &missing) || missing.Given != "memory.embed.model" || missing.Missing != "memory.embed.base_url" {
		t.Fatalf("Embedder = %v, %v, want none and an error naming the endpoint that the model needs", embedder, err)
	}
}

func TestEmbedderCallsTheEndpointWithoutAKey(t *testing.T) {
	store := newEmbedStore(t, map[string]string{"memory.embed.model": "small"})
	request := embedRequestOf(t, store)
	if request.path != "/v1/embeddings" || request.authorization != "" {
		t.Fatalf("request = %q with authorization %q, want /v1/embeddings and none", request.path, request.authorization)
	}
}

func TestEmbedderSendsTheStoredKey(t *testing.T) {
	store := newEmbedStore(t, map[string]string{"memory.embed.model": "small"})
	if err := store.SetSecret(settings.SecretMemoryEmbed, "sk-embed\n"); err != nil {
		t.Fatal(err)
	}
	if authorization := embedRequestOf(t, store).authorization; authorization != "Bearer sk-embed" {
		t.Fatalf("authorization = %q, want the trimmed stored key", authorization)
	}
}
