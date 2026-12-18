package llm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/auth/anthropic"
	"github.com/sonroyaalmerol/endmin-cli/internal/auth/cloudflare"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const (
	defaultListingOKTTL   = 10 * time.Minute
	defaultListingErrTTL  = time.Minute
	defaultListingTimeout = 5 * time.Second

	listingWait        = 6 * time.Second
	listingMaxBody     = 1 << 20
	listingModelLimit  = 1000
	listingTimeoutText = "listing timed out"
	listingFailedText  = "request failed"
)

type ProviderListing struct {
	Provider string
	Models   []string
	Err      string
	Fetched  time.Time
}

type listingEntry struct {
	models  []string
	err     string
	fetched time.Time
	expires time.Time
}

type listingCall struct {
	done    chan struct{}
	models  []string
	err     string
	fetched time.Time
}

type ProviderLister struct {
	Now     func() time.Time
	OKTTL   time.Duration
	ErrTTL  time.Duration
	Timeout time.Duration

	mu       sync.Mutex
	cache    map[string]listingEntry
	inflight map[string]*listingCall
}

func NewProviderLister() *ProviderLister {
	return &ProviderLister{
		Now:      time.Now,
		OKTTL:    defaultListingOKTTL,
		ErrTTL:   defaultListingErrTTL,
		Timeout:  defaultListingTimeout,
		cache:    map[string]listingEntry{},
		inflight: map[string]*listingCall{},
	}
}

func (l *ProviderLister) Invalidate() {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.cache = map[string]listingEntry{}
	l.mu.Unlock()
}

func (l *ProviderLister) Models(ctx context.Context, doer Doer, cfg spec.ModelConfig, keys KeySource) []ProviderListing {
	if l == nil || ctx == nil {
		return nil
	}
	if doer == nil {
		doer = DefaultDoer()
	}
	if keys == nil {
		keys = KeyResolver{Providers: cfg.Providers}
	}
	providers := listingProviders(cfg)
	if len(providers) == 0 {
		return nil
	}
	type outcome struct {
		provider string
		listing  ProviderListing
	}
	var mu sync.Mutex
	outcomes := make([]outcome, 0, len(providers))
	var wg sync.WaitGroup
	for _, provider := range providers {
		wg.Go(func() {
			listing := l.list(ctx, doer, cfg, keys, provider)
			mu.Lock()
			outcomes = append(outcomes, outcome{provider: provider, listing: listing})
			mu.Unlock()
		})
	}
	done := make(chan struct{})
	var waiter sync.WaitGroup
	waiter.Go(func() {
		wg.Wait()
		close(done)
	})
	timer := time.NewTimer(listingWait)
	defer timer.Stop()
	timedOut := false
	select {
	case <-done:
	case <-timer.C:
		timedOut = true
	}
	mu.Lock()
	seen := make(map[string]bool, len(outcomes))
	listings := make([]ProviderListing, 0, len(providers))
	for _, item := range outcomes {
		seen[item.provider] = true
		if item.listing.Provider != "" {
			listings = append(listings, item.listing)
		}
	}
	mu.Unlock()
	if timedOut {
		for _, provider := range providers {
			if seen[provider] {
				continue
			}
			listings = append(listings, ProviderListing{Provider: provider, Err: listingTimeoutText})
		}
	}
	waiter.Wait()
	slices.SortFunc(listings, func(a, b ProviderListing) int {
		return strings.Compare(a.Provider, b.Provider)
	})
	return listings
}

