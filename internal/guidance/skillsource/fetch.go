package skillsource

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

const (
	dirName   = "skill-sources"
	treeName  = "tree"
	stateName = "source.json"

	maxBytes = 128 << 20
	maxFiles = 20000
)

// Doer sends a request, as *http.Client does.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// Fetcher brings copies of sources up to date.
type Fetcher struct {
	AgentDir string
	// Token signs in to GitHub, for private repositories and a higher rate
	// limit; public ones are fetched without it.
	Token func(ctx context.Context) (string, bool)
	// API is GitHub's API; empty is its own.
	API  string
	Doer Doer
}

// State is what is known of a copy.
type State struct {
	Source string `json:"source"`
	// Ref and Path are how GitHub split the source; an empty Ref is the
	// repository's default branch.
	Ref    string    `json:"ref"`
	Path   string    `json:"path"`
	Commit string    `json:"commit"`
	ETag   string    `json:"etag,omitempty"`
	Synced time.Time `json:"synced"`
}

// ReadState is the state of the copy of src, if there is one.
func ReadState(agentDir string, src Source) (State, bool) {
	data, err := os.ReadFile(filepath.Join(src.Dir(agentDir), stateName))
	if err != nil {
		return State{}, false
	}
	var st State
	if json.Unmarshal(data, &st) != nil {
		return State{}, false
	}
	if _, err := os.Stat(src.SkillsDir(agentDir)); err != nil {
		return State{}, false
	}
	return st, true
}

// Sync brings the copy of src to the newest commit of its ref, and says
// whether it changed.
func (f *Fetcher) Sync(ctx context.Context, src Source) (State, bool, error) {
	st, have := ReadState(f.AgentDir, src)
	if !have || st.Source != src.Where() {
		resolved, err := f.resolve(ctx, src)
		if err != nil {
			return State{}, false, err
		}
		st, have = resolved, false
	}
	commit, etag, err := f.head(ctx, src, st.Ref, st.ETag)
	if err != nil {
		return st, false, err
	}
	if have && (commit == "" || commit == st.Commit) {
		st.Synced = time.Now().UTC()
		if etag != "" {
			st.ETag = etag
		}
		return st, false, writeState(src.Dir(f.AgentDir), st)
	}
	if err := f.download(ctx, src, commit, st.Path); err != nil {
		return st, false, err
	}
	st.Commit, st.ETag, st.Synced = commit, etag, time.Now().UTC()
	return st, true, writeState(src.Dir(f.AgentDir), st)
}

// resolve splits the source into its ref and folder, by asking GitHub
// which ref there is.
func (f *Fetcher) resolve(ctx context.Context, src Source) (State, error) {
	for _, c := range src.candidates() {
		_, _, err := f.head(ctx, src, c[0], "")
		var failure *Failure
		if errors.As(err, &failure) && (failure.Status == http.StatusNotFound || failure.Status == http.StatusUnprocessableEntity) && c[0] != "" {
			continue
		}
		if err != nil {
			return State{}, err
		}
		return State{Source: src.Where(), Ref: c[0], Path: c[1]}, nil
	}
	return State{}, fmt.Errorf("%s: GitHub knows no branch, tag or commit at the start of %q", src, src.Rest)
}

// Failure is a request GitHub turned down.
type Failure struct {
	Status  int
	Message string
}

func (e *Failure) Error() string {
	switch e.Status {
	case http.StatusNotFound:
		return "GitHub has no such repository or ref, or it is private and endmin is not signed in to GitHub (/setup)"
	case http.StatusForbidden, http.StatusTooManyRequests:
		return "GitHub refused for now, likely its rate limit; signing in to GitHub (/setup) raises it: " + e.Message
	}
	return fmt.Sprintf("GitHub answered %d: %s", e.Status, e.Message)
}

