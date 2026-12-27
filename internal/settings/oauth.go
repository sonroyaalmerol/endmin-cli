package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/auth"
	"github.com/sonroyaalmerol/endmin-cli/internal/auth/anthropic"
	"github.com/sonroyaalmerol/endmin-cli/internal/auth/cloudflare"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings/agy"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
)

// SignIn is a sign-in on a provider's own web page: the user opens a
// link and brings back what the page gives them. A frontend shows every one
// the same way, so a provider that gets one only has to be added to
// SignIns.
type SignIn interface {
	// Name is the provider's name, as in /login NAME. Further ways to sign in
	// to the same provider are NAME-WAY.
	Name() string
	// Label is what the user knows it by.
	Label() string
	// Todo says what to do on the page and what to paste; secret hides it.
	Todo() (text string, secret bool)
	// Start begins a sign-in and returns the link to open.
	Start(ctx context.Context) (link string, err error)
	// Complete ends it with what the user brought back.
	Complete(ctx context.Context, code string) (SignedIn, error)
	// Explain says in words for the user what went wrong.
	Explain(err error) string
	For(account string) SignIn
}

// SelfReturning is a sign-in whose page can come back to this machine by
// itself. Wait returns what the user would have pasted; it ends with ctx.
type SelfReturning interface {
	Wait(ctx context.Context) (code string, err error)
}

// SignedIn is what came of a sign-in: an account, or several to choose from.
type SignedIn struct {
	Account string
	Choices []AccountChoice
}

// AccountChoice is an account the user can pick to finish a sign-in.
type AccountChoice struct {
	Label string
	Pick  func(ctx context.Context) (account string, err error)
}

// SignIns are the sign-ins that work here.
func (s *ConfigService) SignIns() []SignIn {
	var out []SignIn
	if s.AgyLoginAvailable() {
		out = append(out, agyLogin{s: s})
	}
	if s.Store != nil {
		out = append(out, &openRouterLogin{s: s}, &claudeOAuth{s: s}, &claudeOAuthToken{s: s})
	}
	return append(out, s.cloudflareLogins()...)
}

func SignInProvider(name string) string {
	switch {
	case strings.HasPrefix(name, spec.ProviderCloudflare):
		return spec.ProviderCloudflare
	case strings.HasPrefix(name, spec.ProviderClaudeOAuth):
		return spec.ProviderClaudeOAuth
	default:
		return name
	}
}

func SignInWays(logins []SignIn, provider string) []SignIn {
	var ways []SignIn
	for _, login := range logins {
		if login.Name() == provider || strings.HasPrefix(login.Name(), provider+"-") {
			ways = append(ways, login)
		}
	}
	return ways
}

type agyLogin struct {
	s       *ConfigService
	account string
}

func (agyLogin) Name() string             { return "antigravity" }
func (agyLogin) Label() string            { return "Google account" }
func (agyLogin) Explain(err error) string { return agy.ErrorMessage(err) }
func (agyLogin) Todo() (string, bool) {
	return "Sign in there, then paste the code it shows.", false
}

func (l agyLogin) For(account string) SignIn { return agyLogin{s: l.s, account: account} }

func (l agyLogin) Start(ctx context.Context) (string, error) { return l.s.AgyStart(ctx) }

func (l agyLogin) Complete(ctx context.Context, code string) (SignedIn, error) {
	account, err := l.s.AgyComplete(ctx, code, l.account)
	return SignedIn{Account: account}, err
}

const (
	grantPrefix = "oauth/"
	// renewBefore is how long before its end a token is renewed.
	renewBefore = 5 * time.Minute
	renewWait   = 20 * time.Second
)

// renewers get a new token for the sign-ins of a provider.
var renewers = map[string]func(ctx context.Context, g auth.Grant) (auth.Grant, error){
	spec.ProviderClaudeOAuth: anthropic.OAuth{}.Renew,
	spec.ProviderCloudflare:  cloudflare.OAuth{}.Renew,
}

// grantName is where the sign-in behind a provider's key is kept.
func grantName(secret string) string {
	return grantPrefix + strings.TrimPrefix(secret, secretPrefix)
}

func (s *Store) grant(provider, account string) (g auth.Grant, ok bool, err error) {
	slug := account
	if slug == "" {
		slug = DefaultAccount
	}
	name := grantName(AccountSecretName(provider, slug))
	err = s.view(func(tx *tier1.Tx) error {
		raw, have, err := tx.Get(nsSecrets, name)
		if err != nil || !have {
			return err
		}
		ok = true
		return json.Unmarshal(raw, &g)
	})
	if err != nil {
		return g, false, fmt.Errorf("settings: read the sign-in of %s: %w", provider, err)
	}
	return g, ok, nil
}

