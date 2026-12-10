package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/errs"
)

const (
	WebSearchToolName = "web_search"
	FetchToolName     = "fetch_content"
	BraveKeyEnv       = "BRAVE_API_KEY"

	defaultCount   = 5
	maxCount       = 10
	userAgent      = "endmin-cli"
	truncateMarker = "\n[truncated]"
)

var (
	ErrScheme     = errors.New("web: only http and https URLs are supported")
	ErrStatus     = errors.New("web: the server returned an unexpected status")
	ErrEmptyQuery = errors.New("web: the search query is empty")
	ErrNoResults  = errors.New("web: the search returned no results")

	scriptPattern  = regexp.MustCompile(`(?is)<script[^>]*>.*?</script>`)
	stylePattern   = regexp.MustCompile(`(?is)<style[^>]*>.*?</style>`)
	tagPattern     = regexp.MustCompile(`(?s)<[^>]*>`)
	spacePattern   = regexp.MustCompile(`[ \t\r\f\v]+`)
	linkPattern    = regexp.MustCompile(`(?is)<a[^>]*class="[^"]*result__a[^"]*"[^>]*href="([^"]+)"[^>]*>(.*?)</a>`)
	snippetPattern = regexp.MustCompile(`(?is)<a[^>]*class="[^"]*result__snippet[^"]*"[^>]*>(.*?)</a>`)
)

type Client struct {
	HTTP     *http.Client
	BraveURL string
	DDGURL   string
	Env      func(string) string
	MaxBytes int64
	MaxText  int
}

type searchResult struct {
	Title   string
	URL     string
	Snippet string
}

type braveResponse struct {
	Web struct {
		Results []struct {
			Title       string `json:"title"`
			URL         string `json:"url"`
			Description string `json:"description"`
		} `json:"results"`
	} `json:"web"`
}

type searchArgs struct {
	Query string `json:"query"`
	Count int    `json:"count"`
}

type fetchArgs struct {
	URL string `json:"url"`
}

func New() *Client {
	return &Client{
		HTTP:     &http.Client{Timeout: 20 * time.Second},
		BraveURL: "https://api.search.brave.com/res/v1/web/search",
		DDGURL:   "https://html.duckduckgo.com/html/",
		Env:      os.Getenv,
		MaxBytes: 2 << 20,
		MaxText:  64 << 10,
	}
}

func (c *Client) Search(ctx context.Context, query string, count int) (string, error) {
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return "", ErrEmptyQuery
	}
	count = clampCount(count)
	if c.env(BraveKeyEnv) != "" {
		return c.braveSearch(ctx, trimmed, count)
	}
	return c.ddgSearch(ctx, trimmed, count)
}

func (c *Client) Fetch(ctx context.Context, rawURL string) (text string, err error) {
	parsed, parseErr := url.Parse(strings.TrimSpace(rawURL))
	if parseErr != nil {
		return "", fmt.Errorf("%w: %s", ErrScheme, rawURL)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", fmt.Errorf("%w: %s", ErrScheme, rawURL)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return "", err
	}
	resp, err := c.send(req)
	if err != nil {
		return "", err
	}
	body, err := readBody(resp.Body, c.maxBytes())
	if err != nil {
		return "", err
	}
	text = string(body)
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "html") {
		text = cleanHTML(text)
	}
	return c.trim(text), nil
}

func (c *Client) Tools() []llm.Tool {
	return []llm.Tool{
		{
			ToolSpec: llm.ToolSpec{
				Name:        WebSearchToolName,
				Description: "Search the web and return numbered titles, URLs and snippets. Uses Brave when BRAVE_API_KEY is set, otherwise keyless DuckDuckGo HTML.",
				Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["query"],"properties":{"query":{"type":"string"},"count":{"type":"integer","minimum":1,"maximum":10}}}`),
			},
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				if err := ctx.Err(); err != nil {
					return "", err
				}
				var input searchArgs
				if err := decodeToolArgs(args, &input); err != nil {
					return "", err
				}
				return c.Search(ctx, input.Query, input.Count)
			},
		},
		{
			ToolSpec: llm.ToolSpec{
				Name:        FetchToolName,
				Description: "Fetch an http or https URL and return it as text. HTML is reduced to readable text.",
				Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["url"],"properties":{"url":{"type":"string"}}}`),
			},
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				if err := ctx.Err(); err != nil {
					return "", err
				}
				var input fetchArgs
				if err := decodeToolArgs(args, &input); err != nil {
					return "", err
				}
				return c.Fetch(ctx, input.URL)
			},
		},
	}
}

