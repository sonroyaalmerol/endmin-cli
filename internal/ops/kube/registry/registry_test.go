package registry

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

func TestOpenNamesTheRepositoryAsDockerDoes(t *testing.T) {
	for name, want := range map[string]string{
		"nginx":                    "docker.io/library/nginx",
		"grafana/grafana":          "docker.io/grafana/grafana",
		"index.docker.io/redis":    "docker.io/library/redis",
		"oci://ghcr.io/me/charts/": "ghcr.io/me/charts",
		"localhost/app":            "localhost/app",
		"registry:5000/app":        "registry:5000/app",
	} {
		repo, err := Open(name)
		if err != nil || repo.remote.Reference.String() != want {
			t.Errorf("Open(%q) = %v, %v; want %s", name, repo, err, want)
		}
	}
	for _, name := range []string{"", "me/app?x", "me/app#x", "me/a b"} {
		if _, err := Open(name); err == nil {
			t.Errorf("Open(%q) named a repository", name)
		}
	}
}

func serve(t *testing.T, answer http.HandlerFunc) *Repo {
	t.Helper()
	srv := httptest.NewTLSServer(answer)
	t.Cleanup(srv.Close)
	repo, err := Open(strings.TrimPrefix(srv.URL, "https://") + "/me/app")
	must.OK(t, err)
	return repo.With(srv.Client())
}

func TestTagsStopsAtItsPageLimit(t *testing.T) {
	pages := 0
	repo := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		pages++
		w.Header().Set("Link", fmt.Sprintf(`</v2/me/app/tags/list?last=%d>; rel="next"`, pages))
		if _, err := fmt.Fprintf(w, `{"tags":["%d"]}`, pages); err != nil {
			t.Error(err)
		}
	})
	tags, more, err := repo.Tags(t.Context())
	if err != nil || !more || len(tags) != maxPages {
		t.Fatalf("%d tags, more %v, %v; want %d and more", len(tags), more, err, maxPages)
	}
}

func TestTagsStaysWithItsRegistry(t *testing.T) {
	repo := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Link", `<https://elsewhere.invalid/v2/me/app/tags/list>; rel="next"`)
		if _, err := w.Write([]byte(`{"tags":["1"]}`)); err != nil {
			t.Error(err)
		}
	})
	if _, _, err := repo.Tags(t.Context()); err == nil || !strings.Contains(err.Error(), "origin") {
		t.Fatalf("a next page on another host = %v", err)
	}
}

func TestBlobMustMatchItsDigest(t *testing.T) {
	repo := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		if _, err := w.Write([]byte("something else")); err != nil {
			t.Error(err)
		}
	})
	if data, err := repo.Blob(t.Context(), "sha256:"+strings.Repeat("0", 64)); err == nil {
		t.Fatalf("read %q under another digest", data)
	}
}
