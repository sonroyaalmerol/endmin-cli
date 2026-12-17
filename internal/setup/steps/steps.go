// Package steps are the things endmin sets up with the user: models, GitHub,
// the name commits carry, reaching it from other devices, and starting by
// itself.
package steps

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/github"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/setup"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// IDs of the steps.
const (
	Models    = "models"
	Primary   = "primary"
	GitHub    = "github"
	Identity  = "git-identity"
	Tailscale = "tailscale"
	Search    = "search"
	Startup   = "startup"
)

// Tailnet is the daemon's place on the tailnet, which can be turned on.
type Tailnet interface {
	// Enable joins the tailnet now and whenever the daemon starts.
	Enable() error
	// Status says whether it is on, and where to sign in while it is not.
	Status() (up bool, name, loginURL string)
}

// Deps are what the steps work on.
type Deps struct {
	Config  *settings.ConfigService
	GitHub  *github.GitHub
	Tailnet Tailnet
	// Startup says whether the daemon starts by itself, and Install has it
	// do so; nil where the system has no way to.
	Startup func() bool
	Install func(ctx context.Context) error
}

// All are the steps, in the order to take them.
func All(d Deps) []setup.Task {
	tasks := []setup.Task{d.models(), d.primary(), d.gitHub()}
	if _, err := exec.LookPath("git"); err == nil {
		tasks = append(tasks, d.identity())
	}
	if d.Tailnet != nil {
		tasks = append(tasks, d.tailscale())
	}
	tasks = append(tasks, d.search())
	if d.Startup != nil && d.Install != nil {
		tasks = append(tasks, d.startup())
	}
	return tasks
}

// ready are the labels of the providers a model can come from now.
func (d Deps) ready() []string {
	statuses, err := d.Config.Providers()
	if err != nil {
		return nil
	}
	var out []string
	for _, status := range statuses {
		if status.Name == spec.ProviderAntigravity && !d.Config.AgyConnected() {
			continue // agy is here, but nobody is signed in to it
		}
		if status.Configured {
			out = append(out, status.Label)
		}
	}
	return out
}

func (d Deps) models() setup.Task {
	return setup.Task{
		ID: Models, Title: "Models", Required: true,
		Why: "endmin thinks with models you have access to. One is enough to start; more can be added any time.",
		Check: func(context.Context) (bool, string) {
			ready := d.ready()
			return len(ready) > 0, strings.Join(ready, ", ")
		},
		Run: func(ctx context.Context, talk *setup.Talk) error {
			if err := d.addProvider(ctx, talk); err != nil {
				return err
			}
			if slot := d.lead(); slot != "" {
				return nil
			}
			return d.pickPrimary(ctx, talk)
		},
	}
}

const (
	signInPrefix = "sign-in:"
	keyPrefix    = "key:"
)

// keyPages are where each provider gives out keys.
var keyPages = map[string]string{
	spec.ProviderOpenAI:      "https://platform.openai.com/api-keys",
	spec.ProviderOpenRouter:  "https://openrouter.ai/settings/keys",
	spec.ProviderDeepSeek:    "https://platform.deepseek.com/api_keys",
	spec.ProviderZAI:         "https://z.ai/manage-apikey/apikey-list",
	spec.ProviderOllamaCloud: "https://ollama.com/settings/keys",
	spec.ProviderOpenCodeGo:  "https://opencode.ai/auth",
}

