package core

import (
	"context"
	"os"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/classifier"
	"github.com/sonroyaalmerol/endmin-cli/internal/secrets"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// CmdSecrets is the slash command that shows what is hidden from the models
// and lets the user change it.
const CmdSecrets = "secrets"

// requestSecrets opens /secrets beside the queue loop, so it works during a
// turn. A second request while it is open is ignored.
func (h *Host) requestSecrets() {
	if !h.HasUI() {
		h.emitError(h.SessionID(), "/"+CmdSecrets+" needs someone to answer")
		return
	}
	if !h.reviewing.CompareAndSwap(false, true) {
		return
	}
	if !h.spawn(func() {
		defer h.reviewing.Store(false)
		h.vault.Review(askUser(h.driverCtx))
	}) {
		h.reviewing.Store(false)
	}
}

// operator is the user of a session as its secrets.Keeper sees them.
type operator struct{ *Host }

// Select asks about what may be a secret, which no model may see.
func (o operator) Select(ctx context.Context, title string, options []string) (string, bool) {
	return o.Host.Select(context.WithValue(ctx, aboutSecret{}, true), title, options)
}

func (o operator) AskSecret(ctx context.Context, title string) (string, bool) {
	answer, ok := o.requestUI(ctx, "secret", func(id string) uiRequest {
		return uiRequest{RequestID: id, Kind: "secret", Title: title}
	})
	return answer.value, ok && answer.ok
}

// ClassifySecrets has the classifier model rule out flagged strings that are
// plainly no secret. It sees what is around them, never the strings.
func (o operator) ClassifySecrets(ctx context.Context, cases []secrets.Case) ([]secrets.Ruling, error) {
	asked := make([]classifier.SecretCase, len(cases))
	for i, c := range cases {
		asked[i] = classifier.SecretCase{ID: c.ID, Kind: c.Kind, Source: c.Source, Looks: c.Looks, Context: c.Context}
	}
	answers, err := classifier.NewScopeChecker(o.opts.Models, o.Host).Secrets(ctx, asked)
	if err != nil {
		return nil, err
	}
	rulings := make([]secrets.Ruling, len(answers))
	for i, a := range answers {
		rulings[i] = secrets.Ruling{ID: a.ID, Secret: a.Secret, Reason: a.Reason}
	}
	return rulings, nil
}

func (o operator) Go(fn func(ctx context.Context)) bool {
	return o.spawn(func() { fn(o.driverCtx) })
}

// newVault is the session's keeper, which already knows the keys the harness
// itself logs in to providers with.
func newVault(h *Host) *secrets.Keeper {
	keeper := secrets.NewKeeper(operator{h}, h.opts.AgentDir, h.log)
	providers := spec.BuiltinProviders()
	for name, provider := range h.models().Providers {
		providers[name] = provider
	}
	for name, provider := range providers {
		keyName := name + "_api_key"
		if provider.APIKeyEnv != "" {
			keeper.Protect(keyName, os.Getenv(provider.APIKeyEnv))
		}
		if h.opts.Secrets == nil {
			continue
		}
		if value, ok, err := h.opts.Secrets.Secret(settings.ProviderSecretName(name)); err == nil && ok {
			keeper.Protect(keyName, value)
		}
		source, ok := h.opts.Secrets.(llm.AccountSource)
		if !ok {
			continue
		}
		accounts, err := source.Accounts(name)
		if err != nil {
			continue
		}
		for _, account := range accounts {
			value, ok, err := h.opts.Secrets.Secret(settings.AccountSecretName(name, account))
			if err != nil || !ok {
				continue
			}
			keeper.Protect(keyName, value)
		}
	}
	return keeper
}
