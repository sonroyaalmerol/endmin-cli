package rfc_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/rfc"
)

// site serves testdata as the RFC Editor would, and counts what it is asked.
type site struct {
	mu       sync.Mutex
	asked    map[string]int
	modified map[string]int // requests that carried If-Modified-Since
	down     bool
}

func newSite(t *testing.T) (*site, string) {
	s := &site{asked: map[string]int{}, modified: map[string]int{}}
	files := map[string]string{
		"/rfc-index.xml":      "rfc-index.xml",
		"/api/v1/errata.json": "errata.json",
		"/rfc/rfc8259.txt":    "rfc8259.txt",
		"/rfc/rfc2119.txt":    "rfc2119.txt",
		"/rfc/rfc9213.txt":    "rfc9213.txt",
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.asked[r.URL.Path]++
		if r.Header.Get("If-Modified-Since") != "" {
			s.modified[r.URL.Path]++
		}
		down := s.down
		s.mu.Unlock()
		if down {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		name, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("If-Modified-Since") != "" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		http.ServeFile(w, r, filepath.Join("testdata", name))
	}))
	t.Cleanup(server.Close)
	return s, server.URL
}

func (s *site) count(path string) (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.asked[path], s.modified[path]
}

func TestTheLibraryDownloadsOnce(t *testing.T) {
	s, url := newSite(t)
	dir := t.TempDir()
	lib := rfc.NewLibrary(dir, url)
	for range 3 {
		if _, err := lib.Document(t.Context(), 8259); err != nil {
			t.Fatal(err)
		}
		if _, err := lib.Index(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	// Another session's library finds the copies on disk.
	again := rfc.NewLibrary(dir, url)
	if _, err := again.Document(t.Context(), 8259); err != nil {
		t.Fatal(err)
	}
	if _, err := again.Index(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.count("/rfc/rfc8259.txt"); n != 1 {
		t.Errorf("RFC 8259 was downloaded %d times", n)
	}
	if n, _ := s.count("/rfc-index.xml"); n != 1 {
		t.Errorf("the index was downloaded %d times", n)
	}
}

func TestADayOldIndexIsAskedForAgainAndAStaleOneStillServes(t *testing.T) {
	s, url := newSite(t)
	dir := t.TempDir()
	if _, err := rfc.NewLibrary(dir, url).Index(t.Context()); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-25 * time.Hour)
	must.OK(t, os.Chtimes(filepath.Join(dir, "rfc-index.xml"), old, old))
	if _, err := rfc.NewLibrary(dir, url).Index(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n, modified := s.count("/rfc-index.xml"); n != 2 || modified != 1 {
		t.Fatalf("asked %d times, %d of them if modified", n, modified)
	}
	info, err := os.Stat(filepath.Join(dir, "rfc-index.xml"))
	if err != nil || time.Since(info.ModTime()) > time.Hour {
		t.Fatalf("an unchanged index was not marked as fresh: %v %v", info.ModTime(), err)
	}

	must.OK(t, os.Chtimes(filepath.Join(dir, "rfc-index.xml"), old, old))
	s.mu.Lock()
	s.down = true
	s.mu.Unlock()
	if _, err := rfc.NewLibrary(dir, url).Index(t.Context()); err != nil {
		t.Fatalf("the copy on disk did not serve while the site was down: %v", err)
	}
	if _, err := rfc.NewLibrary(dir, url).Document(t.Context(), 2119); err == nil {
		t.Fatal("an RFC never downloaded came from nowhere")
	}
}

func TestAnRFCWithoutTextSaysSo(t *testing.T) {
	_, url := newSite(t)
	_, err := rfc.NewLibrary(t.TempDir(), url).Document(t.Context(), 1)
	if !errors.Is(err, rfc.ErrNoText) {
		t.Fatalf("err = %v", err)
	}
}