func (d Deps) addProvider(ctx context.Context, talk *setup.Talk) error {
	statuses, err := d.Config.Providers()
	if err != nil {
		return err
	}
	logins := d.Config.OAuthLogins()
	var options []setup.Option
	for _, login := range logins {
		options = append(options, setup.Option{ID: signInPrefix + login.Name(), Label: login.Label(), Note: "sign in"})
	}
	for _, status := range statuses {
		if status.Kind != spec.ProviderKindAPI || slices.ContainsFunc(logins, func(l settings.OAuthLogin) bool {
			provider, _, _ := strings.Cut(l.Name(), "-")
			return provider == status.Name
		}) {
			continue
		}
		note := "API key"
		if status.Configured {
			note = "API key, set already"
		}
		options = append(options, setup.Option{ID: keyPrefix + status.Name, Label: status.Label, Note: note})
	}
	picked, err := talk.Choose("Where do your models come from?", "Sign in to an account you have, or use an API key.", options)
	if err != nil {
		return err
	}
	if name, ok := strings.CutPrefix(picked, signInPrefix); ok {
		for _, login := range logins {
			if login.Name() == name {
				return signIn(ctx, talk, login)
			}
		}
	}
	name := strings.TrimPrefix(picked, keyPrefix)
	label := llm.ProviderLabel(name)
	_, err = talk.Ask(setup.Question{
		Kind: setup.Secret, Prompt: label + " API key", URL: keyPages[name],
		Note: "It is kept on the daemon's machine only, and no model ever sees it.",
	}, func(key string) error {
		talk.Doing("Trying the key")
		return d.tryKey(ctx, name, strings.TrimSpace(key))
	})
	return err
}

// tryKey keeps the key of a provider, and takes it back when the provider
// turns it down.
func (d Deps) tryKey(ctx context.Context, name, key string) error {
	secret := settings.ProviderSecretName(name)
	before, had, err := d.Config.Store.Secret(secret)
	if err != nil {
		return err
	}
	if key == "" {
		return errors.New("paste the key first")
	}
	if err := d.Config.Login(name, key); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err = d.Config.TryProvider(ctx, name)
	var refused *settings.KeyRefused
	if !errors.As(err, &refused) {
		return nil // it works, or could not be told: the first run will
	}
	if had {
		err = d.Config.Login(name, before)
	} else {
		err = d.Config.Logout(name)
	}
	return errors.Join(fmt.Errorf("%s does not accept this key", llm.ProviderLabel(name)), err)
}

// signIn goes through a provider's page.
func signIn(ctx context.Context, talk *setup.Talk, login settings.OAuthLogin) error {
	talk.Doing("Opening the sign-in")
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	link, err := login.Start(ctx)
	if err != nil {
		return errors.New(login.Explain(err))
	}
	var came string
	var wait func(context.Context) error
	if page, ok := login.(settings.SelfReturning); ok {
		wait = func(ctx context.Context) (err error) {
			came, err = page.Wait(ctx)
			return err
		}
	}
	todo, secret := login.Todo()
	var done settings.SignedIn
	complete := func(code string) error {
		done, err = login.Complete(ctx, code)
		if err != nil {
			return errors.New(login.Explain(err))
		}
		return nil
	}
	pasted := false
	err = talk.Page(setup.Question{Prompt: "Sign in: " + login.Label(), Note: todo, URL: link, Paste: "what the page gives you, or the address it ends at", PasteSecret: secret}, wait, func(code string) error {
		pasted = true
		return complete(code)
	})
	if err != nil {
		return err
	}
	if !pasted {
		talk.Doing("Finishing the sign-in")
		if err := complete(came); err != nil {
			return err
		}
	}
	if len(done.Choices) == 0 {
		return nil
	}
	options := make([]setup.Option, len(done.Choices))
	for i, choice := range done.Choices {
		options[i] = setup.Option{ID: fmt.Sprint(i), Label: choice.Label}
	}
	picked, err := talk.Choose("Which account?", "", options)
	if err != nil {
		return err
	}
	for i, choice := range done.Choices {
		if fmt.Sprint(i) == picked {
			_, err = choice.Pick(ctx)
		}
	}
	return err
}

// lead is the model that leads, by the settings.
func (d Deps) lead() string {
	slots, err := d.Config.Chains()
	if err != nil {
		return ""
	}
	for _, slot := range slots {
		if slot.Name == spec.Primary.String() && len(slot.List) > 0 {
			return slot.List[0]
		}
	}
	return ""
}

