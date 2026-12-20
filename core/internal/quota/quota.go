package quota

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const ttl = time.Minute

type Report struct {
	Groups  []agent.QuotaGroup
	Fetched time.Time
}

type Quota struct {
	Model   string
	Group   string
	Kind    agent.PlanKind
	Buckets []agent.QuotaBucket
	Balance *agent.Balance
}

type ProviderQuota struct {
	Groups   []agent.QuotaGroup
	Fetched  time.Time
	Reported bool
}

type Cache struct {
	mu      sync.Mutex
	reports map[string]Report
}

type Registry interface {
	Resolve(model string) (agent.Backend, spec.ModelRef, error)
	Backend(provider string) (agent.Backend, bool)
}

func ForModels(ctx context.Context, models []string, fresh bool, registry Registry, account func(string) string, cache *Cache) ([]Quota, error) {
	out := make([]Quota, 0, len(models))
	var errs []error
	for _, model := range models {
		backend, ref, err := registry.Resolve(model)
		if err != nil {
			continue
		}
		source, ok := backend.(agent.QuotaSource)
		if !ok {
			continue
		}
		groups, err := groupsFor(ctx, backend.Name(), source, fresh, account, cache)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if group, ok := agent.QuotaFor(groups, ref.ID); ok {
			out = append(out, Quota{Model: model, Group: backend.Name() + "/" + group.Name, Kind: group.Kind, Buckets: group.Buckets, Balance: group.Balance})
		}
	}
	return out, errors.Join(errs...)
}

func ForProvider(ctx context.Context, provider, account string, fresh bool, registry Registry, resolveAccount func(string) string, cache *Cache) (ProviderQuota, error) {
	backend, ok := registry.Backend(provider)
	if !ok {
		return ProviderQuota{}, nil
	}
	source, ok := backend.(agent.QuotaSource)
	if !ok {
		return ProviderQuota{}, nil
	}
	if account == "" {
		account = resolveAccount(provider)
	}
	report, err := cache.Report(ctx, provider, account, source, fresh)
	return ProviderQuota{Groups: report.Groups, Fetched: report.Fetched, Reported: err != nil || len(report.Groups) > 0}, err
}

func groupsFor(ctx context.Context, provider string, source agent.QuotaSource, fresh bool, account func(string) string, cache *Cache) ([]agent.QuotaGroup, error) {
	report, err := cache.Report(ctx, provider, account(provider), source, fresh)
	return report.Groups, err
}

func (c *Cache) Report(ctx context.Context, provider, account string, source agent.QuotaSource, fresh bool) (Report, error) {
	key := provider + "/" + account
	if account == "" {
		key = provider + "/" + settings.DefaultAccount
	}
	c.mu.Lock()
	report, ok := c.reports[key]
	c.mu.Unlock()
	if ok && !fresh && time.Since(report.Fetched) < ttl {
		return report, nil
	}
	groups, err := source.Quota(llm.WithAccount(ctx, provider, account))
	if err != nil {
		return Report{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reports == nil {
		c.reports = map[string]Report{}
	}
	report = Report{Groups: groups, Fetched: time.Now()}
	c.reports[key] = report
	return report, nil
}

func Account(choice string, source llm.AccountSource, provider string) string {
	if source == nil {
		return choice
	}
	accounts, err := source.Accounts(provider)
	if err != nil || len(accounts) == 0 {
		return choice
	}
	if choice != "" && slices.Contains(accounts, choice) {
		return choice
	}
	return accounts[0]
}