// head is the commit ref is at now, or none when it is still the one etag
// was given for.
func (f *Fetcher) head(ctx context.Context, src Source, ref, etag string) (commit, newTag string, err error) {
	req, err := f.request(ctx, "/repos/"+src.Owner+"/"+src.Repo+"/commits/"+refPath(ref))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Accept", "application/vnd.github.sha")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := f.send(req)
	if err != nil {
		return "", "", err
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if err = errors.Join(err, resp.Body.Close()); err != nil {
		return "", "", err
	}
	switch {
	case resp.StatusCode == http.StatusNotModified:
		return "", etag, nil
	case resp.StatusCode != http.StatusOK:
		return "", "", failure(resp.StatusCode, body)
	}
	commit = strings.TrimSpace(string(body))
	if len(commit) < 7 || strings.ContainsAny(commit, "/ \n{") {
		return "", "", fmt.Errorf("GitHub gave %q for a commit", commit)
	}
	return commit, resp.Header.Get("ETag"), nil
}

func (f *Fetcher) request(ctx context.Context, apiPath string) (*http.Request, error) {
	api := strings.TrimSuffix(f.API, "/")
	if api == "" {
		api = "https://api.github.com"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, api+apiPath, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "endmin")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if f.Token != nil {
		if token, ok := f.Token(ctx); ok {
			req.Header.Set("Authorization", "Bearer "+token)
		}
	}
	return req, nil
}

func (f *Fetcher) send(req *http.Request) (*http.Response, error) {
	doer := f.Doer
	if doer == nil {
		doer = http.DefaultClient
	}
	resp, err := doer.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ask GitHub: %w", err)
	}
	return resp, nil
}

func failure(status int, body []byte) error {
	var answer struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &answer) != nil || answer.Message == "" {
		answer.Message = http.StatusText(status)
	}
	return &Failure{Status: status, Message: answer.Message}
}

// download puts the folder of the repository at commit in place of the
// copy's, in one move, so a reader sees the old skills or the new ones.
func (f *Fetcher) download(ctx context.Context, src Source, commit, folder string) (err error) {
	req, err := f.request(ctx, "/repos/"+src.Owner+"/"+src.Repo+"/tarball/"+commit)
	if err != nil {
		return err
	}
	resp, err := f.send(req)
	if err != nil {
		return err
	}
	defer base.JoinErr(&err, resp.Body.Close)
	if resp.StatusCode != http.StatusOK {
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return errors.Join(failure(resp.StatusCode, body), readErr)
	}
	dir := src.Dir(f.AgentDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	fresh, err := os.MkdirTemp(dir, ".new-")
	if err != nil {
		return err
	}
	defer base.JoinErr(&err, func() error { return os.RemoveAll(fresh) })
	found, err := extract(resp.Body, fresh, folder)
	if err != nil {
		return fmt.Errorf("%s: %w", src, err)
	}
	if !found {
		return fmt.Errorf("%s: the repository has no folder %q", src, folder)
	}
	tree := src.SkillsDir(f.AgentDir)
	old := fresh + ".old"
	if err := os.Rename(tree, old); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(fresh, tree); err != nil {
		return errors.Join(err, os.Rename(old, tree))
	}
	return os.RemoveAll(old)
}

// extract writes the files of the tarball under folder into dir, and says
// whether there were any. Links and other special files are left out.
func extract(r io.Reader, dir, folder string) (found bool, err error) {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return false, fmt.Errorf("read the archive: %w", err)
	}
	defer base.JoinErr(&err, zr.Close)
	tr := tar.NewReader(zr)
	var total int64
	files := 0
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return found, nil
		}
		if err != nil {
			return found, fmt.Errorf("read the archive: %w", err)
		}
		// The archive keeps everything in one folder named for the commit.
		_, name, ok := strings.Cut(path.Clean(hdr.Name), "/")
		if !ok {
			continue
		}
		if folder != "" {
			if name == folder {
				found = true
				continue
			}
			rest, ok := strings.CutPrefix(name, folder+"/")
			if !ok {
				continue
			}
			name = rest
		}
		if !filepath.IsLocal(name) {
			continue
		}
		target := filepath.Join(dir, filepath.FromSlash(name))
		switch hdr.Typeflag {
		case tar.TypeDir:
			found = true
			if err := os.MkdirAll(target, 0o755); err != nil {
				return found, err
			}
		case tar.TypeReg:
			found = true
			files++
			total += hdr.Size
			if files > maxFiles || total > maxBytes {
				return found, fmt.Errorf("more than %d files or %d MiB; point to the folder of the skills", maxFiles, maxBytes>>20)
			}
			if err := writeFile(target, tr, hdr.FileInfo().Mode()); err != nil {
				return found, err
			}
		}
	}
}

func writeFile(target string, r io.Reader, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	perm := os.FileMode(0o644)
	if mode&0o111 != 0 {
		perm = 0o755
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, r)
	return errors.Join(err, out.Close())
}

func writeState(dir string, st State) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".state-")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if err = errors.Join(err, tmp.Close()); err != nil {
		return errors.Join(err, os.Remove(tmp.Name()))
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, stateName))
}
