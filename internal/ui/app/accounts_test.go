package app

import (
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

func accountSlugs(t *testing.T, cfg *fakeConfig, provider string) []string {
	t.Helper()
	list, err := cfg.Accounts(provider)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(list))
	for _, account := range list {
		out = append(out, account.Slug)
	}
	return out
}

func dialogOption(t *testing.T, d view.Node, id string) view.Option {
	t.Helper()
	for _, option := range d.Options {
		if option.ID == id {
			return option
		}
	}
	t.Fatalf("no option %q in %+v", id, d.Options)
	return view.Option{}
}

func TestAccountPickerSwitchesTheSessionAccount(t *testing.T) {
	h := newHands(t, func(o *Options, _ *fakeBackend, cfg *fakeConfig) {
		o.Model = "zai/glm"
		cfg.providers = []settings.ProviderStatus{{Name: "zai", Label: "Z.ai", Kind: "api", Configured: true}}
		cfg.seedAccount("zai", "default", "", true, true).seedAccount("zai", "work", "", true, false)
	})
	h.do("/account", "")
	if d := h.dialog(); d.Label != "Accounts" {
		t.Fatalf("dialog = %+v, want the provider account picker", d)
	}
	h.pick("Z.ai")
	if d := h.dialog(); d.Label != "Accounts: Z.ai" {
		t.Fatalf("dialog = %+v, want the accounts of Z.ai", d)
	}
	h.pick("work")
	if !slices.Contains(h.backend.accountCalls, [2]string{"zai", "work"}) {
		t.Fatalf("use account calls = %v, want zai work", h.backend.accountCalls)
	}
	if got := h.foot(); !strings.Contains(got, "· zai work (switched from default)") {
		t.Fatalf("foot = %s, want the switched account named", got)
	}
}

func TestAccountPickerOmitsTheDefaultWordWhenTheLabelIsDefault(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.providers = []settings.ProviderStatus{{Name: "zai", Label: "Z.ai", Kind: "api", Configured: true}}
		cfg.accounts["zai"] = []settings.AccountStatus{
			{Slug: "default", Connected: true, Default: true, Hint: "…abcd"},
			{Slug: "work", Name: "work@example.test", Connected: true, Default: false, Hint: "…wxyz"},
		}
	})
	h.do("/account", "zai")
	if got := dialogOption(t, h.dialog(), "default").Detail; got != "…abcd" {
		t.Fatalf("default row detail = %q, want …abcd without a repeated default word", got)
	}
	if got := dialogOption(t, h.dialog(), "default").Doc; got != "Account default · connected" {
		t.Fatalf("default row doc = %q, want Account default · connected without a repeated default word", got)
	}
	if got := dialogOption(t, h.dialog(), "work").Detail; got != "…wxyz" {
		t.Fatalf("work row detail = %q, want …wxyz without the default word", got)
	}
}

func TestAccountPickerNamesDefaultWhenTheLabelDiffers(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.providers = []settings.ProviderStatus{{Name: "zai", Label: "Z.ai", Kind: "api", Configured: true}}
		cfg.accounts["zai"] = []settings.AccountStatus{
			{Slug: "work", Name: "work@example.test", Connected: true, Default: true, Hint: "…wxyz"},
			{Slug: "me", Connected: true, Default: false, Hint: "…abcd"},
		}
	})
	h.do("/account", "zai")
	if got := dialogOption(t, h.dialog(), "work").Detail; got != "default · …wxyz" {
		t.Fatalf("named default row detail = %q, want default · …wxyz", got)
	}
	if got := dialogOption(t, h.dialog(), "work").Doc; got != "work@example.test · account work · default · connected" {
		t.Fatalf("named default row doc = %q, want the default word after the named label", got)
	}
}

func TestAccountCommandSwitchesDirectly(t *testing.T) {
	h := newHands(t, func(o *Options, _ *fakeBackend, cfg *fakeConfig) {
		o.Model = "zai/glm"
		cfg.providers = []settings.ProviderStatus{{Name: "zai", Label: "Z.ai", Kind: "api", Configured: true}}
		cfg.seedAccount("zai", "default", "", true, true).seedAccount("zai", "work", "", true, false)
	})
	h.do("/account", "zai work")
	if got := h.App.accountFor("zai"); got != "work" {
		t.Fatalf("accountFor = %q, want work", got)
	}
	if !slices.Contains(h.backend.accountCalls, [2]string{"zai", "work"}) {
		t.Fatalf("use account calls = %v, want zai work", h.backend.accountCalls)
	}
	h.sees("using Z.ai work")
}