func (d Deps) primary() setup.Task {
	return setup.Task{
		ID: Primary, Title: "Main model", Required: true,
		Why:   "The model that talks to you, plans and decides. Pick your strongest; cheaper ones can do the legwork later.",
		Check: func(context.Context) (bool, string) { lead := d.lead(); return lead != "", lead },
		Run: func(ctx context.Context, talk *setup.Talk) error {
			if len(d.ready()) == 0 {
				if err := d.addProvider(ctx, talk); err != nil {
					return err
				}
			}
			return d.pickPrimary(ctx, talk)
		},
	}
}

func (d Deps) pickPrimary(ctx context.Context, talk *setup.Talk) error {
	talk.Doing("Looking up your models")
	models, err := d.Config.Catalog(ctx)
	if err != nil {
		return fmt.Errorf("look up your models: %w", err)
	}
	if len(models) == 0 {
		return errors.New("your providers offer no models; check the account or add another one")
	}
	options := make([]setup.Option, len(models))
	for i, model := range models {
		label := model.Name
		if label == "" {
			label = model.ID
		}
		options[i] = setup.Option{ID: model.ID, Label: label, Note: llm.ProviderLabel(model.Provider)}
	}
	picked, err := talk.Choose("Which model should lead?", "It talks to you, plans and decides. /model changes it any time.", options)
	if err != nil {
		return err
	}
	return d.Config.SetChain(spec.Primary.String(), []string{picked})
}

func (d Deps) gitHub() setup.Task {
	return setup.Task{
		ID: GitHub, Title: "GitHub",
		Why: "To clone your private repositories, push, and open pull requests.",
		Check: func(ctx context.Context) (bool, string) {
			token, ok := d.GitHub.Token(ctx)
			if !ok {
				return false, ""
			}
			account, err := d.GitHub.Whose(ctx, token)
			if errors.Is(err, github.ErrRefused) {
				return false, "GitHub no longer accepts the sign-in"
			}
			if err != nil {
				return true, "signed in"
			}
			return true, "signed in as " + account.Login
		},
		Run: func(ctx context.Context, talk *setup.Talk) error {
			if d.GitHub.Client() != "" {
				const browser, token = "browser", "token"
				way, err := talk.Choose("How do you want to sign in to GitHub?", "", []setup.Option{
					{ID: browser, Label: "In the browser", Note: "the quick way"},
					{ID: token, Label: "With a token", Note: "only for the repositories you pick"},
				})
				if err != nil {
					return err
				}
				if way == browser {
					return d.gitHubInBrowser(ctx, talk)
				}
			}
			return talk.Page(setup.Question{
				Prompt: "Make a token for endmin", URL: github.NewTokenURL,
				Note:  "The page is filled in: pick the repositories endmin may work on, create the token and paste it here.",
				Paste: "the token", PasteSecret: true,
			}, nil, func(token string) error {
				_, err := d.GitHub.Keep(ctx, token)
				return err
			})
		},
	}
}

func (d Deps) gitHubInBrowser(ctx context.Context, talk *setup.Talk) error {
	talk.Doing("Asking GitHub for a code")
	login, err := d.GitHub.Login(ctx)
	if err != nil {
		return err
	}
	return talk.Page(setup.Question{
		Prompt: "Sign in to GitHub", URL: login.Page, Code: login.Code,
		Note: "Enter this code on the page. This goes on by itself once you did.",
	}, login.Wait, nil)
}