func (s *Store) SetGrant(provider, account string, g auth.Grant) error {
	slug := account
	if slug == "" {
		slug = DefaultAccount
	}
	if err := CheckAccountSlug(slug); err != nil {
		return err
	}
	name := AccountSecretName(provider, slug)
	if err := checkSecretName(name); err != nil {
		return err
	}
	raw, err := json.Marshal(g)
	if err != nil {
		return fmt.Errorf("settings: keep the sign-in of %s: %w", provider, err)
	}
	if err := s.write(func(tx *tier1.Tx) error {
		if err := tx.Put(nsSecrets, name, []byte(g.Access)); err != nil {
			return err
		}
		if err := tx.Put(nsSecrets, grantName(name), raw); err != nil {
			return err
		}
		return upsertAccount(tx, provider, slug, "", AccountKindGrant)
	}); err != nil {
		return fmt.Errorf("settings: keep the sign-in of %s: %w", provider, err)
	}
	return nil
}

func (s *Store) Renew(ctx context.Context, provider string) error {
	return s.RenewAccount(ctx, provider, "")
}

func (s *Store) RenewAccount(ctx context.Context, provider, account string) (err error) {
	renewer := renewers[provider]
	if renewer == nil {
		return nil
	}
	slug, err := s.resolveAccount(provider, account)
	if err != nil {
		return err
	}
	g, ok, err := s.grant(provider, slug)
	if err != nil || !ok || time.Until(g.Expires) > renewBefore {
		return err
	}
	unlock, err := fileio.Lock(filepath.Join(s.agentDir, "."+provider+"-"+slug+"-sign-in.lock"))
	if err != nil {
		return fmt.Errorf("settings: renew the sign-in of %s: %w", provider, err)
	}
	defer base.JoinErr(&err, unlock)
	g, ok, err = s.grant(provider, slug)
	if err != nil || !ok || time.Until(g.Expires) > renewBefore {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, renewWait)
	defer cancel()
	renewed, err := renewer(ctx, g)
	switch {
	case err == nil:
		return s.SetGrant(provider, slug, renewed)
	case time.Until(g.Expires) > 0 && !errors.Is(err, auth.ErrEnded):
		return nil
	}
	return fmt.Errorf("settings: sign in again with /login %s: %w", provider, err)
}

// Settings of the OAuth client that signs in to Cloudflare.
const (
	CloudflareClientSetting = "cloudflare.client_id"
	CloudflareScopesSetting = "cloudflare.scopes"
)

// signInWait bounds one sign-in exchange with a provider's token endpoint.
const signInWait = 20 * time.Second

var (
	errNoAccount = errors.New("the token reaches no account")
	errNoModels  = errors.New("the token may not use Workers AI")
)

// cloudflareLogins are the ways to sign in to Cloudflare: with a token made
// on its page, for models or for work on the account as well, and in the
// browser where an OAuth client is set.
func (s *ConfigService) cloudflareLogins() []SignIn {
	if s.Store == nil {
		return nil
	}
	out := []SignIn{
		&cloudflareToken{cloudflareLogin: cloudflareLogin{s: s}},
		&cloudflareToken{cloudflareLogin: cloudflareLogin{s: s}, ops: true},
	}
	client, err := s.Store.String(CloudflareClientSetting)
	if err != nil || strings.TrimSpace(client) == "" {
		return out
	}
	scopes := cloudflare.Scopes
	if own, err := s.Store.String(CloudflareScopesSetting); err == nil && strings.TrimSpace(own) != "" {
		scopes = strings.Fields(strings.ReplaceAll(own, ",", " "))
	}
	return append([]SignIn{&cloudflareBrowser{cloudflareLogin: cloudflareLogin{s: s}, oauth: cloudflare.OAuth{Client: strings.TrimSpace(client), Scopes: scopes, Doer: s.Doer}}}, out...)
}

type cloudflareLogin struct {
	s       *ConfigService
	account string
}

func (l cloudflareLogin) slug() string {
	if l.account == "" {
		return DefaultAccount
	}
	return l.account
}

func (cloudflareLogin) Explain(err error) string {
	switch {
	case errors.Is(err, errNoAccount):
		return "This token reaches no account. Give it the permission Account Settings: Read and try again."
	case errors.Is(err, errNoModels):
		return "This token may not use models. Give it the permission Workers AI: Read and try again."
	case errors.Is(err, cloudflare.ErrRefused):
		return "Cloudflare refused this token. Copy it again from the page; it is shown only once."
	case errors.Is(err, cloudflare.ErrNotAllowed):
		return "This token lacks a permission. Give it Account Settings: Read and Workers AI: Read and try again."
	case errors.Is(err, cloudflare.ErrOtherSignIn):
		return "This belongs to a different sign-in attempt; start again with /login cloudflare."
	case errors.Is(err, cloudflare.ErrEnded):
		return "Cloudflare no longer takes this code; start again with /login cloudflare."
	case errors.Is(err, context.DeadlineExceeded):
		return "Cloudflare did not answer in time."
	}
	return err.Error()
}