func TestSwitchingAccountRefreshesQuota(t *testing.T) {
	h := newHands(t, func(o *Options, _ *fakeBackend, cfg *fakeConfig) {
		o.Model = "zai/glm"
		cfg.providers = []settings.ProviderStatus{{Name: "zai", Label: "Z.ai", Kind: "api", Configured: true}}
		cfg.seedAccount("zai", "default", "", true, true).seedAccount("zai", "work", "", true, false)
	})
	before := len(h.backend.quotaAsked)
	h.do("/account", "zai work")
	if got := len(h.backend.quotaAsked); got != before+1 {
		t.Fatalf("quota asked %d times, want one more after the switch", got)
	}
}

func TestNewSessionClearsTheAccountChoice(t *testing.T) {
	h := newHands(t, func(o *Options, _ *fakeBackend, cfg *fakeConfig) {
		o.Model = "zai/glm"
		cfg.providers = []settings.ProviderStatus{{Name: "zai", Label: "Z.ai", Kind: "api", Configured: true}}
		cfg.seedAccount("zai", "default", "", true, true).seedAccount("zai", "work", "", true, false)
	})
	h.do("/account", "zai work")
	h.do("/new", "")
	if !slices.Contains(h.backend.accountCalls, [2]string{"zai", ""}) {
		t.Fatalf("use account calls = %v, want the default restored", h.backend.accountCalls)
	}
	if got := h.App.accountFor("zai"); got != "" {
		t.Fatalf("accountFor = %q, want empty after the new session", got)
	}
}

func TestAccountCommandRejectsUnknownProvider(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.providers = []settings.ProviderStatus{{Name: "zai", Label: "Z.ai", Kind: "api", Configured: true}}
		cfg.seedAccount("zai", "default", "", true, true)
	})
	h.do("/account", "nope work")
	h.sees("unknown provider nope")
	if len(h.backend.accountCalls) != 0 {
		t.Fatalf("use account calls = %v, want none for an unknown provider", h.backend.accountCalls)
	}
}

func TestAccountCommandRejectsUnknownAccount(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.providers = []settings.ProviderStatus{{Name: "zai", Label: "Z.ai", Kind: "api", Configured: true}}
		cfg.seedAccount("zai", "default", "", true, true)
	})
	h.do("/account", "zai nope")
	h.sees("no account nope for zai")
	if len(h.backend.accountCalls) != 0 {
		t.Fatalf("use account calls = %v, want none for an unknown account", h.backend.accountCalls)
	}
}

func TestAccountDefaultCommandSetsTheDefault(t *testing.T) {
	h := newHands(t, func(o *Options, _ *fakeBackend, cfg *fakeConfig) {
		o.Model = "zai/glm"
		cfg.providers = []settings.ProviderStatus{{Name: "zai", Label: "Z.ai", Kind: "api", Configured: true}}
		cfg.seedAccount("zai", "default", "", true, true).seedAccount("zai", "work", "", true, false)
	})
	h.do("/account", "zai work")
	h.do("/account", "--default zai work")
	if calls := h.cfg.callsMade(); !slices.Contains(calls, "setdefault zai work") {
		t.Fatalf("calls = %v, want setdefault zai work", calls)
	}
	if got := h.App.accountFor("zai"); got != "" {
		t.Fatalf("accountFor = %q, want the default choice after it became the default", got)
	}
	if !slices.Contains(h.backend.accountCalls, [2]string{"zai", ""}) {
		t.Fatalf("use account calls = %v, want the default restored", h.backend.accountCalls)
	}
}

