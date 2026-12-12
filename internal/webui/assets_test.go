package webui

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

var servedFontURLPattern = regexp.MustCompile(`url\(\s*["']?(/static/fonts/[^"')]+)["']?\s*\)`)
var unversionedFontURLPattern = regexp.MustCompile(`url\(\s*["']?/static/fonts/[^"'?)]*\.woff2["']?\s*\)`)

func serveAsset(t *testing.T, a *assets, target string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	rec := httptest.NewRecorder()
	a.handler().ServeHTTP(rec, req)
	return rec
}

func TestAppCSSFontURLsAreVersioned(t *testing.T) {
	source, err := fs.Sub(embeddedStatic, "static")
	if err != nil {
		t.Fatal(err)
	}
	a, err := buildAssets(source)
	if err != nil {
		t.Fatal(err)
	}
	rec := serveAsset(t, a, "/app.css", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("app.css status = %d", rec.Code)
	}
	body := rec.Body.String()
	if match := unversionedFontURLPattern.FindString(body); match != "" {
		t.Fatalf("app.css has unversioned font url: %s", match)
	}
	matches := servedFontURLPattern.FindAllStringSubmatch(body, -1)
	if len(matches) == 0 {
		t.Fatal("app.css references no fonts")
	}
	for _, match := range matches {
		if !strings.Contains(match[1], "?v="+a.version) {
			t.Fatalf("font url %s missing version %s", match[1], a.version)
		}
		target := strings.SplitN(match[1], "?", 2)[0]
		fontRec := serveAsset(t, a, strings.TrimPrefix(target, "/static"), nil)
		if fontRec.Code != http.StatusOK {
			t.Fatalf("font %s status = %d", target, fontRec.Code)
		}
		if ct := fontRec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "font/woff2") {
			t.Fatalf("font %s content type = %q", target, ct)
		}
	}
}

func TestAssetCacheHeaders(t *testing.T) {
	a, err := newAssets()
	if err != nil {
		t.Fatal(err)
	}
	versioned := serveAsset(t, a, "/app.css?v="+a.version, nil)
	if got := versioned.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Fatalf("versioned cache control = %q", got)
	}
	plain := serveAsset(t, a, "/app.css", nil)
	if got := plain.Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("unversioned cache control = %q", got)
	}
	wrong := serveAsset(t, a, "/app.css?v=deadbeef", nil)
	if got := wrong.Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("wrong version cache control = %q", got)
	}
	etag := versioned.Header().Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag")
	}
	notModified := serveAsset(t, a, "/app.css?v="+a.version, map[string]string{"If-None-Match": etag})
	if notModified.Code != http.StatusNotModified {
		t.Fatalf("conditional status = %d", notModified.Code)
	}
	missing := serveAsset(t, a, "/fonts", nil)
	if missing.Code != http.StatusNotFound {
		t.Fatalf("directory status = %d", missing.Code)
	}
	unknown := serveAsset(t, a, "/nope.txt", nil)
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("unknown status = %d", unknown.Code)
	}
}

func TestAssetVersionCoversSubdirectories(t *testing.T) {
	first := fstest.MapFS{
		"app.css":          &fstest.MapFile{Data: []byte(`@font-face{src:url(/static/fonts/icon.woff2)}`)},
		"fonts/icon.woff2": &fstest.MapFile{Data: []byte("first")},
	}
	second := fstest.MapFS{
		"app.css":          &fstest.MapFile{Data: []byte(`@font-face{src:url(/static/fonts/icon.woff2)}`)},
		"fonts/icon.woff2": &fstest.MapFile{Data: []byte("second")},
	}
	a, err := buildAssets(first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := buildAssets(second)
	if err != nil {
		t.Fatal(err)
	}
	if a.version == b.version {
		t.Fatal("version ignores nested file content")
	}
	fontRec := serveAsset(t, a, "/fonts/icon.woff2?v="+a.version, nil)
	if fontRec.Code != http.StatusOK {
		t.Fatalf("nested font status = %d", fontRec.Code)
	}
	if got := fontRec.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Fatalf("nested font cache control = %q", got)
	}
	if fontRec.Body.String() != "first" {
		t.Fatalf("nested font body = %q", fontRec.Body.String())
	}
	cssBody := serveAsset(t, a, "/app.css", nil).Body.String()
	quoted := []byte(`@font-face{src:url("/static/fonts/icon.woff2")}`)
	rewritten := string(versionFontURLs(quoted, "abc123"))
	if !strings.Contains(rewritten, `url("/static/fonts/icon.woff2?v=abc123")`) {
		t.Fatalf("double quoted url not versioned: %s", rewritten)
	}
	if !strings.Contains(cssBody, "/static/fonts/icon.woff2?v="+a.version) {
		t.Fatalf("served css not versioned: %s", cssBody)
	}
}
