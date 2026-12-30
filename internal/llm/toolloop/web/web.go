// Package web searches the web and fetches pages for a model.
package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/JohannesKaufmann/html-to-markdown/v2/converter"
	htmlbase "github.com/JohannesKaufmann/html-to-markdown/v2/plugin/base"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/commonmark"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/table"
	"github.com/PuerkitoBio/goquery"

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
)

var (
	webSearchDescription = prompt.New("toolloop/web_search", `Search the web and return numbered titles, URLs and snippets. Uses Brave when {{.BraveKeyEnv}} is set, otherwise keyless DuckDuckGo HTML.`, "BraveKeyEnv")
	webFetchDescription  = prompt.New("toolloop/fetch_content", `Fetch an http or https URL and return it as text. HTML comes back as Markdown, with its links.`)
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
		if text, err = readable(ctx, body, resp.Request.URL); err != nil {
			return "", err
		}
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
		results = append(results, searchResult{Title: plainText(item.Title), URL: item.URL, Snippet: plainText(item.Description)})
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
	results, err := parseDDG(body)
	if err != nil {
		return "", err
	}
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

func parseDDG(data []byte) ([]searchResult, error) {
	page, err := goquery.NewDocumentFromReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	var results []searchResult
	page.Find("a.result__a[href]").Each(func(_ int, link *goquery.Selection) {
		results = append(results, searchResult{
			Title:   words(link),
			URL:     decodeDDG(link.AttrOr("href", "")),
			Snippet: words(link.Closest(".result").Find(".result__snippet").First()),
		})
	})
	return results, nil
}

func decodeDDG(href string) string {
	raw := strings.TrimSpace(href)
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

func words(s *goquery.Selection) string {
	return strings.Join(strings.Fields(s.Text()), " ")
}

// plainText is text without the markup a search engine puts in it.
func plainText(text string) string {
	fragment, err := goquery.NewDocumentFromReader(strings.NewReader(text))
	if err != nil {
		return text
	}
	return words(fragment.Selection)
}

var markdown = converter.NewConverter(converter.WithPlugins(htmlbase.NewBasePlugin(), commonmark.NewCommonmarkPlugin(), table.NewTablePlugin()))

// readable is a page as Markdown, with its links made absolute.
func readable(ctx context.Context, body []byte, address *url.URL) (string, error) {
	page, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	title := words(page.Find("head title").First())
	// An inlined picture is a wall of base64 to a model.
	page.Find(`svg, img[src^="data:"]`).Remove()
	text, err := markdown.ConvertNode(page.Nodes[0], converter.WithContext(ctx), converter.WithDomain(address.String()))
	if err != nil {
		return "", err
	}
	if title == "" {
		return string(text), nil
	}
	return title + "\n\n" + string(text), nil
}
