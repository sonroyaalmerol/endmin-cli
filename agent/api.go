package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/failover"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelsdev"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// apiRuntimeKey is the runtime key shared by every HTTP API provider. One
// endmin-api process speaks every provider, so switching between zai and
// openai is a model change, not a runtime change.
const apiRuntimeKey = "api"

// apiRuntimePath is the pseudo path recorded on an API runtime spec. No process
// is spawned for it; the starter serves in-process.
const apiRuntimePath = "endmin-api"

// apiProviderName labels the API runtime in user-facing text.
const apiProviderName = "API"

var (
	// sharedLister caches live provider listings for every api backend in the
	// process. The lister owns its own TTL (10m for successes, 1m for errors) and
	// request timeout, so sharing it keeps repeated catalog calls cheap.
	sharedListerOnce sync.Once
	sharedLister     *llm.ProviderLister
)

// providerLister returns the process-wide live listing cache.
func providerLister() *llm.ProviderLister {
	sharedListerOnce.Do(func() { sharedLister = llm.NewProviderLister() })
	return sharedLister
}

// apiBackend is an HTTP model API provider. Unlike agy or acp it needs no
// subprocess: a session is an in-process apiagent starter that turns ACP
// prompts into llm.Client completions, and an unattended worker turn is a
// single completion.
type apiBackend struct {
	name     string
	provider spec.Provider
	cfg      spec.ModelConfig
	policy   BackendPolicy
	agentDir string
	secrets  llm.SecretSource
	doer     llm.Doer
	// catalogFunc, when set, replaces built-in model discovery. It receives the
	// provider name and its merged provider definition so callers can inject a
	// catalog without this package importing one.
	catalogFunc func(context.Context, string, spec.Provider) ([]spec.Model, error)
}

// apiBackend is a Backend; the assertion keeps the interface contract checked at
// build time.
var _ Backend = (*apiBackend)(nil)

// newAPIBackend builds the backend for one API provider. doer and catalogFunc
// may be nil, in which case the default HTTP client and the live provider
// listing are used.
func newAPIBackend(
	name string,
	provider spec.Provider,
	cfg spec.ModelConfig,
	policy BackendPolicy,
	agentDir string,
	secrets llm.SecretSource,
	doer llm.Doer,
	catalogFunc func(context.Context, string, spec.Provider) ([]spec.Model, error),
) *apiBackend {
	return &apiBackend{
		name:        name,
		provider:    provider,
		cfg:         cfg,
		policy:      policy,
		agentDir:    agentDir,
		secrets:     secrets,
		doer:        doer,
		catalogFunc: catalogFunc,
	}
}

// Name is the provider name, also the first half of every model key it serves.
func (b *apiBackend) Name() string { return b.name }

// Kind is always KindAPI: this backend speaks the HTTP model API directly.
func (b *apiBackend) Kind() BackendKind { return KindAPI }

// RuntimeKey is the single shared API runtime key.
func (b *apiBackend) RuntimeKey() string { return apiRuntimeKey }

// WireModel converts a model id into the provider/model form the API transport
// expects, which is also the canonical model key.
func (b *apiBackend) WireModel(id string) string { return b.name + "/" + id }

// wireKey renders id as this provider's canonical key. It accepts both a bare id
// and an already-qualified key so callers never need to know the difference. A
// key naming another provider is an error, because a backend only serves its own
// models.
func (b *apiBackend) wireKey(id string) (string, error) {
	trimmed := strings.TrimSpace(id)
	switch {
	case trimmed == "":
		return "", nil
	case strings.HasPrefix(trimmed, b.name+"/"):
		return trimmed, nil
	case strings.Contains(trimmed, "/"):
		return "", fmt.Errorf("backend: %s cannot run the model %q", b.name, trimmed)
	}
	return b.WireModel(trimmed), nil
}

// allowed applies the run policy and the config exclusion list. It is the one
// gate every method consults, so a disabled or excluded provider cannot list,
// run, prepare a runtime or execute a worker.
func (b *apiBackend) allowed() (bool, string) {
	if ok, why := b.policy.IsAllowed(b.name, KindAPI); !ok {
		return false, why
	}
	if b.cfg.Excluded(b.name) {
		return false, "provider " + b.name + " is excluded"
	}
	return true, ""
}

// keys builds the API key resolver for this backend. A non-empty agentDir
// argument wins over the directory the backend was built with, so a run can
// point at its own key files, and a non-nil secrets source wins over the one the
// backend was built with.
func (b *apiBackend) keys(cfg spec.ModelConfig, agentDir string, secrets llm.SecretSource) llm.KeyResolver {
	dir := strings.TrimSpace(agentDir)
	if dir == "" {
		dir = b.agentDir
	}
	if secrets == nil {
		secrets = b.secrets
	}
	return llm.KeyResolver{Providers: cfg.Providers, AgentDir: dir, Secrets: secrets}
}