func (c *Client) braveSearch(ctx context.Context, query string, count int) (out string, err error) {
	endpoint, err := url.Parse(c.BraveURL)
	if err != nil {
		return "", err
	}
	values := endpoint.Query()
	values.Set("q", query)
	values.Set("count", strconv.Itoa(count))
	endpoint.RawQuery = values.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Subscription-Token", c.env(BraveKeyEnv))
	resp, err := c.send(req)
	if err != nil {
		return "", err
	}
	defer errs.Join(&err, func() error { return resp.Body.Close() })
	var payload braveResponse
	if err = json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return "", err
	}
	results := make([]searchResult, 0, len(payload.Web.Results))
	for _, item := range payload.Web.Results {
		results = append(results, searchResult{Title: cleanText(item.Title), URL: item.URL, Snippet: cleanText(item.Description)})
	}
	return formatResults(results)
}

func (c *Client) ddgSearch(ctx context.Context, query string, count int) (string, error) {
	endpoint, err := url.Parse(c.DDGURL)
	if err != nil {
		return "", err
	}
	values := endpoint.Query()
	values.Set("q", query)
	endpoint.RawQuery = values.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return "", err
	}
	resp, err := c.send(req)
	if err != nil {
		return "", err
	}
	body, err := readBody(resp.Body, c.maxBytes())
	if err != nil {
		return "", err
	}
	results := parseDDG(body)
	if len(results) > count {
		results = results[:count]
	}
	return formatResults(results)
}

func (c *Client) send(req *http.Request) (resp *http.Response, err error) {
	req.Header.Set("User-Agent", userAgent)
	resp, err = c.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		code := resp.StatusCode
		errs.Join(&err, func() error { return resp.Body.Close() })
		return nil, errors.Join(err, fmt.Errorf("%w: %d", ErrStatus, code))
	}
	return resp, nil
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 20 * time.Second}
}

func (c *Client) env(name string) string {
	if c.Env != nil {
		return c.Env(name)
	}
	return os.Getenv(name)
}

func (c *Client) maxBytes() int64 {
	if c.MaxBytes > 0 {
		return c.MaxBytes
	}
	return 2 << 20
}

func (c *Client) trim(text string) string {
	limit := c.MaxText
	if limit <= 0 {
		limit = 64 << 10
	}
	if len(text) <= limit {
		return text
	}
	return text[:limit] + truncateMarker
}

func readBody(body io.ReadCloser, limit int64) (data []byte, err error) {
	defer errs.Join(&err, func() error { return body.Close() })
	return io.ReadAll(io.LimitReader(body, limit))
}

func clampCount(count int) int {
	if count <= 0 {
		return defaultCount
	}
	if count > maxCount {
		return maxCount
	}
	return count
}

func formatResults(results []searchResult) (string, error) {
	if len(results) == 0 {
		return "", ErrNoResults
	}
	lines := make([]string, 0, len(results)*3)
	for index, result := range results {
		lines = append(lines, fmt.Sprintf("%d. %s", index+1, result.Title))
		lines = append(lines, "   "+result.URL)
		lines = append(lines, "   "+result.Snippet)
	}
	return strings.Join(lines, "\n"), nil
}

func parseDDG(data []byte) []searchResult {
	links := linkPattern.FindAllSubmatch(data, -1)
	snippets := snippetPattern.FindAllSubmatch(data, -1)
	results := make([]searchResult, 0, len(links))
	for index, link := range links {
		snippet := ""
		if index < len(snippets) {
			snippet = cleanText(string(snippets[index][1]))
		}
		results = append(results, searchResult{
			Title:   cleanText(string(link[2])),
			URL:     decodeDDG(string(link[1])),
			Snippet: snippet,
		})
	}
	return results
}

func decodeDDG(href string) string {
	raw := html.UnescapeString(strings.TrimSpace(href))
	if strings.HasPrefix(raw, "//") {
		raw = "https:" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if target := parsed.Query().Get("uddg"); target != "" {
		return target
	}
	return raw
}

func cleanText(text string) string {
	stripped := tagPattern.ReplaceAllString(text, " ")
	unescaped := html.UnescapeString(stripped)
	return strings.TrimSpace(spacePattern.ReplaceAllString(unescaped, " "))
}

func cleanHTML(text string) string {
	text = scriptPattern.ReplaceAllString(text, " ")
	text = stylePattern.ReplaceAllString(text, " ")
	text = tagPattern.ReplaceAllString(text, " ")
	text = html.UnescapeString(text)
	lines := make([]string, 0, 64)
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(spacePattern.ReplaceAllString(line, " "))
		if line == "" {
			continue
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func decodeToolArgs(args json.RawMessage, target any) error {
	trimmed := strings.TrimSpace(string(args))
	if trimmed == "" {
		trimmed = "{}"
	}
	decoder := json.NewDecoder(strings.NewReader(trimmed))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target)
}
