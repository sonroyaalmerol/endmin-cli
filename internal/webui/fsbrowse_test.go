package webui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func postForm(t *testing.T, s *Server, target string, values url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(values.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recorder := httptest.NewRecorder()
	s.Handler().ServeHTTP(recorder, req)
	return recorder
}

func mustMkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
}

func TestDirBrowserListsOnlyFolders(t *testing.T) {
	s, _, _ := newTestServer(t)
	root := t.TempDir()
	mustMkdir(t, filepath.Join(root, "alpha"))
	mustMkdir(t, filepath.Join(root, "Beta"))
	mustMkdir(t, filepath.Join(root, ".secret"))
	if err := os.WriteFile(filepath.Join(root, "notes.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}

	page := get(t, s, "/fs/dirs?path="+url.QueryEscape(root)+"&target=cwd", nil)
	if page.Code != http.StatusOK {
		t.Fatalf("GET /fs/dirs status = %d", page.Code)
	}
	body := page.Body.String()
	for _, want := range []string{"alpha", "Beta", "2 folders", "Show hidden (1)", `data-dir-target="cwd"`, "Use this folder"} {
		if !strings.Contains(body, want) {
			t.Fatalf("browser body missing %q", want)
		}
	}
	for _, unwanted := range []string{"notes.txt", ".secret"} {
		if strings.Contains(body, unwanted) {
			t.Fatalf("browser body should hide %q", unwanted)
		}
	}

	hidden := get(t, s, "/fs/dirs?path="+url.QueryEscape(root)+"&target=add_dirs&hidden=1", nil)
	if hidden.Code != http.StatusOK {
		t.Fatalf("GET /fs/dirs hidden status = %d", hidden.Code)
	}
	hiddenBody := hidden.Body.String()
	for _, want := range []string{".secret", `data-dir-target="add_dirs"`, "Add this folder", "3 folders"} {
		if !strings.Contains(hiddenBody, want) {
			t.Fatalf("hidden browser body missing %q", want)
		}
	}

	missingPath := filepath.Join(root, "does-not-exist")
	missing := get(t, s, "/fs/dirs?path="+url.QueryEscape(missingPath), nil)
	if missing.Code != http.StatusOK {
		t.Fatalf("missing path status = %d", missing.Code)
	}
	if !strings.Contains(missing.Body.String(), "does not exist") {
		t.Fatal("missing path should render an inline error")
	}
}

func TestDirBrowserMkdir(t *testing.T) {
	s, _, _ := newTestServer(t)
	root := t.TempDir()

	created := postForm(t, s, "/fs/mkdir", url.Values{
		"path":   {root},
		"name":   {"browse-test"},
		"target": {"cwd"},
	})
	if created.Code != http.StatusOK {
		t.Fatalf("POST /fs/mkdir status = %d", created.Code)
	}
	newPath := filepath.Join(root, "browse-test")
	if info, err := os.Stat(newPath); err != nil || !info.IsDir() {
		t.Fatalf("folder was not created: %v", err)
	}
	if !strings.Contains(created.Body.String(), newPath) {
		t.Fatalf("mkdir response missing new path %q", newPath)
	}

	existing := postForm(t, s, "/fs/mkdir", url.Values{
		"path": {root},
		"name": {"browse-test"},
	})
	if existing.Code != http.StatusOK || !strings.Contains(existing.Body.String(), "already exists") {
		t.Fatalf("existing folder = %d %q", existing.Code, existing.Body.String())
	}

	cases := []struct {
		name string
		want string
	}{
		{"../x", "cannot contain slashes"},
		{"a/b", "cannot contain slashes"},
		{"", "required"},
		{"..", "cannot be . or .."},
	}
	for _, tc := range cases {
		reply := postForm(t, s, "/fs/mkdir", url.Values{"path": {root}, "name": {tc.name}})
		if reply.Code != http.StatusOK {
			t.Fatalf("mkdir %q status = %d", tc.name, reply.Code)
		}
		if !strings.Contains(reply.Body.String(), tc.want) {
			t.Fatalf("mkdir %q body missing %q: %q", tc.name, tc.want, reply.Body.String())
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(root), "x")); err == nil {
		t.Fatal("../x must not create a folder outside the parent")
	}
	if _, err := os.Stat(filepath.Join(root, "a")); err == nil {
		t.Fatal("a/b must not create a folder")
	}
}

func TestDirBrowserRejectsCrossSiteMkdir(t *testing.T) {
	s, _, _ := newTestServer(t)
	root := t.TempDir()
	req := httptest.NewRequest(http.MethodPost, "/fs/mkdir", strings.NewReader(url.Values{
		"path": {root},
		"name": {"cross-site"},
	}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	recorder := httptest.NewRecorder()
	s.Handler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("cross-site mkdir status = %d, want 403", recorder.Code)
	}
	if _, err := os.Stat(filepath.Join(root, "cross-site")); err == nil {
		t.Fatal("cross-site mkdir must not create a folder")
	}
}
