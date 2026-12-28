package requests

import (
	"context"
	"log/slog"
	"maps"
	"os"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/conversation"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/classifier"
	"github.com/sonroyaalmerol/endmin-cli/internal/secrets"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const CmdSecrets = "secrets"

const SecretsInChat = "Passwords, tokens and keys are never asked for in the chat, where every model reads them and the conversation keeps them. Ask for each with secret_request and write {{secret:NAME}} where it goes. Where you have no secret_request, hand the work that needs it to ops_task, whose technician asks for it that way."

func NewVault(operator secrets.Operator, agentDir string, log *slog.Logger, configured map[string]spec.Provider, source llm.SecretSource) *secrets.Keeper {
	keeper := secrets.NewKeeper(operator, agentDir, log)
	providers := spec.BuiltinProviders()
	maps.Copy(providers, configured)
	for name, provider := range providers {
		keyName := name + "_api_key"
		if provider.APIKeyEnv != "" {
			keeper.Protect(keyName, os.Getenv(provider.APIKeyEnv))
		}
		if source == nil {
			continue
		}
		if value, ok, err := source.Secret(settings.ProviderSecretName(name)); err == nil && ok {
			keeper.Protect(keyName, value)
		}
		listed, ok := source.(llm.AccountSource)
		if !ok {
			continue
		}
		accounts, err := listed.Accounts(name)
		if err != nil {
			continue
		}
		for _, account := range accounts {
			value, ok, err := source.Secret(settings.AccountSecretName(name, account))
			if err != nil || !ok {
				continue
			}
			keeper.Protect(keyName, value)
		}
	}
	return keeper
}

func ClassifySecrets(ctx context.Context, checker *classifier.ScopeChecker, cases []secrets.Case) ([]secrets.Ruling, error) {
	asked := make([]classifier.SecretCase, len(cases))
	for i, c := range cases {
		asked[i] = classifier.SecretCase{ID: c.ID, Kind: c.Kind, Source: c.Source, Looks: c.Looks, Context: c.Context}
	}
	answers, err := checker.Secrets(ctx, asked)
	if err != nil {
		return nil, err
	}
	rulings := make([]secrets.Ruling, len(answers))
	for i, a := range answers {
		rulings[i] = secrets.Ruling{ID: a.ID, Secret: a.Secret, Reason: a.Reason}
	}
	return rulings, nil
}

func AsksForSecrets(ctx context.Context, checker *classifier.ScopeChecker, text string) bool {
	found := conversation.SecretAsks(text)
	if len(found) == 0 {
		return false
	}
	struck, err := checker.NotSecretAsks(ctx, text, found)
	if err != nil {
		return true
	}
	for _, s := range struck {
		if !s {
			return true
		}
	}
	return false
}
