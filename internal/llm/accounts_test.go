package llm_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

type accountSource struct {
	accounts []string
	creds    map[string]llm.Credential
	err      error
}

func (s accountSource) Secret(string) (string, bool, error) {
	return "", false, nil
}

func (s accountSource) APIKey(context.Context, string) (string, error) {
	return "", llm.ErrNoKey
}

func (s accountSource) Accounts(string) ([]string, error) {
	return s.accounts, s.err
}

func (s accountSource) Credential(_ context.Context, provider, account string) (llm.Credential, error) {
	if account == "" {
		account = "default"
	}
	cred, ok := s.creds[account]
	if !ok {
		return llm.Credential{}, fmt.Errorf("%w: %s/%s", llm.ErrNoKey, provider, account)
	}
	return cred, nil
}

func TestAccountForDefaultsToEmpty(t *testing.T) {
	if got := llm.AccountFor(context.Background(), "test"); got != "" {
		t.Fatalf("AccountFor = %q, want empty", got)
	}
	if got := llm.AccountFor(nil, "test"); got != "" {
		t.Fatalf("AccountFor(nil) = %q, want empty", got)
	}
}

func TestAccountForUsesTheContextChooser(t *testing.T) {
	ctx := llm.WithAccounts(context.Background(), func(provider string) string {
		if provider == "test" {
			return "chosen"
		}
		return ""
	})
	must.Equal(t, llm.AccountFor(ctx, "test"), "chosen")
	if got := llm.AccountFor(ctx, "other"); got != "" {
		t.Fatalf("AccountFor(other) = %q, want empty", got)
	}
}

func TestAccountForPrefersAPinOverTheChooser(t *testing.T) {
	ctx := llm.WithAccounts(context.Background(), func(string) string { return "chosen" })
	pinned := llm.WithAccount(ctx, "test", "pinned")
	must.Equal(t, llm.AccountFor(pinned, "test"), "pinned")
}

func TestNestedAccountContextsDoNotMutateTheOuterOne(t *testing.T) {
	ctx := llm.WithAccounts(context.Background(), func(string) string { return "outer" })
	pinned := llm.WithAccount(ctx, "test", "one")
	repinned := llm.WithAccount(pinned, "test", "two")
	rechosen := llm.WithAccounts(pinned, func(string) string { return "inner" })
	both := llm.WithAccount(llm.WithAccount(ctx, "first", "a"), "second", "b")
	must.Equal(t, llm.AccountFor(ctx, "test"), "outer")
	must.Equal(t, llm.AccountFor(pinned, "test"), "one")
	must.Equal(t, llm.AccountFor(repinned, "test"), "two")
	must.Equal(t, llm.AccountFor(rechosen, "test"), "one")
	must.Equal(t, llm.AccountFor(both, "first"), "a")
	must.Equal(t, llm.AccountFor(both, "second"), "b")
}

func TestClientSendsThePinnedAccountsKey(t *testing.T) {
	srv, hts := newServer(t)
	client := &llm.Client{
		Providers: map[string]spec.Provider{"test": {BaseURL: hts.URL}},
		Accounts: accountSource{
			accounts: []string{"default", "work"},
			creds: map[string]llm.Credential{
				"default": {Key: "default-key"},
				"work":    {Key: "  work-key\n", Account: "work"},
			},
		},
	}
	ctx := llm.WithAccount(context.Background(), "test", "work")
	if _, err := client.Complete(ctx, llm.ChatRequest{Provider: "test", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	must.Equal(t, srv.count(), 1)
	if got := srv.call(0).Auth; got != "Bearer work-key" {
		t.Fatalf("Authorization = %q, want the pinned account key", got)
	}
}

func TestClientUsesTheDefaultAccountWhenUnpinned(t *testing.T) {
	srv, hts := newServer(t)
	client := &llm.Client{
		Providers: map[string]spec.Provider{"test": {BaseURL: hts.URL}},
		Accounts: accountSource{
			accounts: []string{"default", "work"},
			creds: map[string]llm.Credential{
				"default": {Key: "default-key"},
				"work":    {Key: "work-key", Account: "work"},
			},
		},
	}
	if _, err := client.Complete(context.Background(), llm.ChatRequest{Provider: "test", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	if got := srv.call(0).Auth; got != "Bearer default-key" {
		t.Fatalf("Authorization = %q, want the default account key", got)
	}
}

func TestClientUsesTheAccountsBaseURL(t *testing.T) {
	providerSrv, providerHts := newServer(t)
	accountSrv, accountHts := newServer(t)
	client := &llm.Client{
		Providers: map[string]spec.Provider{"test": {BaseURL: providerHts.URL}},
		Accounts: accountSource{
			accounts: []string{"default"},
			creds: map[string]llm.Credential{
				"default": {Key: "key", BaseURL: accountHts.URL + "/v1"},
			},
		},
	}
	if _, err := client.Complete(context.Background(), llm.ChatRequest{Provider: "test", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	must.Equal(t, providerSrv.count(), 0)
	must.Equal(t, accountSrv.count(), 1)
	must.Equal(t, accountSrv.call(0).Path, "/v1/chat/completions")
}

func TestClientReportsNoKeyForAnEmptyAccountKey(t *testing.T) {
	srv, hts := newServer(t)
	client := &llm.Client{
		Providers: map[string]spec.Provider{"test": {BaseURL: hts.URL}},
		Accounts: accountSource{
			accounts: []string{"default"},
			creds:    map[string]llm.Credential{"default": {Key: "  "}},
		},
	}
	_, err := client.Complete(context.Background(), llm.ChatRequest{Provider: "test", Model: "m"})
	if !errors.Is(err, llm.ErrNoKey) {
		t.Fatalf("err = %v, want ErrNoKey", err)
	}
	must.Equal(t, srv.count(), 0)
}

func TestKeyResolverUsesThePinnedAccountKey(t *testing.T) {
	resolver := llm.KeyResolver{Secrets: accountSource{
		accounts: []string{"default", "work"},
		creds: map[string]llm.Credential{
			"default": {Key: "default-key"},
			"work":    {Key: "work-key", Account: "work"},
		},
	}}
	ctx := llm.WithAccount(context.Background(), "test", "work")
	key, err := resolver.APIKey(ctx, "test")
	must.OK(t, err)
	must.Equal(t, key, "work-key")
}

func TestKeyResolverUsesTheDefaultAccountKey(t *testing.T) {
	resolver := llm.KeyResolver{Secrets: accountSource{
		accounts: []string{"default", "work"},
		creds: map[string]llm.Credential{
			"default": {Key: "default-key"},
			"work":    {Key: "work-key", Account: "work"},
		},
	}}
	key, err := resolver.APIKey(context.Background(), "test")
	must.OK(t, err)
	must.Equal(t, key, "default-key")
}

func TestKeyResolverReportsAnEmptyAccountKey(t *testing.T) {
	resolver := llm.KeyResolver{Secrets: accountSource{
		accounts: []string{"default"},
		creds:    map[string]llm.Credential{"default": {Key: "  "}},
	}}
	if _, err := resolver.APIKey(context.Background(), "test"); !errors.Is(err, llm.ErrNoKey) {
		t.Fatalf("err = %v, want ErrNoKey", err)
	}
}
