package agent

import (
	"cmp"
	"context"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/agent/internal/quota"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
)

type (
	PlanKind    = quota.PlanKind
	QuotaGroup  = quota.QuotaGroup
	QuotaBucket = quota.QuotaBucket
	Balance     = quota.Balance
)

const (
	PlanSubscription = quota.PlanSubscription
	PlanBalance      = quota.PlanBalance
	PlanAllowance    = quota.PlanAllowance
)

// QuotaSource is a backend that can report account quota.
type QuotaSource interface {
	Quota(ctx context.Context) ([]QuotaGroup, error)
}

var _ QuotaSource = (*apiBackend)(nil)

// Quota reports what the account has left with providers that say: the
// limits of a subscription, the credit of a balance. Any other provider
// reports none.
func (b *apiBackend) Quota(ctx context.Context) ([]QuotaGroup, error) {
	base, key, err := b.quotaCredential(ctx)
	if err != nil {
		if _, ok := quota.Lookup(b.baseURL()); !ok {
			return nil, nil
		}
		return nil, err
	}
	provider, ok := quota.Lookup(base)
	if !ok {
		return nil, nil
	}

	if key, err = b.quotaKey(ctx, key); err != nil {
		return nil, err
	}
	return provider.Read(ctx, b.httpClient(nil), b.name, key)
}

// quotaCredential is the account's address and key; with no account store
// the key is looked up only once a plan is known to need it.
func (b *apiBackend) quotaCredential(ctx context.Context) (string, string, error) {
	source, ok := b.secrets.(llm.AccountSource)
	if !ok {
		return b.baseURL(), "", nil
	}
	cred, err := source.Credential(ctx, b.name, llm.AccountFor(ctx, b.name))
	if err != nil {
		return "", "", err
	}
	return cmp.Or(strings.TrimSpace(cred.BaseURL), b.baseURL()), strings.TrimSpace(cred.Key), nil
}

func (b *apiBackend) quotaKey(ctx context.Context, key string) (string, error) {
	if key != "" {
		return key, nil
	}
	return b.keys(b.cfg, b.agentDir, nil).APIKey(ctx, b.name)
}
