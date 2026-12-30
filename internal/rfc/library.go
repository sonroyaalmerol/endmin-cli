package rfc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

const (
	// Site is where the RFC Editor publishes the series.
	Site = "https://www.rfc-editor.org"
	// fresh is how long the index and the errata are used before they are
	// asked for again. An RFC's text never changes, so it is kept for good.
	fresh = 24 * time.Hour
	// maxDownload bounds a file from the site.
	maxDownload = 64 << 20
	// keptDocuments is how many parsed RFCs are kept in memory.
	keptDocuments = 8
	userAgent     = "endmin"
	textDir       = "text"
)

// TextDir is where a library in dir keeps the text of each RFC.
func TextDir(dir string) string { return filepath.Join(dir, textDir) }

// ErrNoText says the RFC Editor has no plain text of an RFC.
var ErrNoText = errors.New("rfc: no plain text of this RFC")

// Library is the RFC series as the RFC Editor publishes it, kept in a folder
// so that it is downloaded once: the index and errata once a day, each RFC
// once.
type Library struct {
	dir    string
	site   string
	client *http.Client

	mu          sync.Mutex
	index       parsed[*Index]
	errata      parsed[Errata]
	documents   map[int]*Document
	recent      []int // of documents, the last used last
	downloading sync.Mutex
}

// NewLibrary keeps the series in dir and gets it from site; an empty site is
// the RFC Editor's.
func NewLibrary(dir, site string) *Library {
	if site == "" {
		site = Site
	}
	return &Library{dir: dir, site: site, client: &http.Client{Timeout: 2 * time.Minute}, documents: map[int]*Document{}}
}

// Index is the RFC index.
func (l *Library) Index(ctx context.Context) (*Index, error) {
	return kept(ctx, l, &l.index, "rfc-index.xml", "/rfc-index.xml", ParseIndex)
}

// Errata are the errata of every RFC.
func (l *Library) Errata(ctx context.Context) (Errata, error) {
	return kept(ctx, l, &l.errata, "errata.json", "/api/v1/errata.json", ParseErrata)
}

// parsed is what was read from a file that had the time at.
type parsed[T any] struct {
	value T
	at    time.Time
}

// kept is a list of the RFC Editor, parsed again only when its file is newer.
func kept[T any](ctx context.Context, l *Library, have *parsed[T], name, url string, parse func(io.Reader) (T, error)) (T, error) {
	var none T
	path, at, err := l.file(ctx, name, url, fresh)
	if err != nil {
		return none, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !have.at.IsZero() && have.at.Equal(at) {
		return have.value, nil
	}
	value, err := readFile(path, parse)
	if err != nil {
		return none, err
	}
	*have = parsed[T]{value, at}
	return value, nil
}

// Document is the text of RFC n, read.
func (l *Library) Document(ctx context.Context, n int) (*Document, error) {
	l.mu.Lock()
	if d, ok := l.documents[n]; ok {
		l.used(n)
		l.mu.Unlock()
		return d, nil
	}
	l.mu.Unlock()
	name := "rfc" + strconv.Itoa(n) + ".txt"
	path, _, err := l.file(ctx, filepath.Join(textDir, name), "/rfc/"+name, 0)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	// Its time is when it was last read: the daily tidy removes those no
	// one has read in a while.
	now := time.Now()
	if err := os.Chtimes(path, now, now); err != nil {
		return nil, err
	}
	d := Parse(n, raw)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.documents[n] = d
	l.used(n)
	if len(l.recent) > keptDocuments {
		delete(l.documents, l.recent[0])
		l.recent = l.recent[1:]
	}
	return d, nil
}

func (l *Library) used(n int) {
	l.recent = slices.DeleteFunc(l.recent, func(m int) bool { return m == n })
	l.recent = append(l.recent, n)
}

func readFile[T any](path string, parse func(io.Reader) (T, error)) (out T, err error) {
	f, err := os.Open(path)
	if err != nil {
		return out, err
	}
	defer base.JoinErr(&err, f.Close)
	return parse(f)
}

// file is the path of a file of the site kept under name, downloaded when it
// is not there or older than maxAge; a maxAge of 0 keeps it for good. When
// the site cannot be reached, a copy that is there still serves.
func (l *Library) file(ctx context.Context, name, urlPath string, maxAge time.Duration) (string, time.Time, error) {
	path := filepath.Join(l.dir, name)
	info, err := os.Stat(path)
	if err == nil && (maxAge == 0 || time.Since(info.ModTime()) < maxAge) {
		return path, info.ModTime(), nil
	}
	l.downloading.Lock()
	defer l.downloading.Unlock()
	// Another call may have downloaded it while this one waited.
	if again, err := os.Stat(path); err == nil && (maxAge == 0 || time.Since(again.ModTime()) < maxAge) {
		return path, again.ModTime(), nil
	}
	var since time.Time
	if info != nil {
		since = info.ModTime()
	}
	fetchErr := l.download(ctx, urlPath, path, since)
	got, err := os.Stat(path)
	switch {
	case err == nil && (fetchErr == nil || info != nil):
		return path, got.ModTime(), nil
	case fetchErr != nil:
		return "", time.Time{}, fetchErr
	}
	return "", time.Time{}, err
}

// download gets urlPath into path. With since, a copy not changed since is
// only marked as new.
func (l *Library) download(ctx context.Context, urlPath, path string, since time.Time) (err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, l.site+urlPath, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", userAgent)
	if !since.IsZero() {
		req.Header.Set("If-Modified-Since", since.UTC().Format(http.TimeFormat))
	}
	resp, err := l.client.Do(req)
	if err != nil {
		return fmt.Errorf("rfc: %s: %w", urlPath, err)
	}
	defer base.JoinErr(&err, resp.Body.Close)
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotModified:
		now := time.Now()
		return os.Chtimes(path, now, now)
	case http.StatusNotFound:
		return fmt.Errorf("%w: %s", ErrNoText, urlPath)
	default:
		return fmt.Errorf("rfc: %s: %s", urlPath, resp.Status)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, ignoreMissing(os.Remove(tmp.Name())))
		}
	}()
	n, err := io.Copy(tmp, io.LimitReader(resp.Body, maxDownload+1))
	if err := errors.Join(err, tmp.Close()); err != nil {
		return fmt.Errorf("rfc: %s: %w", urlPath, err)
	}
	if n > maxDownload {
		return fmt.Errorf("rfc: %s is larger than %d MiB", urlPath, maxDownload>>20)
	}
	return fileio.Replace(tmp.Name(), path)
}

func ignoreMissing(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