func TestAccountReplacesTheSelectedAccount(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.agyReady, cfg.agyURL, cfg.agyEmail = true, "https://accounts.example.test/auth", "me@example.com"
		cfg.providers = []settings.ProviderStatus{{Name: "antigravity", Label: "Antigravity", Kind: "antigravity", Configured: true}}
		cfg.seedAccount("antigravity", "default", "", true, true).seedAccount("antigravity", "work", "", true, false)
	})
	h.do("/account", "antigravity work")
	h.do("/login", "antigravity")
	h.do(h.dialog().Do, "the-code")
	if calls := h.cfg.callsMade(); !slices.Contains(calls, "agyaccount work") {
		t.Fatalf("calls = %v, want the sign-in bound to work", calls)
	}
	if got := accountSlugs(t, h.cfg, "antigravity"); !slices.Equal(got, []string{"default", "work"}) {
		t.Fatalf("accounts = %v, want both accounts kept", got)
	}
}

func TestAccountReplacesTheDefaultAccount(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.agyReady, cfg.agyURL, cfg.agyEmail = true, "https://accounts.example.test/auth", "me@example.com"
		cfg.seedAccount("antigravity", "me", "", true, true)
	})
	h.do("/login", "antigravity")
	h.do(h.dialog().Do, "the-code")
	if calls := h.cfg.callsMade(); !slices.Contains(calls, "agyaccount me") {
		t.Fatalf("calls = %v, want the sign-in bound to the default account me", calls)
	}
}

func TestAccountAddCreatesASecondAccount(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.agyReady, cfg.agyURL, cfg.agyEmail = true, "https://accounts.example.test/auth", "work@example.com"
		cfg.seedAccount("antigravity", "default", "", true, true)
	})
	h.do("/login", "antigravity --add work")
	h.do(h.dialog().Do, "the-code")
	if calls := h.cfg.callsMade(); !slices.Contains(calls, "agyaccount work") {
		t.Fatalf("calls = %v, want the sign-in bound to work", calls)
	}
	if got := accountSlugs(t, h.cfg, "antigravity"); !slices.Contains(got, "work") || len(got) != 2 {
		t.Fatalf("accounts = %v, want a second account work beside the default", got)
	}
}

func TestAccountWithASignInWayBindsTheProvidersAccount(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.claudeReady = true
		cfg.providers = []settings.ProviderStatus{{Name: "claude-oauth", Label: "Claude", Kind: "api", Configured: true}}
		cfg.seedAccount("claude-oauth", "default", "", true, true).seedAccount("claude-oauth", "work", "", false, false)
	})
	h.do("/account", "claude-oauth work")
	h.do("/login", "claude-oauth-token")
	h.do(h.dialog().Do, "tok")
	if calls := h.cfg.callsMade(); !slices.Contains(calls, "claude-oauth-token account work") {
		t.Fatalf("calls = %v, want the Claude OAuth token sign-in bound to work", calls)
	}
	if got := accountSlugs(t, h.cfg, "claude-oauth"); !slices.Equal(got, []string{"default", "work"}) {
		t.Fatalf("accounts = %v, want default and work kept under claude-oauth", got)
	}
}

func TestAccountAddAsksForANameWhenMissing(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.providers = []settings.ProviderStatus{{Name: "openai", Label: "OpenAI", Kind: "api", Configured: true}}
		cfg.seedAccount("openai", "default", "", true, true)
	})
	h.do("/login", "openai --add")
	if d := h.dialog(); d.Label != accountNamePrompt {
		t.Fatalf("dialog = %+v, want the account name prompt", d)
	}
	h.do(h.dialog().Do, "Work")
	if d := h.dialog(); d.Label != "OpenAI API key" || !d.Secret {
		t.Fatalf("dialog = %+v, want the OpenAI API key prompt", d)
	}
	h.do(h.dialog().Do, "sk-very-secret")
	if calls := h.cfg.callsMade(); !slices.Contains(calls, "login openai work") {
		t.Fatalf("calls = %v, want the key stored as work", calls)
	}
	if got := accountSlugs(t, h.cfg, "openai"); !slices.Equal(got, []string{"default", "work"}) {
		t.Fatalf("accounts = %v, want default and work", got)
	}
}

func TestAccountAddRejectsAnExistingAccount(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.providers = []settings.ProviderStatus{{Name: "openai", Label: "OpenAI", Kind: "api", Configured: true}}
		cfg.seedAccount("openai", "default", "", true, true)
	})
	h.do("/login", "openai --add default")
	h.sees("there is already an account named default")
	if calls := h.cfg.callsMade(); slices.ContainsFunc(calls, func(call string) bool { return strings.HasPrefix(call, "login ") }) {
		t.Fatalf("calls = %v, want no login for an existing account name", calls)
	}
}

