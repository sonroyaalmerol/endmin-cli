// Package web searches the web and fetches pages for a model.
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
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/tooldef"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

const (
	WebSearchToolName = "web_search"
	WebFetchToolName  = "fetch_content"
	WebBraveKeyEnv    = "BRAVE_API_KEY"

	defaultCount   = 5
	maxCount       = 10
	userAgent      = "endmin"
	truncateMarker = "\n[truncated]"
)

var (
	ErrWebScheme     = errors.New("web: only http and https URLs are supported")
	ErrWebStatus     = errors.New("web: the server returned an unexpected status")
	ErrWebEmptyQuery = errors.New("web: the search query is empty")
	ErrWebNoResults  = errors.New("web: the search returned no results")

	scriptPattern  = regexp.MustCompile(`(?is)<script[^>]*>.*?</script>`)
	stylePattern   = regexp.MustCompile(`(?is)<style[^>]*>.*?</style>`)
	tagPattern     = regexp.MustCompile(`(?s)<[^>]*>`)
	spacePattern   = regexp.MustCompile(`[ \t\r\f\v]+`)
	linkPattern    = regexp.MustCompile(`(?is)<a[^>]*class="[^"]*result__a[^"]*"[^>]*href="([^"]+)"[^>]*>(.*?)</a>`)
	snippetPattern = regexp.MustCompile(`(?is)<a[^>]*class="[^"]*result__snippet[^"]*"[^>]*>(.*?)</a>`)
)

var (
	webSearchDescription = prompt.New("toolloop/web_search", `Search the web and return numbered titles, URLs and snippets. Uses Brave when {{.BraveKeyEnv}} is set, otherwise keyless DuckDuckGo HTML.`, "BraveKeyEnv")
	webFetchDescription  = prompt.New("toolloop/fetch_content", `Fetch an http or https URL and return it as text. HTML is reduced to readable text.`)
)

type WebClient struct {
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

func NewWebClient() *WebClient {
	return &WebClient{
		HTTP:     &http.Client{Timeout: 20 * time.Second},
		BraveURL: "https://api.search.brave.com/res/v1/web/search",
		DDGURL:   "https://html.duckduckgo.com/html/",
		Env:      os.Getenv,
		MaxBytes: 2 << 20,
		MaxText:  64 << 10,
	}
}

func (c *WebClient) Search(ctx context.Context, query string, count int) (string, error) {
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return "", ErrWebEmptyQuery
	}
	count = clampCount(count)
	out, err := c.search(ctx, trimmed, count)
	// Models write queries as for a search engine with operators: quotes,
	// OR, site: and the like often find nothing. The plain words may.
	if errors.Is(err, ErrWebNoResults) {
		if plain := plainQuery(trimmed); plain != "" && plain != trimmed {
			if out, err = c.search(ctx, plain, count); err == nil {
				out = fmt.Sprintf(webPlainFmt, trimmed, plain) + out
			}
		}
	}
	return out, err
}

const webPlainFmt = "Nothing matched %q, so these are the results for its plain words, %q:\n\n"

func (c *WebClient) search(ctx context.Context, query string, count int) (string, error) {
	if c.env(WebBraveKeyEnv) != "" {
		return c.braveSearch(ctx, query, count)
	}
	return c.ddgSearch(ctx, query, count)
}

// plainQuery is a query without quotes, operators and repeated words.
func plainQuery(query string) string {
	var words []string
	for word := range strings.FieldsSeq(strings.NewReplacer(`"`, " ", "(", " ", ")", " ", "“", " ", "”", " ").Replace(query)) {
		upper := strings.ToUpper(word)
		if upper == "OR" || upper == "AND" || upper == "NOT" || strings.Contains(word, ":") || strings.HasPrefix(word, "-") {
			continue
		}
		word = strings.TrimPrefix(word, "+")
		if word != "" && !slices.Contains(words, word) {
			words = append(words, word)
		}
	}
	return strings.Join(words, " ")
}

func (c *WebClient) Fetch(ctx context.Context, rawURL string) (text string, err error) {
	parsed, parseErr := url.Parse(strings.TrimSpace(rawURL))
	if parseErr != nil {
		return "", fmt.Errorf("%w: %s", ErrWebScheme, rawURL)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", fmt.Errorf("%w: %s", ErrWebScheme, rawURL)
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

func (c *WebClient) Tools() []tooldef.Tool {
	return []tooldef.Tool{
		{
			Name:        WebSearchToolName,
			Parallel:    true,
			Description: webSearchDescription.With(map[string]any{"BraveKeyEnv": WebBraveKeyEnv}),
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["query"],"properties":{"query":{"type":"string"},"count":{"type":"integer","minimum":1,"maximum":10}}}`),
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				if err := ctx.Err(); err != nil {
					return "", err
				}
				var input searchArgs
				if err := tooldef.DecodeArgs(args, &input); err != nil {
					return "", err
				}
				return c.Search(ctx, input.Query, input.Count)
			},
		},
		{
			Name:        WebFetchToolName,
			Parallel:    true,
			Description: webFetchDescription.Text(),
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["url"],"properties":{"url":{"type":"string"}}}`),
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				if err := ctx.Err(); err != nil {
					return "", err
				}
				var input fetchArgs
				if err := tooldef.DecodeArgs(args, &input); err != nil {
					return "", err
				}
				return c.Fetch(ctx, input.URL)
			},
		},
	}
}

func (c *WebClient) braveSearch(ctx context.Context, query string, count int) (out string, err error) {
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
	req.Header.Set("X-Subscription-Token", c.env(WebBraveKeyEnv))
	resp, err := c.send(req)
	if err != nil {
		return "", err
	}
	defer base.JoinErr(&err, func() error { return resp.Body.Close() })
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

func (c *WebClient) ddgSearch(ctx context.Context, query string, count int) (string, error) {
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

func (c *WebClient) send(req *http.Request) (resp *http.Response, err error) {
	req.Header.Set("User-Agent", userAgent)
	resp, err = c.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		code := resp.StatusCode
		base.JoinErr(&err, func() error { return resp.Body.Close() })
		return nil, errors.Join(err, fmt.Errorf("%w: %d", ErrWebStatus, code))
	}
	return resp, nil
}

func (c *WebClient) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 20 * time.Second}
}

func (c *WebClient) env(name string) string {
	if c.Env != nil {
		return c.Env(name)
	}
	return os.Getenv(name)
}

func (c *WebClient) maxBytes() int64 {
	if c.MaxBytes > 0 {
		return c.MaxBytes
	}
	return 2 << 20
}

func (c *WebClient) trim(text string) string {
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
	defer base.JoinErr(&err, func() error { return body.Close() })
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
		return "", ErrWebNoResults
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
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(spacePattern.ReplaceAllString(line, " "))
		if line == "" {
			continue
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}
