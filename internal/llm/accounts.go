package llm

import "context"

type Credential struct {
	Key     string
	Account string
	BaseURL string
}

type AccountSource interface {
	KeySource
	Accounts(provider string) ([]string, error)
	Credential(ctx context.Context, provider, account string) (Credential, error)
}

type accountPinKey struct{}

type accountChooserKey struct{}

func WithAccount(ctx context.Context, provider, account string) context.Context {
	pins := make(map[string]string)
	if existing, ok := ctx.Value(accountPinKey{}).(map[string]string); ok {
		for name, value := range existing {
			pins[name] = value
		}
	}
	pins[provider] = account
	return context.WithValue(ctx, accountPinKey{}, pins)
}

func WithAccounts(ctx context.Context, choose func(provider string) string) context.Context {
	return context.WithValue(ctx, accountChooserKey{}, choose)
}

func PinnedAccount(ctx context.Context, provider string) (string, bool) {
	if ctx == nil {
		return "", false
	}
	pins, ok := ctx.Value(accountPinKey{}).(map[string]string)
	if !ok {
		return "", false
	}
	account, ok := pins[provider]
	return account, ok
}

func AccountFor(ctx context.Context, provider string) string {
	if account, ok := PinnedAccount(ctx, provider); ok {
		return account
	}
	if ctx == nil {
		return ""
	}
	if choose, ok := ctx.Value(accountChooserKey{}).(func(provider string) string); ok && choose != nil {
		return choose(provider)
	}
	return ""
}
