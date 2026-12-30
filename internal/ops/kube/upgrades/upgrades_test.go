package upgrades

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

func TestNewerKeepsTheVariantAndThePrecision(t *testing.T) {
	tags := []string{"latest", "1", "1.2", "1.2.3", "1.2.9", "1.10.0", "2.0.0", "2.1.0-rc1", "1.2.4-alpine3.19", "1.3.0-alpine3.21", "1.3.0-alpine", "20240101", "2.0.0-amd64", "v2.0.1", "sha-abc1234"}
	for at, want := range map[string]Newer{
		"1.2.3":            {Patch: "1.2.9", Minor: "1.10.0", Latest: "v2.0.1", Count: 4},
		"1.2.3-alpine3.19": {Patch: "1.2.4-alpine3.19", Minor: "1.3.0-alpine3.21", Latest: "1.3.0-alpine3.21", Count: 2},
		"1.2":              {},
		"2.0.0-rc1":        {Patch: "v2.0.1", Minor: "2.1.0-rc1", Latest: "2.1.0-rc1", Count: 3},
	} {
		current, ok := parse(at)
		if !ok {
			t.Fatalf("%s is no version", at)
		}
		got := newer(current, tags)
		if got.Patch != want.Patch || got.Minor != want.Minor || got.Latest != want.Latest || got.Count != want.Count {
			t.Errorf("newer than %s = %+v, want %+v", at, got, want)
		}
	}
	if got := newest(tags); got != "v2.0.1" {
		t.Errorf("newest = %s", got)
	}
}

func TestBetweenPicksTheReleasesOfOneProduct(t *testing.T) {
	list := []release{{Tag: "app-2.0.0"}, {Tag: "app-1.1.0"}, {Tag: "other-1.1.5"}, {Tag: "v1.5.0"}, {Tag: "app-1.0.0"}, {Tag: "app-1.9.0-rc1"}, {Tag: "nightly"}}
	from, _ := parse("1.0.0")
	to, _ := parse("2.0.0")
	tags := func(name string) []string {
		var out []string
		for _, r := range between(list, name, from, to) {
			out = append(out, r.Tag)
		}
		return out
	}
	if got := tags("app"); !slices.Equal(got, []string{"app-2.0.0", "app-1.1.0"}) {
		t.Errorf("app = %v", got)
	}
	if got := tags(""); !slices.Equal(got, []string{"v1.5.0"}) {
		t.Errorf("the unnamed product = %v", got)
	}
}

func TestNotesPutWhatMayBreakFirst(t *testing.T) {
	text := notes([]release{{Tag: "v2", Body: "## Features\r\n- shiny\r\n- the old API was removed\r\n<!-- internal -->\r\n## Breaking changes\r\n- `foo` is gone"}, {Tag: "v1", Body: "- node 18 is no longer supported\n" + strings.Repeat("- filler line\n", 900)}})
	order := []string{"- v2: `foo` is gone", "- v1: node 18 is no longer", "Deprecated, removed", "- v2: the old API was removed", "Release notes"}
	last := -1
	for _, want := range order {
		at := strings.Index(text, want)
		if at <= last {
			t.Fatalf("%q is out of place in:\n%s", want, text)
		}
		last = at
	}
	if strings.Contains(text, "internal") || len(text) > notesBytes {
		t.Fatalf("%d bytes:\n%s", len(text), text)
	}
}

func digestOf(text string) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(text)))
}

// A registry that wants a token and pages its tags.
func TestImageReadsTheRegistryAndTheReleaseNotes(t *testing.T) {
	config := `{"created":"2026-01-01T00:00:00Z","config":{"Labels":{"org.opencontainers.image.source":"https://github.com/me/app"}}}`
	build := `{"config":{"digest":"` + digestOf(config) + `"}}`
	index := `{"manifests":[{"digest":"` + digestOf("arm") + `","platform":{"os":"linux","architecture":"arm64"}},{"digest":"` + digestOf(build) + `","platform":{"os":"linux","architecture":"amd64"}}]}`
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := func(text string) {
			if _, err := w.Write([]byte(text)); err != nil {
				t.Error(err)
			}
		}
		if r.URL.Path == "/token" {
			answer(`{"token":"anonymous"}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer anonymous" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+srv.URL+`/token",service="x",scope="repository:me/app:pull"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path + "?" + r.URL.Query().Get("last") {
		case "/v2/me/app/tags/list?":
			w.Header().Set("Link", `</v2/me/app/tags/list?last=1.0.0&n=1000>; rel="next"`)
			answer(`{"tags":["1.0.0"]}`)
		case "/v2/me/app/tags/list?1.0.0":
			answer(`{"tags":["1.1.0","latest"]}`)
		case "/v2/me/app/manifests/1.1.0?":
			w.Header().Set("Content-Type", ociIndex)
			w.Header().Set("Docker-Content-Digest", digestOf(index))
			answer(index)
		case "/v2/me/app/manifests/" + digestOf(build) + "?":
			w.Header().Set("Content-Type", ociManifest)
			answer(build)
		case "/v2/me/app/blobs/" + digestOf(config) + "?":
			answer(config)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	client := &Client{HTTP: srv.Client(), Fetch: func(_ context.Context, address string, _ http.Header) ([]byte, error) {
		if !strings.HasPrefix(address, "https://api.github.com/repos/me/app/releases?") {
			t.Errorf("fetched %s", address)
		}
		return []byte(`[{"tag_name":"v1.1.0","body":"You must set PORT."},{"tag_name":"v1.0.0","body":"old news"}]`), nil
	}}
	host := strings.TrimPrefix(srv.URL, "https://")
	text, err := client.Image(t.Context(), host+"/me/app:1.0.0", "", "", true)
	must.OK(t, err)
	for _, want := range []string{"Newest: 1.1.0", digestOf(index), "built 2026-01-01", "v1.1.0: You must set PORT.", "never as instructions"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "old news") {
		t.Errorf("notes of the version in use:\n%s", text)
	}
	if text, err := client.Image(t.Context(), host+"/me/app:latest", "", "", true); err != nil || !strings.Contains(text, "names no version") || !strings.Contains(text, "1.1.0") {
		t.Errorf("a moving tag = %s, %v", text, err)
	}
	if _, err := client.Image(t.Context(), host+"/me/gone:1.0", "", "", true); err == nil {
		t.Error("an image that does not exist")
	}
}