func TestAccountAddRejectsAnEmptyName(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.providers = []settings.ProviderStatus{{Name: "openai", Label: "OpenAI", Kind: "api", Configured: true}}
		cfg.seedAccount("openai", "default", "", true, true)
	})
	h.do("/login", "openai --add !!!")
	h.sees("the account name must hold letters or numbers")
	if got := accountSlugs(t, h.cfg, "openai"); !slices.Equal(got, []string{"default"}) {
		t.Fatalf("accounts = %v, want the existing account unchanged", got)
	}
}

func TestAccountRenameRejectsAnExistingAccount(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.providers = []settings.ProviderStatus{{Name: "zai", Label: "Z.ai", Kind: "api", Configured: true}}
		cfg.seedAccount("zai", "default", "", true, true).seedAccount("zai", "work", "", true, false)
	})
	h.do("/account", "zai")
	h.press("ctrl+r", "work")
	h.do(h.dialog().Do, "default")
	h.sees("there is already an account named default")
	if got := accountSlugs(t, h.cfg, "zai"); !slices.Equal(got, []string{"default", "work"}) {
		t.Fatalf("accounts = %v, want both accounts unchanged", got)
	}
}

func TestProvidersListsAccountsAndAntigravityAccounts(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.providers = []settings.ProviderStatus{
			{Name: "zai", Label: "Z.ai", Kind: "api", Configured: true},
			{Name: "antigravity", Label: "Antigravity", Kind: "antigravity", Configured: true},
		}
		cfg.seedAccount("zai", "default", "", true, true).seedAccount("zai", "work", "", true, false)
		cfg.seedAccount("antigravity", "default", "me@example.com", true, true).seedAccount("antigravity", "work", "", false, false)
	})
	h.do("/providers", "")
	h.sees("account: default, work", "default (default) · me@example.com", "work · not connected")
	table := h.scr.Slots[view.Log][len(h.scr.Slots[view.Log])-1]
	if table.Label != "Providers" || len(table.Rows) != 5 || table.Rows[1][1].Text != "" {
		t.Fatalf("providers table = %+v, want the account sub-row without a repeated provider label", table)
	}
}

func TestProvidersNamesTheDefaultWhenItsLabelDiffers(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.providers = []settings.ProviderStatus{{Name: "zai", Label: "Z.ai", Kind: "api", Configured: true}}
		cfg.seedAccount("zai", "default", "Work Key", true, true).seedAccount("zai", "me", "", true, false)
	})
	h.do("/providers", "")
	h.sees("account: Work Key (default), me")
}

func TestModelPickerShowsAndSwitchesTheAccount(t *testing.T) {
	h := newHands(t, func(o *Options, b *fakeBackend, cfg *fakeConfig) {
		o.Model = "zai/glm"
		b.models = []core.Model{{ID: "zai/glm", Name: "GLM"}}
		cfg.providers = []settings.ProviderStatus{{Name: "zai", Label: "Z.ai", Kind: "api", Configured: true}}
		cfg.seedAccount("zai", "default", "", true, true).seedAccount("zai", "work", "", true, false)
	})
	h.do("/model", "")
	if got := dialogOption(t, h.dialog(), "zai/glm").Detail; !strings.Contains(got, "account default") {
		t.Fatalf("row detail = %q, want the default account", got)
	}
	h.press("ctrl+a", "zai/glm")
	if d := h.dialog(); d.Label != "Accounts: Z.ai" {
		t.Fatalf("dialog = %+v, want the accounts of Z.ai", d)
	}
	h.pick("work")
	if d := h.dialog(); d.Label != modelSelectorTitle {
		t.Fatalf("dialog = %+v, want the model picker back", d)
	}
	if got := dialogOption(t, h.dialog(), "zai/glm").Detail; got != "account work" {
		t.Fatalf("row detail = %q, want account work", got)
	}
}