// httpClient picks the injected doer first, then the run's doer, then the
// default client, so tests and callers can substitute transport.
func (b *apiBackend) httpClient(doer llm.Doer) llm.Doer {
	if b.doer != nil {
		return b.doer
	}
	if doer != nil {
		return doer
	}
	return llm.DefaultDoer()
}

// baseURL is the effective base URL for this provider, preferring the definition
// the backend was built with and falling back to the live config merge.
func (b *apiBackend) baseURL() string {
	if base := strings.TrimSpace(b.provider.BaseURL); base != "" {
		return base
	}
	if merged, ok := spec.LookupProvider(b.cfg.Providers, b.name); ok {
		return strings.TrimSpace(merged.BaseURL)
	}
	return ""
}

// Models lists this provider's models. A catalog function wins, then the models
// declared on the provider, then the live provider listing, which falls back to
// whatever the config declares when the network cannot answer.
func (b *apiBackend) Models(ctx context.Context) ([]spec.Model, error) {
	if ok, _ := b.allowed(); !ok {
		return nil, nil
	}
	if b.catalogFunc != nil {
		models, err := b.catalogFunc(ctx, b.name, b.provider)
		if err != nil {
			return nil, err
		}
		return b.stamp(models), nil
	}
	if models := b.stamp(declaredModels(b.provider.Models)); len(models) > 0 {
		return models, nil
	}
	if models := b.liveModels(ctx); len(models) > 0 {
		return models, nil
	}
	return b.stamp(declaredModels(b.configuredModelIDs())), nil
}

// liveModels asks the shared provider lister for this provider's models. Listing
// every provider at once keeps one cache and one request per provider; the
// result is filtered down to this backend. A provider with neither a base URL
// nor an API key is skipped without touching the network.
func (b *apiBackend) liveModels(ctx context.Context) []spec.Model {
	if b.baseURL() == "" {
		return nil
	}
	keys := b.keys(b.cfg, b.agentDir, nil)
	if _, err := keys.APIKey(ctx, b.name); err != nil {
		return nil
	}
	for _, listing := range providerLister().Models(ctx, b.httpClient(nil), b.cfg, keys) {
		if listing.Provider != b.name || listing.Err != "" {
			continue
		}
		return b.stamp(declaredModels(listing.Models))
	}
	return nil
}

// configuredModelIDs returns the model ids declared for this provider in the
// config that the backend was built from.
func (b *apiBackend) configuredModelIDs() []string {
	if provider, ok := b.cfg.Providers[b.name]; ok {
		return provider.Models
	}
	return nil
}

// declaredModels turns bare model ids into model records, dropping blanks,
// patterns and duplicates while preserving order.
func declaredModels(ids []string) []spec.Model {
	out := make([]spec.Model, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" || spec.IsPattern(trimmed) || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, spec.Model{ID: trimmed})
	}
	return out
}