func listingProviders(cfg spec.ModelConfig) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(cfg.Providers)+8)
	for name := range spec.BuiltinProviders() {
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	for name := range cfg.Providers {
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

func (l *ProviderLister) list(ctx context.Context, doer Doer, cfg spec.ModelConfig, keys KeySource, provider string) ProviderListing {
	provider = strings.TrimSpace(provider)
	if provider == "" || cfg.Excluded(provider) {
		return ProviderListing{}
	}
	providerConfig, ok := spec.LookupProvider(cfg.Providers, provider)
	base := strings.TrimSpace(providerConfig.BaseURL)
	if !ok || base == "" {
		return ProviderListing{}
	}
	key, err := keys.APIKey(ctx, provider)
	key = strings.TrimSpace(key)
	if err != nil || key == "" {
		return ProviderListing{}
	}
	cacheKey := listingCacheKey(provider, base, key)
	now := l.Now()
	l.mu.Lock()
	if entry, ok := l.cache[cacheKey]; ok && now.Before(entry.expires) {
		l.mu.Unlock()
		return ProviderListing{Provider: provider, Models: slices.Clone(entry.models), Err: entry.err, Fetched: entry.fetched}
	}
	if call, ok := l.inflight[cacheKey]; ok {
		l.mu.Unlock()
		select {
		case <-call.done:
		case <-ctx.Done():
		}
		l.mu.Lock()
		entry, ok := l.cache[cacheKey]
		l.mu.Unlock()
		if ok {
			return ProviderListing{Provider: provider, Models: slices.Clone(entry.models), Err: entry.err, Fetched: entry.fetched}
		}
		return ProviderListing{Provider: provider}
	}
	call := &listingCall{done: make(chan struct{})}
	l.inflight[cacheKey] = call
	l.mu.Unlock()
	auth := func(h http.Header) { h.Set("Authorization", "Bearer "+key) }
	if providerConfig.API == spec.DialectAnthropicMessages {
		if anthropic.IsOAuthToken(key) {
			auth = func(h http.Header) {
				anthropic.ApplyOAuthHeaders(h, key, anthropic.ClaudeCodeVersion(), false)
			}
		} else {
			auth = func(h http.Header) {
				h.Set("x-api-key", key)
				h.Set("anthropic-version", anthropicVersion)
			}
		}
	}
	models, errText := l.fetch(ctx, doer, base, auth)
	fetched := l.Now()
	entry := listingEntry{models: slices.Clone(models), err: errText, fetched: fetched}
	if errText == "" {
		entry.expires = fetched.Add(l.OKTTL)
	} else {
		entry.expires = fetched.Add(l.ErrTTL)
	}
	l.mu.Lock()
	l.cache[cacheKey] = entry
	call.models, call.err, call.fetched = models, errText, fetched
	delete(l.inflight, cacheKey)
	l.mu.Unlock()
	close(call.done)
	return ProviderListing{Provider: provider, Models: slices.Clone(models), Err: errText, Fetched: fetched}
}

func (l *ProviderLister) fetch(ctx context.Context, doer Doer, base string, key func(http.Header)) ([]string, string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), l.Timeout)
	defer cancel()
	target := strings.TrimRight(base, "/")
	if list, ok := cloudflare.ListURL(target); ok {
		models, status, err := fetchModelList(ctx, doer, list, key)
		switch {
		case err != nil:
			return nil, listingErrorText(err)
		case status < 200 || status > 299:
			return nil, httpStatusText(status)
		}
		return models, ""
	}
	models, status, err := fetchModelList(ctx, doer, target+"/models", key)
	switch {
	case err != nil:
		return nil, listingErrorText(err)
	case status >= 200 && status <= 299 && len(models) > 0:
		return models, ""
	}
	retry := status == http.StatusNotFound || status == http.StatusMethodNotAllowed || (status >= 200 && status <= 299)
	if !retry || !strings.HasSuffix(target, "/v1") {
		if status < 200 || status > 299 {
			return nil, httpStatusText(status)
		}
		return nil, ""
	}
	fallback := strings.TrimSuffix(target, "/v1") + "/api/tags"
	models, status, err = fetchModelList(ctx, doer, fallback, key)
	switch {
	case err != nil:
		return nil, listingErrorText(err)
	case status < 200 || status > 299:
		return nil, httpStatusText(status)
	}
	return models, ""
}

func fetchModelList(ctx context.Context, doer Doer, target string, auth func(http.Header)) (models []string, status int, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, 0, err
	}
	auth(req.Header)
	req.Header.Set("Accept", "application/json")
	resp, err := doer.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer base.JoinErr(&err, resp.Body.Close)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, resp.StatusCode, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, listingMaxBody))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return ParseModelIDs(body, listingModelLimit), resp.StatusCode, nil
}

func listingCacheKey(provider, base, key string) string {
	sum := sha256.Sum256([]byte(key))
	return provider + "|" + base + "|" + hex.EncodeToString(sum[:])[:16]
}

func httpStatusText(status int) string {
	return "HTTP " + strconv.Itoa(status)
}

func listingErrorText(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return listingTimeoutText
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return listingTimeoutText
	}
	return listingFailedText
}

func ParseModelIDs(body []byte, limit int) []string {
	if limit <= 0 {
		limit = listingModelLimit
	}
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		Models []struct {
			Name  string `json:"name"`
			Model string `json:"model"`
		} `json:"models"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return nil
	}
	for _, name := range cloudflare.TextModels(body) {
		payload.Data = append(payload.Data, struct {
			ID string `json:"id"`
		}{name})
	}
	seen := make(map[string]bool, len(payload.Data)+len(payload.Models))
	out := make([]string, 0, len(payload.Data)+len(payload.Models))
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	for _, item := range payload.Data {
		add(item.ID)
	}
	for _, item := range payload.Models {
		if strings.TrimSpace(item.Name) != "" {
			add(item.Name)
			continue
		}
		add(item.Model)
	}
	slices.Sort(out)
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}