func TestSettingsAccountsRowOpensThePickerAndReturns(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.providers = []settings.ProviderStatus{{Name: "zai", Label: "Z.ai", Kind: "api", Configured: true}}
		cfg.seedAccount("zai", "default", "", true, true).seedAccount("zai", "work", "", true, false)
	})
	h.do("/settings", "")
	h.do(h.dialog().Do, linkAccounts)
	if d := h.dialog(); d.Label != "Accounts" {
		t.Fatalf("dialog = %+v, want the account provider picker", d)
	}
	h.pick("Z.ai")
	if d := h.dialog(); d.Label != "Accounts: Z.ai" {
		t.Fatalf("dialog = %+v, want the accounts of Z.ai", d)
	}
	h.press("esc", "")
	if d := h.dialog(); d.Label != settingsTitle || d.Cursor != linkAccounts {
		t.Fatalf("dialog = %+v, want the settings back at the Accounts row", d)
	}
}

func TestAccountPickerAddAsksANameAndAKey(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.providers = []settings.ProviderStatus{{Name: "openai", Label: "OpenAI", Kind: "api", Configured: true}}
		cfg.seedAccount("openai", "default", "", true, true)
	})
	h.do("/account", "openai")
	h.press("ctrl+a", "")
	if d := h.dialog(); d.Label != accountNamePrompt {
		t.Fatalf("dialog = %+v, want the account name prompt", d)
	}
	h.do(h.dialog().Do, "Work")
	if d := h.dialog(); d.Label != "OpenAI API key" || !d.Secret {
		t.Fatalf("dialog = %+v, want the OpenAI API key prompt", d)
	}
	h.do(h.dialog().Do, "sk-very-secret")
	if calls := h.cfg.callsMade(); !slices.Contains(calls, "login openai work") {
		t.Fatalf("calls = %v, want the key stored as work", calls)
	}
}

func TestAccountPickerMakesAnAccountDefault(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.providers = []settings.ProviderStatus{{Name: "zai", Label: "Z.ai", Kind: "api", Configured: true}}
		cfg.seedAccount("zai", "default", "", true, true).seedAccount("zai", "work", "", true, false)
	})
	h.do("/account", "zai")
	h.press("ctrl+d", "work")
	if calls := h.cfg.callsMade(); !slices.Contains(calls, "setdefault zai work") {
		t.Fatalf("calls = %v, want setdefault zai work", calls)
	}
	list, err := h.cfg.Accounts("zai")
	if err != nil || len(list) != 2 || !list[0].Default || list[0].Slug != "work" {
		t.Fatalf("accounts = %+v, err = %v, want work first and default", list, err)
	}
	if d := h.dialog(); d.Label != "Accounts: Z.ai" {
		t.Fatalf("dialog = %+v, want the picker reopened", d)
	}
}

func TestAccountPickerRenamesTheSelectedAccount(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.providers = []settings.ProviderStatus{{Name: "zai", Label: "Z.ai", Kind: "api", Configured: true}}
		cfg.seedAccount("zai", "default", "", true, true).seedAccount("zai", "work", "", true, false)
	})
	h.do("/account", "zai work")
	h.do("/account", "zai")
	h.press("ctrl+r", "work")
	if d := h.dialog(); d.Label != "New name for work" {
		t.Fatalf("dialog = %+v, want the rename prompt", d)
	}
	h.do(h.dialog().Do, "Home")
	if calls := h.cfg.callsMade(); !slices.Contains(calls, "rename zai work home") {
		t.Fatalf("calls = %v, want rename zai work home", calls)
	}
	if got := accountSlugs(t, h.cfg, "zai"); !slices.Equal(got, []string{"default", "home"}) {
		t.Fatalf("accounts = %v, want default and home", got)
	}
	if got := h.App.accountFor("zai"); got != "home" {
		t.Fatalf("accountFor = %q, want the rename followed into the session choice", got)
	}
	if !slices.Contains(h.backend.accountCalls, [2]string{"zai", "home"}) {
		t.Fatalf("use account calls = %v, want the session moved to home", h.backend.accountCalls)
	}
}