// stamp makes every model record belong to this provider, naming it when the
// source left the name empty.
func (b *apiBackend) stamp(models []spec.Model) []spec.Model {
	out := make([]spec.Model, 0, len(models))
	seen := make(map[string]bool, len(models))
	for _, model := range models {
		id := strings.TrimSpace(model.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		model.Provider = b.name
		model.ID = id
		if strings.TrimSpace(model.Name) == "" {
			model.Name = id
		}
		if strings.TrimSpace(model.ProviderName) == "" {
			model.ProviderName = failover.ProviderLabel(b.name)
		}
		out = append(out, model)
	}
	return out
}

// Runnable reports whether a model of this provider can run right now: the
// provider must be allowed, must declare a base URL and must have a usable key.
func (b *apiBackend) Runnable(ctx context.Context, modelID string) (bool, string) {
	if ok, why := b.allowed(); !ok {
		return false, why
	}
	if spec.IsPattern(modelID) {
		return false, "model " + modelID + " is a pattern, not a model"
	}
	if b.baseURL() == "" {
		return false, fmt.Sprintf("no base URL (Settings → Providers → %s)", failover.ProviderLabel(b.name))
	}
	if _, err := b.keys(b.cfg, b.agentDir, nil).APIKey(ctx, b.name); err != nil {
		if errors.Is(err, llm.ErrNoKey) {
			return false, fmt.Sprintf("no API key (Settings → Providers → %s)", failover.ProviderLabel(b.name))
		}
		return false, fmt.Sprintf("API key unavailable (Settings → Providers → %s): %v", failover.ProviderLabel(b.name), err)
	}
	return true, ""
}

// PrepareRuntime describes the in-process endmin-api starter. The starter is
// shared by every API model, so its model list is the union of all allowed API
// models in the config; the run selects one after the runtime starts.
func (b *apiBackend) PrepareRuntime(ctx context.Context, env RuntimeEnv) (RuntimeSpec, error) {
	if ok, why := b.allowed(); !ok {
		return RuntimeSpec{}, fmt.Errorf("backend: %s: %s", b.name, why)
	}
	cfg := b.cfg
	if env.ModelConfig != nil {
		live, err := env.ModelConfig()
		if err != nil {
			return RuntimeSpec{}, fmt.Errorf("backend: %s: read the model config: %w", b.name, err)
		}
		cfg = live
	}
	models := b.apiModels(cfg)
	keys := b.keys(cfg, env.AgentDir, env.Secrets)
	client := llm.NewClient(cfg, keys, b.httpClient(env.Doer), nil)
	client.Metrics = env.Metrics
	options := APIOptions{
		// The runtime this agent runs in gates its prompts, and the bridge its
		// tool results.
		Client:  client,
		Models:  models,
		Default: b.defaultModel(models),
		Logger:  env.Logger,
		ContextWindow: func(model string) int {
			if size := cfg.ContextWindowFor(model); size > 0 {
				return size
			}
			m, _ := modelsdev.Default().Key(model)
			return m.Context
		},
		CacheRetention: cfg.CacheRetentionFor,
		CacheTTL:       cfg.CacheTTLFor,
		AssumeCache:    cfg.AssumesPromptCache,
		CacheLearner:   CacheLearnerFor(b.agentDir),
		Metrics:        env.Metrics,
		RunID:          env.RunID,
	}
	if source, ok := keys.Secrets.(llm.AccountSource); ok {
		client.Accounts = source
		options.Accounts = source
	}
	starter := APIStarter(options)
	return RuntimeSpec{
		Key:          apiRuntimeKey,
		Path:         apiRuntimePath,
		Starter:      starter,
		ProviderName: apiProviderName,
	}, nil
}

// apiModels is the sorted union of every allowed API provider's models, written
// as canonical provider/model keys. Providers of another kind, excluded
// providers and patterns are skipped so the starter never advertises a model
// this run may not use.
func (b *apiBackend) apiModels(cfg spec.ModelConfig) []string {
	names := make([]string, 0, len(cfg.Providers)+1)
	for name := range cfg.Providers {
		names = append(names, name)
	}
	if _, ok := cfg.Providers[b.name]; !ok {
		names = append(names, b.name)
	}
	slices.Sort(names)
	seen := make(map[string]bool, len(names))
	var out []string
	for _, name := range names {
		provider, ok := spec.LookupProvider(cfg.Providers, name)
		if name == b.name {
			provider, ok = b.provider, true
		}
		if !ok || provider.TransportKind() != spec.ProviderKindAPI {
			continue
		}
		if ok, _ := b.policy.IsAllowed(name, KindAPI); !ok {
			continue
		}
		if cfg.Excluded(name) {
			continue
		}
		for _, id := range provider.Models {
			key := name + "/" + strings.TrimSpace(id)
			if strings.TrimSpace(id) == "" || spec.IsPattern(key) || seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, key)
		}
	}
	return out
}

// defaultModel picks the model a fresh API runtime starts on: the first model of
// this backend's provider when it has one, otherwise the first model overall.
func (b *apiBackend) defaultModel(models []string) string {
	prefix := b.name + "/"
	for _, key := range models {
		if strings.HasPrefix(key, prefix) {
			return key
		}
	}
	if len(models) > 0 {
		return models[0]
	}
	return ""
}

// ExecuteWorker runs one unattended worker turn as a single completion on the
// model. It needs no subprocess, so it honours the request timeout directly.
func (b *apiBackend) ExecuteWorker(ctx context.Context, req WorkerRequest) (WorkerResult, error) {
	if ok, why := b.allowed(); !ok {
		return WorkerResult{}, fmt.Errorf("backend: %s: %s", b.name, why)
	}
	if ctx == nil {
		return WorkerResult{}, fmt.Errorf("backend: %s: nil context", b.name)
	}
	key, err := b.wireKey(req.Model)
	if err != nil {
		return WorkerResult{}, err
	}
	if key == "" {
		return WorkerResult{}, fmt.Errorf("backend: %s: no model", b.name)
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return WorkerResult{}, fmt.Errorf("backend: %s: the worker prompt is empty", b.name)
	}
	if req.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, req.Timeout)
		defer cancel()
	}
	keys := b.keys(b.cfg, b.agentDir, nil)
	source, _ := keys.Secrets.(llm.AccountSource)
	client := llm.NewClient(b.cfg, keys, b.httpClient(nil), req.Gate)
	client.Accounts = source
	request := llm.ChatRequest{
		Provider:  b.name,
		Model:     strings.TrimPrefix(key, b.name+"/"),
		Messages:  []llm.Message{{Role: "user", Content: prompt}},
		MaxTokens: b.cfg.MaxTokensFor(key),
	}
	var response llm.ChatResponse
	err = failover.WalkAccounts(ctx, failover.AccountWalkOptions{
		Provider: b.name,
		Model:    key,
		Source:   source,
		Try: func(attemptCtx context.Context, _ string) error {
			var completeErr error
			response, completeErr = client.Complete(attemptCtx, request)
			return completeErr
		},
	})
	if err != nil {
		return WorkerResult{Model: key}, err
	}
	return WorkerResult{Model: key, Text: response.Content}, nil
}

