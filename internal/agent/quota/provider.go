// Package quota reads subscription limits, balances and allowances from providers.
package quota

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/auth/cloudflare"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
)

// quotaResponseLimit caps a quota response.
const quotaResponseLimit = 1 << 20

// quotaCall is what a provider's quota reader needs.
type quotaCall struct {
	doer llm.Doer
	base *url.URL
	key  string
	name string
}

// planQuota is a provider that reports what an account has left over HTTP.
type planQuota struct {
	matches func(base *url.URL) bool
	// wants narrows matches by the key, when the address is shared.
	wants func(key string) bool
	read  func(ctx context.Context, call quotaCall) (QuotaGroup, error)
}

var planQuotas = []planQuota{
	{matches: hostIs("ollama.com"), read: ollamaQuota},
	{
		matches: func(base *url.URL) bool {
			return base.Hostname() == "opencode.ai" && strings.Contains(base.Path+"/", "/go/")
		},
		read: openCodeGoQuota,
	},
	{
		// Claude subscriptions sign in with OAuth; an API key pays per token
		// and has no plan to report.
		matches: hostIs("api.anthropic.com"),
		wants:   func(key string) bool { return strings.HasPrefix(key, "sk-ant-oat") },
		read:    claudeQuota,
	},
	{
		matches: func(base *url.URL) bool {
			host := base.Hostname()
			return (host == "api.z.ai" || host == "open.bigmodel.cn") && strings.Contains(base.Path, "/coding/")
		},
		read: zaiQuota,
	},
	{matches: hostIs("api.deepseek.com"), read: deepSeekQuota},
	{matches: hostIs("openrouter.ai"), read: openRouterQuota},
	{matches: hostIs("api.moonshot.ai", "api.moonshot.cn"), read: moonshotQuota},
	{matches: func(base *url.URL) bool { return cloudflare.AccountOf(base.String()) != "" }, read: cloudflareQuota},
}

func hostIs(hosts ...string) func(*url.URL) bool {
	return func(base *url.URL) bool { return slices.Contains(hosts, base.Hostname()) }
}

type Provider struct {
	base *url.URL
	plan planQuota
}

func Lookup(base string) (Provider, bool) {
	parsed, err := url.Parse(base)
	if err == nil {
		for _, plan := range planQuotas {
			if plan.matches(parsed) {
				return Provider{parsed, plan}, true
			}
		}
	}
	return Provider{}, false
}
func (p Provider) Read(ctx context.Context, doer llm.Doer, name, key string) ([]QuotaGroup, error) {
	plan := p.plan
	if plan.wants != nil && !plan.wants(key) {
		return nil, nil
	}
	group, err := plan.read(ctx, quotaCall{doer: doer, base: p.base, key: key, name: name})
	if err != nil {
		return nil, fmt.Errorf("backend: %s: quota: %w", name, err)
	}
	group.Name = name
	return []QuotaGroup{group}, nil
}

func (c quotaCall) url(path string) string {
	return (&url.URL{Scheme: c.base.Scheme, Host: c.base.Host, Path: path}).String()
}

// getJSON sends a request and decodes the answer into out.
func (c quotaCall) getJSON(ctx context.Context, method, endpoint string, body []byte, header http.Header, out any) error {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return err
	}
	req.Header = header
	if req.Header == nil {
		req.Header = http.Header{"Authorization": {"Bearer " + c.key}}
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.doer.Do(req)
	if err != nil {
		return err
	}
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, quotaResponseLimit))
	if err := errors.Join(readErr, resp.Body.Close()); err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return errors.New(resp.Status)
	}
	return json.Unmarshal(data, out)
}