// accounts finds out which account is meant, and connects to it with save.
func (l cloudflareLogin) accounts(ctx context.Context, token string, ops bool, kind string, save func(slug string) error) (SignedIn, error) {
	ctx, cancel := context.WithTimeout(ctx, signInWait)
	defer cancel()
	l.s.defaults()
	client := &cloudflare.Client{Doer: l.s.Doer, Token: func(context.Context) (string, error) { return token, nil }}
	accounts, err := client.Accounts(ctx)
	if err != nil {
		return SignedIn{}, err
	}
	slug := l.slug()
	connect := func(a cloudflare.Account) func(context.Context) (string, error) {
		return func(ctx context.Context) (string, error) {
			ctx, cancel := context.WithTimeout(ctx, signInWait)
			defer cancel()
			label := a.Name + " (Cloudflare)"
			if err := client.MayUseModels(ctx, a.ID); errors.Is(err, cloudflare.ErrNotAllowed) {
				if !ops {
					return "", errNoModels
				}
				label += ", without its models, as the token lacks Workers AI: Read"
			} else if err != nil {
				return "", err
			}
			cfg, err := l.s.Store.ModelConfig()
			if err != nil {
				return "", err
			}
			provider := cfg.Providers[spec.ProviderCloudflare]
			provider.BaseURL = cloudflare.ModelsURL(a.ID)
			if err := save(slug); err != nil {
				return "", err
			}
			if err := l.s.Store.UpdateAccount(spec.ProviderCloudflare, slug, a.Name, kind, provider.BaseURL); err != nil {
				return "", err
			}
			if slug != DefaultAccount {
				return label, nil
			}
			if provider.BaseURL != cfg.Providers[spec.ProviderCloudflare].BaseURL {
				label += ". Its models are there from the next session on, such as with /new"
			}
			return label, l.s.saveProvider(spec.ProviderCloudflare, provider)
		}
	}
	switch len(accounts) {
	case 0:
		return SignedIn{}, errNoAccount
	case 1:
		account, err := connect(accounts[0])(ctx)
		return SignedIn{Account: account}, err
	}
	var out SignedIn
	for _, a := range accounts {
		out.Choices = append(out.Choices, AccountChoice{Label: a.Name, Pick: connect(a)})
	}
	return out, nil
}

// cloudflareToken signs in with an API token.
type cloudflareToken struct {
	cloudflareLogin
	ops bool
}

func (l *cloudflareToken) Name() string {
	if l.ops {
		return spec.ProviderCloudflare + "-ops"
	}
	return spec.ProviderCloudflare + "-models"
}

func (l *cloudflareToken) Label() string {
	if l.ops {
		return "Cloudflare: AI models, and work on the account"
	}
	return "Cloudflare: AI models only"
}

func (l *cloudflareToken) Todo() (string, bool) {
	if l.ops {
		return "What endmin can use is filled in; take out what it should not do. Create the token, then paste it here.", true
	}
	return "The permissions are filled in. Create the token, then paste it here.", true
}

func (l *cloudflareToken) Start(context.Context) (string, error) { return cloudflare.TokenURL(l.ops) }

func (l *cloudflareToken) For(account string) SignIn {
	bound := *l
	bound.account = account
	return &bound
}

func (l *cloudflareToken) Complete(ctx context.Context, code string) (SignedIn, error) {
	token := strings.TrimSpace(code)
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		return SignedIn{}, cloudflare.ErrRefused
	}
	return l.accounts(ctx, token, l.ops, AccountKindKey, func(slug string) error {
		return l.s.LoginAccount(spec.ProviderCloudflare, slug, token)
	})
}

// cloudflareBrowser signs in with OAuth.
type cloudflareBrowser struct {
	cloudflareLogin
	oauth   cloudflare.OAuth
	attempt *cloudflare.SignIn
}

func (*cloudflareBrowser) Name() string  { return spec.ProviderCloudflare }
func (*cloudflareBrowser) Label() string { return "Cloudflare in the browser" }
func (*cloudflareBrowser) Todo() (string, bool) {
	return "Sign in there and this goes on by itself. If the page cannot reach this machine, paste the address it ended at.", false
}

func (l *cloudflareBrowser) For(account string) SignIn {
	bound := *l
	bound.account = account
	return &bound
}

func (l *cloudflareBrowser) Start(ctx context.Context) (link string, err error) {
	l.attempt, link = l.oauth.Start(ctx)
	return link, nil
}

func (l *cloudflareBrowser) Wait(ctx context.Context) (string, error) { return l.attempt.Wait(ctx) }

func (l *cloudflareBrowser) Complete(ctx context.Context, code string) (SignedIn, error) {
	exchange, cancel := context.WithTimeout(ctx, signInWait)
	defer cancel()
	grant, err := l.attempt.Finish(exchange, code)
	if err != nil {
		return SignedIn{}, err
	}
	return l.accounts(ctx, grant.Access, true, AccountKindGrant, func(slug string) error {
		return l.s.Store.SetGrant(spec.ProviderCloudflare, slug, grant)
	})
}