// gitConfig is the user's git setting; empty when it is not set.
func gitConfig(ctx context.Context, name string) string {
	out, err := exec.CommandContext(ctx, "git", "config", "--global", name).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func setGitConfig(ctx context.Context, name, value string) error {
	return exec.CommandContext(ctx, "git", "config", "--global", name, strings.TrimSpace(value)).Run()
}

func (d Deps) identity() setup.Task {
	return setup.Task{
		ID: Identity, Title: "Your name on commits",
		Why: "Git puts a name and an address on every commit.",
		Check: func(ctx context.Context) (bool, string) {
			name, email := gitConfig(ctx, "user.name"), gitConfig(ctx, "user.email")
			if name == "" || email == "" {
				return false, ""
			}
			return true, name + " <" + email + ">"
		},
		Run: func(ctx context.Context, talk *setup.Talk) error {
			name, email := gitConfig(ctx, "user.name"), gitConfig(ctx, "user.email")
			if token, ok := d.GitHub.Token(ctx); ok && (name == "" || email == "") {
				if account, err := d.GitHub.Whose(ctx, token); err == nil {
					if name == "" {
						name = account.Name
					}
					if name == "" {
						name = account.Login
					}
					if email == "" {
						email = account.Email()
					}
				}
			}
			given, err := talk.Ask(setup.Question{Kind: setup.Text, Prompt: "Your name", Note: "As it should read on your commits.", Default: name}, notEmpty)
			if err != nil {
				return err
			}
			address, err := talk.Ask(setup.Question{Kind: setup.Text, Prompt: "Your email address", Note: "Anyone who sees your commits can see it.", Default: email}, func(answer string) error {
				if !strings.Contains(answer, "@") {
					return errors.New("that is not an email address")
				}
				return nil
			})
			if err != nil {
				return err
			}
			return errors.Join(setGitConfig(ctx, "user.name", given), setGitConfig(ctx, "user.email", address))
		},
	}
}

func notEmpty(answer string) error {
	if strings.TrimSpace(answer) == "" {
		return errors.New("this cannot be empty")
	}
	return nil
}

func (d Deps) tailscale() setup.Task {
	return setup.Task{
		ID: Tailscale, Title: "Your other devices",
		Why: "With Tailscale you use endmin, and open what it builds, from your phone or laptop anywhere, and nobody else can.",
		Check: func(context.Context) (bool, string) {
			up, name, _ := d.Tailnet.Status()
			if !up {
				return false, ""
			}
			return true, "at " + name
		},
		Run: func(ctx context.Context, talk *setup.Talk) error {
			talk.Doing("Joining your tailnet")
			if err := d.Tailnet.Enable(); err != nil {
				return err
			}
			link := ""
			err := until(ctx, time.Minute, func() bool {
				up, _, login := d.Tailnet.Status()
				link = login
				return up || login != ""
			})
			if err != nil {
				return errors.New("Tailscale does not answer; check this machine's connection")
			}
			if up, _, _ := d.Tailnet.Status(); up {
				return nil
			}
			return talk.Page(setup.Question{
				Prompt: "Let endmin into your tailnet", URL: link,
				Note: "Sign in, or create a free account, and approve this machine. Then install Tailscale on your other devices, with the same account.",
			}, func(ctx context.Context) error {
				return until(ctx, 0, func() bool { up, _, _ := d.Tailnet.Status(); return up })
			}, nil)
		},
	}
}

// until waits for ok, for at most limit unless that is zero.
func until(ctx context.Context, limit time.Duration, ok func() bool) error {
	if limit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, limit)
		defer cancel()
	}
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for !ok() {
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (d Deps) search() setup.Task {
	return setup.Task{
		ID: Search, Title: "Web search",
		Why: "Lets every model look things up with Brave Search, whatever its provider offers.",
		Check: func(context.Context) (bool, string) {
			_, ok, err := d.Config.Store.Secret(settings.SecretBrave)
			return err == nil && ok, ""
		},
		Run: func(_ context.Context, talk *setup.Talk) error {
			_, err := talk.Ask(setup.Question{
				Kind: setup.Secret, Prompt: "Brave Search API key", URL: "https://api-dashboard.search.brave.com/app/keys",
				Note: "Create a key on the page and paste it here.",
			}, func(key string) error {
				if err := notEmpty(key); err != nil {
					return err
				}
				return d.Config.Store.SetSecret(settings.SecretBrave, strings.TrimSpace(key))
			})
			return err
		},
	}
}

func (d Deps) startup() setup.Task {
	return setup.Task{
		ID: Startup, Title: "Always on",
		Why:   "Starts endmin with this machine, so your runs go on and your devices reach it without opening a terminal here first.",
		Check: func(context.Context) (bool, string) { return d.Startup(), "" },
		Run: func(ctx context.Context, talk *setup.Talk) error {
			talk.Doing("Setting it up")
			return d.Install(ctx)
		},
	}
}
