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

func (g *GitHub) do(req *http.Request) (*http.Response, []byte, error) {
	req.Header.Set("User-Agent", "endmin")
	doer := g.Doer
	if doer == nil {
		doer = http.DefaultClient
	}
	resp, err := doer.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("ask GitHub: %w", err)
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	return resp, body, errors.Join(readErr, resp.Body.Close())
}

// Call asks the API for path, which begins with a slash.
func (g *GitHub) Call(ctx context.Context, token, method, path string, body []byte) (Answer, error) {
	api := g.API
	if api == "" {
		api = "https://api.github.com"
	}
	if !strings.HasPrefix(path, "/") {
		return Answer{}, fmt.Errorf("%q is no path of the API", path)
	}
	req, err := http.NewRequestWithContext(ctx, method, api+path, bytes.NewReader(body))
	if err != nil {
		return Answer{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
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