// quotaResponseLimit caps a plan quota response.
const quotaResponseLimit = 1 << 20

// planQuota is a provider plan that reports its quota over HTTP.
type planQuota struct {
	// matches reports whether a provider base URL belongs to the plan.
	matches func(base *url.URL) bool
	// path is the quota endpoint on the base URL's host.
	path string
	// parse turns the response into the plan's buckets.
	parse func(data []byte) ([]QuotaBucket, error)
}

var planQuotas = []planQuota{
	{
		// Ollama Cloud reports what is left of its session and weekly limits.
		matches: func(base *url.URL) bool { return base.Hostname() == "ollama.com" },
		path:    "/api/balance",
		parse: func(data []byte) ([]QuotaBucket, error) {
			var balance struct {
				Included map[string]struct {
					RemainingPercent float64   `json:"remaining_percent"`
					ResetsAt         time.Time `json:"resets_at"`
				} `json:"included"`
			}
			if err := json.Unmarshal(data, &balance); err != nil {
				return nil, err
			}
			var buckets []QuotaBucket
			for _, window := range []string{"session", "weekly"} {
				if bucket, ok := balance.Included[window]; ok {
					buckets = append(buckets, QuotaBucket{Window: window, Remaining: bucket.RemainingPercent / 100, Reset: bucket.ResetsAt})
				}
			}
			return buckets, nil
		},
	},
	{
		// OpenCode Go reports the share used of its rolling five-hour, weekly
		// and monthly limits.
		matches: func(base *url.URL) bool {
			return base.Hostname() == "opencode.ai" && strings.Contains(base.Path+"/", "/go/")
		},
		path: "/zen/go/v1/usage",
		parse: func(data []byte) ([]QuotaBucket, error) {
			var report struct {
				Usage map[string]*struct {
					Percent  float64   `json:"percent"`
					ResetsAt time.Time `json:"resetsAt"`
				} `json:"usage"`
			}
			if err := json.Unmarshal(data, &report); err != nil {
				return nil, err
			}
			var buckets []QuotaBucket
			for _, window := range [][2]string{{"rolling", "5h"}, {"weekly", "weekly"}, {"monthly", "monthly"}} {
				if bucket := report.Usage[window[0]]; bucket != nil {
					buckets = append(buckets, QuotaBucket{Window: window[1], Remaining: 1 - bucket.Percent/100, Reset: bucket.ResetsAt})
				}
			}
			if len(buckets) == 0 {
				return nil, errors.New("no usage windows in the response")
			}
			return buckets, nil
		},
	},
}

var _ QuotaSource = (*apiBackend)(nil)

// Quota reports plan quota for providers that publish it, such as Ollama
// Cloud and OpenCode Go; any other provider reports none.
func (b *apiBackend) Quota(ctx context.Context) ([]QuotaGroup, error) {
	base, err := url.Parse(b.baseURL())
	if err != nil {
		return nil, nil
	}
	index := slices.IndexFunc(planQuotas, func(plan planQuota) bool { return plan.matches(base) })
	if index < 0 {
		return nil, nil
	}
	plan := planQuotas[index]
	key, err := b.keys(b.cfg, b.agentDir, nil).APIKey(ctx, b.name)
	if err != nil {
		return nil, err
	}
	endpoint := url.URL{Scheme: base.Scheme, Host: base.Host, Path: plan.path}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := b.httpClient(nil).Do(req)
	if err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, quotaResponseLimit))
	if err := errors.Join(readErr, resp.Body.Close()); err != nil {
		return nil, fmt.Errorf("backend: %s: quota: %w", b.name, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("backend: %s: quota: %s", b.name, resp.Status)
	}
	buckets, err := plan.parse(data)
	if err != nil {
		return nil, fmt.Errorf("backend: %s: quota: %w", b.name, err)
	}
	if len(buckets) == 0 {
		return nil, nil
	}
	return []QuotaGroup{{Name: b.name, Buckets: buckets}}, nil
}
