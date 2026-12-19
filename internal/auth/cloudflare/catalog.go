package cloudflare

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// DescriptionURL is Cloudflare's description of its API.
const DescriptionURL = "https://raw.githubusercontent.com/cloudflare/api-schemas/main/openapi.json"

const (
	descriptionFile = "cloudflare-api.json"
	fresh           = 7 * 24 * time.Hour
	maxDescription  = 128 << 20
	downloadTime    = 2 * time.Minute
)

// ErrNoCall says the API has no such call.
var ErrNoCall = errors.New("the Cloudflare API has no such call")

// Param is a parameter in the path or query of a call.
type Param struct {
	Ref         string          `json:"$ref"`
	Name        string          `json:"name"`
	In          string          `json:"in"`
	Required    bool            `json:"required"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
}

// Call is one thing the API can do.
type Call struct {
	Method, Path         string
	Summary, Description string
	Params               []Param
	// Body is the schema of its JSON body, empty when it takes none, and
	// OtherBody the type of a body that is not JSON.
	Body         json.RawMessage
	BodyRequired bool
	OtherBody    string
	// Permissions are those of which a token needs one.
	Permissions []string
	Deprecated  bool
	search      string
}

// Name is how a call is written: GET /zones/{zone_id}.
func (c *Call) Name() string { return c.Method + " " + c.Path }

// Catalog is every call of the API.
type Catalog struct {
	calls   []*Call
	schemas map[string]json.RawMessage
}

// ParseCatalog reads an OpenAPI description.
func ParseCatalog(r io.Reader) (*Catalog, error) {
	var doc struct {
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components struct {
			Schemas    map[string]json.RawMessage `json:"schemas"`
			Parameters map[string]Param           `json:"parameters"`
		} `json:"components"`
	}
	if err := json.NewDecoder(r).Decode(&doc); err != nil {
		return nil, fmt.Errorf("cloudflare: read the description of the API: %w", err)
	}
	c := &Catalog{schemas: doc.Components.Schemas}
	resolve := func(params []Param) []Param {
		for i, p := range params {
			if name, ok := strings.CutPrefix(p.Ref, "#/components/parameters/"); ok {
				params[i] = doc.Components.Parameters[name]
			}
		}
		return params
	}
	for path, methods := range doc.Paths {
		var shared []Param
		if raw, ok := methods["parameters"]; ok {
			if err := json.Unmarshal(raw, &shared); err != nil {
				return nil, fmt.Errorf("cloudflare: the parameters of %s: %w", path, err)
			}
		}
		for method, raw := range methods {
			method = strings.ToUpper(method)
			if !slices.Contains(methodNames, method) {
				continue
			}
			var op struct {
				Summary     string   `json:"summary"`
				Description string   `json:"description"`
				Tags        []string `json:"tags"`
				Parameters  []Param  `json:"parameters"`
				RequestBody struct {
					Required bool `json:"required"`
					Content  map[string]struct {
						Schema json.RawMessage `json:"schema"`
					} `json:"content"`
				} `json:"requestBody"`
				Permissions []string `json:"x-api-token-group"`
				Deprecated  bool     `json:"deprecated"`
			}
			if err := json.Unmarshal(raw, &op); err != nil {
				return nil, fmt.Errorf("cloudflare: %s %s: %w", method, path, err)
			}
			call := &Call{
				Method: method, Path: path, Summary: op.Summary, Description: op.Description,
				Params: resolve(slices.Concat(shared, op.Parameters)), Permissions: op.Permissions, Deprecated: op.Deprecated,
				BodyRequired: op.RequestBody.Required,
				search:       strings.ToLower(strings.NewReplacer("_", " ", "/", " ", "{", " ", "}", " ", "-", " ").Replace(op.Summary + " " + strings.Join(op.Tags, " ") + " " + path)),
			}
			for kind, content := range op.RequestBody.Content {
				if kind == "application/json" {
					call.Body = content.Schema
				} else if call.OtherBody == "" || kind < call.OtherBody {
					call.OtherBody = kind
				}
			}
			c.calls = append(c.calls, call)
		}
	}
	slices.SortFunc(c.calls, func(a, b *Call) int {
		return strings.Compare(a.Path+" "+a.Method, b.Path+" "+b.Method)
	})
	return c, nil
}

// Find lists the calls that have every word of query, the closest first.
func (c *Catalog) Find(query string, most int) []*Call {
	words := strings.Fields(strings.ToLower(strings.NewReplacer("_", " ", "/", " ", "-", " ").Replace(query)))
	type hit struct {
		call  *Call
		score int
	}
	var hits []hit
	for _, call := range c.calls {
		score := len(call.Path)
		if call.Deprecated {
			score += 500
		}
		all := len(words) > 0
		for _, word := range words {
			// A plural finds the one as well.
			stem := strings.TrimSuffix(word, "s")
			if !strings.Contains(call.search, stem) {
				all = false
				break
			}
			if strings.Contains(strings.ToLower(call.Summary), stem) {
				score -= 100
			}
		}
		if all {
			hits = append(hits, hit{call, score})
		}
	}
	slices.SortStableFunc(hits, func(a, b hit) int { return a.score - b.score })
	out := make([]*Call, 0, min(len(hits), most))
	for _, h := range hits[:min(len(hits), most)] {
		out = append(out, h.call)
	}
	return out
}

// Match is the call a request with this path is, query and all.
func (c *Catalog) Match(method, path string) (*Call, error) {
	path, _, _ = strings.Cut(path, "?")
	want := strings.Split(strings.Trim(path, "/"), "/")
	var best *Call
	fewest := len(want) + 1
	others := []string{}
	for _, call := range c.calls {
		have := strings.Split(strings.Trim(call.Path, "/"), "/")
		if len(have) != len(want) {
			continue
		}
		open, same := 0, true
		for i, part := range have {
			switch {
			case strings.HasPrefix(part, "{"):
				same = want[i] != ""
				open++
			default:
				same = part == want[i]
			}
			if !same {
				break
			}
		}
		if !same {
			continue
		}
		if call.Method != method {
			others = append(others, call.Method)
			continue
		}
		if open < fewest {
			best, fewest = call, open
		}
	}
	if best != nil {
		return best, nil
	}
	if len(others) > 0 {
		return nil, fmt.Errorf("%w: %s %s; this path takes %s", ErrNoCall, method, path, strings.Join(others, ", "))
	}
	return nil, fmt.Errorf("%w: %s %s; look it up with find", ErrNoCall, method, path)
}

// Library keeps the catalog, downloaded once a week into a folder.
type Library struct {
	dir, url string
	doer     spec.Doer

	mu      sync.Mutex
	catalog *Catalog
	at      time.Time
}

// NewLibrary keeps the description in dir; an empty url is Cloudflare's.
func NewLibrary(dir, url string, doer spec.Doer) *Library {
	if url == "" {
		url = DescriptionURL
	}
	if doer == nil {
		doer = &http.Client{Timeout: downloadTime}
	}
	return &Library{dir: dir, url: url, doer: doer}
}

// Catalog is the API as described today or at most a week ago. When it cannot
// be downloaded again, the copy that is there serves.
func (l *Library) Catalog(ctx context.Context) (*Catalog, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	path := filepath.Join(l.dir, descriptionFile)
	info, err := os.Stat(path)
	if err != nil || time.Since(info.ModTime()) > fresh {
		if fetchErr := l.download(ctx, path); fetchErr != nil && err != nil {
			return nil, fetchErr
		}
		if info, err = os.Stat(path); err != nil {
			return nil, err
		}
	}
	if l.catalog != nil && l.at.Equal(info.ModTime()) {
		return l.catalog, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	catalog, err := ParseCatalog(f)
	if err := errors.Join(err, f.Close()); err != nil {
		return nil, err
	}
	l.catalog, l.at = catalog, info.ModTime()
	return catalog, nil
}

func (l *Library) download(ctx context.Context, path string) (err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, l.url, nil)
	if err != nil {
		return err
	}
	resp, err := l.doer.Do(req)
	if err != nil {
		return fmt.Errorf("cloudflare: get the description of the API: %w", err)
	}
	defer base.JoinErr(&err, resp.Body.Close)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("cloudflare: get the description of the API: %s", resp.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxDescription+1))
	if err != nil {
		return fmt.Errorf("cloudflare: get the description of the API: %w", err)
	}
	if len(raw) > maxDescription || !json.Valid(raw) {
		return errors.New("cloudflare: the description of the API is not usable")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return base.WriteFileAtomic(path, raw, 0o600)
}
