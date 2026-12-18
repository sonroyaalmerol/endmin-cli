package cloudflare

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
)

var methodNames = []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}

// expecting parts what a check sends from what it wants to see.
const expecting = "expect"

// Request is a request as a plan writes it: PATCH /zones/ID/dns_records/ID
// {"content":"192.0.2.1"}, or for a check GET /zones/ID/dns_records/ID expect
// {"content":"192.0.2.1"}.
type Request struct {
	Method, Path string
	Body         json.RawMessage
	// Expect is what the result has to hold, with any more beside it.
	Expect json.RawMessage
	// Gone says that a check wants to find nothing there any more.
	Gone bool
}

// ParseRequest reads a request.
func ParseRequest(text string) (Request, error) {
	method, rest, _ := strings.Cut(strings.TrimSpace(text), " ")
	if !slices.Contains(methodNames, method) {
		return Request{}, fmt.Errorf("a request starts with %s, not %q", strings.Join(methodNames, ", "), method)
	}
	rest = strings.TrimSpace(rest)
	path, rest := cutSpace(rest)
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || strings.Contains(path, "..") || strings.Contains(path, "#") {
		return Request{}, fmt.Errorf("the path has to be one of the API, such as /zones, not %q", path)
	}
	r := Request{Method: method, Path: path}
	if word, after := cutSpace(rest); word == expecting && after == "gone" {
		r.Gone = true
	} else if word == expecting {
		r.Expect = json.RawMessage(after)
	} else {
		r.Body = json.RawMessage(rest)
	}
	for _, raw := range []json.RawMessage{r.Body, r.Expect} {
		if len(raw) == 0 {
			continue
		}
		if _, err := decode(raw); err != nil {
			return Request{}, fmt.Errorf("what follows the path has to be one JSON value: %w", err)
		}
	}
	if method == http.MethodGet && len(r.Body) > 0 {
		return Request{}, errors.New(`a GET takes no body; to say what it has to find, write expect before it: GET /zones expect {"status":"active"}`)
	}
	return r, nil
}

func cutSpace(text string) (word, rest string) {
	if i := strings.IndexAny(text, " \t\n\r"); i >= 0 {
		return text[:i], strings.TrimSpace(text[i:])
	}
	return text, ""
}

// Check says what is wrong with a request by the description of the API.
func (c *Catalog) Check(r Request) (*Call, error) {
	call, err := c.Match(r.Method, r.Path)
	if err != nil {
		return nil, err
	}
	var problems []string
	_, query, _ := strings.Cut(r.Path, "?")
	given, err := url.ParseQuery(query)
	if err != nil {
		return nil, fmt.Errorf("the query cannot be read: %w", err)
	}
	var names []string
	for _, p := range call.Params {
		if p.In != "query" || p.Name == "" {
			continue
		}
		names = append(names, p.Name)
		if p.Required && !given.Has(p.Name) {
			problems = append(problems, "it needs the query parameter "+p.Name)
		}
	}
	for name := range given {
		// Filters on parts are written name.contains or name[contains].
		root, _, _ := strings.Cut(name, "[")
		if !slices.Contains(names, name) && !slices.Contains(names, root) {
			problems = append(problems, fmt.Sprintf("it has no query parameter %s; it has %s", name, strings.Join(names, ", ")))
		}
	}
	switch {
	case len(r.Body) == 0:
		if call.BodyRequired && r.Method != http.MethodGet {
			problems = append(problems, "it needs a body")
		}
	case len(call.Body) == 0 && call.OtherBody != "":
		problems = append(problems, "its body is "+call.OtherBody+" and not JSON")
	case len(call.Body) > 0:
		value, err := decode(r.Body)
		if err != nil {
			return nil, err
		}
		problems = append(problems, c.unknown("the body", call.Body, value, 0)...)
		problems = append(problems, c.wrong("the body", call.Body, value, r.Method == http.MethodPatch, 0)...)
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return nil, fmt.Errorf("%s: %s", call.Name(), strings.Join(slices.Compact(problems), "; "))
	}
	return call, nil
}

// small are things whose removal is undone by making them again.
var small = regexp.MustCompile(`/(dns_records|pagerules|rules|routes|filters|firewall/access_rules/rules|healthchecks|tags)/[^/]+$`)

// Risk says how risky a request is. Every change is one to a live system, and
// removing what holds data or other things cannot be taken back.
func (r Request) Risk() (risk.Level, string) {
	path, _, _ := strings.Cut(r.Path, "?")
	switch {
	case r.Method == http.MethodGet:
		return risk.Low, ""
	case r.Method == http.MethodDelete && !small.MatchString(path):
		return risk.Extreme, "deletes what may not come back"
	case strings.HasSuffix(path, "/query") || strings.HasSuffix(path, "/raw"):
		return risk.Extreme, "runs statements on a database"
	case strings.Contains(path, "/tokens") || strings.Contains(path, "/members"):
		return risk.Extreme, "changes who has access"
	}
	return risk.High, "changes a live system"
}

// credential are paths whose result lets one in.
var credential = regexp.MustCompile(`/(token|secret|credentials|key|access/keys|keys/[^/]+|basic-auth-credentials)$`)

// GivesAway says whether the result of a request is a credential, which no
// model may see.
func (r Request) GivesAway() bool {
	path, _, _ := strings.Cut(r.Path, "?")
	return credential.MatchString(path) && !strings.Contains(path, "/storage/kv/")
}

// Holds says whether result has all that want has; a list has it when one of
// its items does.
func Holds(result, want json.RawMessage) (bool, error) {
	a, err := decode(result)
	if err != nil {
		return false, fmt.Errorf("the result is no JSON: %w", err)
	}
	b, err := decode(want)
	if err != nil {
		return false, err
	}
	return holds(a, b), nil
}

func holds(have, want any) bool {
	switch w := want.(type) {
	case map[string]any:
		if list, ok := have.([]any); ok {
			return slices.ContainsFunc(list, func(one any) bool { return holds(one, want) })
		}
		h, ok := have.(map[string]any)
		if !ok {
			return false
		}
		for name, value := range w {
			got, there := h[name]
			if !there && value != nil || there && !holds(got, value) {
				return false
			}
		}
		return true
	case []any:
		h, ok := have.([]any)
		if !ok || len(w) == 0 && len(h) > 0 {
			return false
		}
		for _, one := range w {
			if !slices.ContainsFunc(h, func(got any) bool { return holds(got, one) }) {
				return false
			}
		}
		return true
	case json.Number:
		h, ok := have.(json.Number)
		if !ok {
			return false
		}
		x, errX := h.Float64()
		y, errY := w.Float64()
		return errX == nil && errY == nil && x == y
	}
	return have == want
}