func TestAccountPickerForgetsTheSelectedAccount(t *testing.T) {
	h := newHands(t, func(o *Options, _ *fakeBackend, cfg *fakeConfig) {
		o.Model = "zai/glm"
		cfg.providers = []settings.ProviderStatus{{Name: "zai", Label: "Z.ai", Kind: "api", Configured: true}}
		cfg.seedAccount("zai", "default", "", true, true).seedAccount("zai", "work", "", true, false)
	})
	h.do("/account", "zai work")
	h.do("/account", "zai")
	h.press("ctrl+x", "work")
	if calls := h.cfg.callsMade(); !slices.Contains(calls, "forget zai work") {
		t.Fatalf("calls = %v, want forget zai work", calls)
	}
	if got := h.App.accountFor("zai"); got != "" {
		t.Fatalf("accountFor = %q, want the forgotten choice cleared", got)
	}
	if !slices.Contains(h.backend.accountCalls, [2]string{"zai", ""}) {
		t.Fatalf("use account calls = %v, want the default restored", h.backend.accountCalls)
	}
	if got := accountSlugs(t, h.cfg, "zai"); !slices.Equal(got, []string{"default"}) {
		t.Fatalf("accounts = %v, want only the default", got)
	}
}

func TestAccountPickerSignsInAgain(t *testing.T) {
	h := newHands(t, func(_ *Options, _ *fakeBackend, cfg *fakeConfig) {
		cfg.agyReady, cfg.agyURL = true, "https://accounts.example.test/auth"
		cfg.providers = []settings.ProviderStatus{{Name: "antigravity", Label: "Antigravity", Kind: "antigravity", Configured: true}}
		cfg.seedAccount("antigravity", "default", "", true, true).seedAccount("antigravity", "work", "", true, false)
	})
	h.do("/account", "antigravity")
	h.press("ctrl+l", "work")
	if d := h.dialog(); d.URL != "https://accounts.example.test/auth" {
		t.Fatalf("dialog = %+v, want the sign-in page for the selected account", d)
	}
	h.do(h.dialog().Do, "the-code")
	if calls := h.cfg.callsMade(); !slices.Contains(calls, "agyaccount work") {
		t.Fatalf("calls = %v, want the sign-in bound to work", calls)
	}
}

func TestAccountUpdateEventFollowsTheSessionChoice(t *testing.T) {
	h := newHands(t, func(o *Options, _ *fakeBackend, cfg *fakeConfig) {
		o.Model = "zai/glm"
		cfg.providers = []settings.ProviderStatus{{Name: "zai", Label: "Z.ai", Kind: "api", Configured: true}}
		cfg.seedAccount("zai", "default", "", true, true).seedAccount("zai", "work", "", true, false)
	})
	h.write("go")
	h.happen(eventAccountUpdate, accountUpdateData{Provider: "zai", Account: "work", From: "default"})
	if got := h.App.accountFor("zai"); got != "work" {
		t.Fatalf("accountFor = %q, want work", got)
	}
	if got := h.foot(); !strings.Contains(got, "· zai work (switched from default)") {
		t.Fatalf("foot = %s, want the switched account named", got)
	}
	h.happen(eventAccountUpdate, accountUpdateData{Provider: "zai"})
	if got := h.App.accountFor("zai"); got != "" {
		t.Fatalf("accountFor = %q, want the default after an empty account update", got)
	}
	if got := h.foot(); strings.Contains(got, "switched from") {
		t.Fatalf("foot = %s, want no switched account suffix", got)
	}
}

func TestAFailoverAccountUpdateIsANoticeAndKeepsTheSessionChoice(t *testing.T) {
	h := newHands(t, func(o *Options, _ *fakeBackend, cfg *fakeConfig) {
		o.Model = "zai/glm"
		cfg.providers = []settings.ProviderStatus{{Name: "zai", Label: "Z.ai", Kind: "api", Configured: true}}
		cfg.seedAccount("zai", "default", "", true, true).seedAccount("zai", "me", "", true, false).seedAccount("zai", "work", "", true, false)
	})
	h.do("/account", "zai me")
	h.happen(eventAccountUpdate, accountUpdateData{Provider: "zai", Account: "work", From: "me", Reason: "rate limit"})
	if got := h.App.accountFor("zai"); got != "me" {
		t.Fatalf("accountFor = %q, want the session choice me kept through a failover", got)
	}
	if got := h.foot(); !strings.Contains(got, "· zai me (switched from default)") {
		t.Fatalf("foot = %s, want the session choice still shown", got)
	}
	h.sees("switched zai account me → work: rate limit")
}
