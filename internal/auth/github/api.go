package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// Answer is what the API said.
type Answer struct {
	Status int
	Body   []byte
	// More says there is another page.
	More bool
}

// Failure is a request GitHub turned down.
type Failure struct {
	Status  int
	Message string
}

func (f *Failure) Error() string { return fmt.Sprintf("GitHub answered %d: %s", f.Status, f.Message) }

// maxAnswer bounds an answer, such as the log of a job.
const maxAnswer = 32 << 20

const apiVersion = "2022-11-28"

// Request builds a GitHub API request for path, which begins with a slash.
func Request(ctx context.Context, token, method, api, path string, body []byte) (*http.Request, error) {
	if api == "" {
		api = "https://api.github.com"
	}
	api = strings.TrimSuffix(api, "/")
	if !strings.HasPrefix(path, "/") {
		return nil, fmt.Errorf("%q is no path of the API", path)
	}
	req, err := http.NewRequestWithContext(ctx, method, api+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "endmin")
	req.Header.Set("X-GitHub-Api-Version", apiVersion)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

// Send does req with doer, or the default client when doer is nil.
func Send(doer spec.Doer, req *http.Request) (*http.Response, error) {
	if doer == nil {
		doer = http.DefaultClient
	}
	resp, err := doer.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ask GitHub: %w", err)
	}
	return resp, nil
}

func (g *GitHub) do(req *http.Request) (*http.Response, []byte, error) {
	req.Header.Set("User-Agent", "endmin")
	resp, err := Send(g.Doer, req)
	if err != nil {
		return nil, nil, err
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	return resp, body, errors.Join(readErr, resp.Body.Close())
}

// Call asks the API for path, which begins with a slash.
func (g *GitHub) Call(ctx context.Context, token, method, path string, body []byte) (Answer, error) {
	req, err := Request(ctx, token, method, g.API, path, body)
	if err != nil {
		return Answer{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, data, err := g.do(req)
	if err != nil {
		return Answer{}, err
	}
	answer := Answer{Status: resp.StatusCode, Body: data, More: strings.Contains(resp.Header.Get("Link"), `rel="next"`)}
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return answer, ErrRefused
	case resp.StatusCode >= 300:
		return answer, &Failure{Status: resp.StatusCode, Message: why(data)}
	}
	return answer, nil
}

// why is what an error of the API says, with what it says of each field.
func why(data []byte) string {
	var said struct {
		Message string `json:"message"`
		Errors  []any  `json:"errors"`
	}
	if err := json.Unmarshal(data, &said); err != nil || said.Message == "" {
		return strings.TrimSpace(string(data[:min(len(data), 300)]))
	}
	for _, one := range said.Errors {
		switch one := one.(type) {
		case string:
			said.Message += "; " + one
		case map[string]any:
			if text, ok := one["message"].(string); ok && text != "" {
				said.Message += "; " + text
			} else {
				said.Message += fmt.Sprintf("; %v of %v: %v", one["field"], one["resource"], one["code"])
			}
		}
	}
	return said.Message
}
