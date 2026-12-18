package steps

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/auth/github"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/setup"
)

// askFor is how long git waits for the user to sign in.
const askFor = 5 * time.Minute

// Credentials sign git in to its remotes. What is missing the user is asked
// for, there and then, while git waits.
type Credentials struct {
	Engine *setup.Engine
	GitHub *github.GitHub
	Store  *settings.Store
}

// Known is how to sign in to host, without asking.
func (c *Credentials) Known(ctx context.Context, host string) (user, password string, ok bool) {
	if host == github.Host {
		token, ok := c.GitHub.Token(ctx)
		return "x-access-token", token, ok
	}
	kept, ok, err := c.Store.Secret(settings.GitSecretName(host))
	if err != nil || !ok {
		return "", "", false
	}
	user, password, ok = strings.Cut(kept, "\n")
	return user, password, ok
}

// Get is how to sign in to host for repository, asking the user when that
// is not known.
func (c *Credentials) Get(ctx context.Context, host, repository string) (user, password string, err error) {
	host = strings.ToLower(strings.TrimSpace(host))
	if err := settings.CheckGitHost(host); err != nil {
		return "", "", err
	}
	if user, password, ok := c.Known(ctx, host); ok {
		return user, password, nil
	}
	step, where := GitHub, "GitHub"
	if host != github.Host {
		step, where = gitStep+host, host
		c.Engine.Add(c.host(host))
	}
	why := "git needs to sign in to " + where
	if repository = strings.TrimSuffix(strings.Trim(repository, "/"), ".git"); repository != "" {
		why += " for " + repository
	}
	ctx, cancel := context.WithTimeout(ctx, askFor)
	defer cancel()
	if err := c.Engine.Need(ctx, step, why); err != nil {
		return "", "", err
	}
	user, password, ok := c.Known(ctx, host)
	if !ok {
		return "", "", fmt.Errorf("nobody is signed in to %s", where)
	}
	return user, password, nil
}

// SignIn is the token for GitHub's API. Without one the user is asked to sign
// in, because why.
func (c *Credentials) SignIn(ctx context.Context, why string) (string, error) {
	if token, ok := c.GitHub.Token(ctx); ok {
		return token, nil
	}
	ctx, cancel := context.WithTimeout(ctx, askFor)
	defer cancel()
	if err := c.Engine.Need(ctx, GitHub, why); err != nil {
		return "", err
	}
	token, ok := c.GitHub.Token(ctx)
	if !ok {
		return "", errors.New("nobody is signed in to GitHub")
	}
	return token, nil
}

// Call asks GitHub's API as the user, who is asked to sign in when needed.
func (c *Credentials) Call(ctx context.Context, why, method, path string, body []byte) (github.Answer, error) {
	token, err := c.SignIn(ctx, why)
	if err != nil {
		return github.Answer{}, err
	}
	answer, err := c.GitHub.Call(ctx, token, method, path, body)
	if !errors.Is(err, github.ErrRefused) {
		return answer, err
	}
	// The sign-in ended: once more with a new one.
	if err := c.Refused(ctx, github.Host, token); err != nil {
		return answer, err
	}
	if token, err = c.SignIn(ctx, why); err != nil {
		return answer, err
	}
	return c.GitHub.Call(ctx, token, method, path, body)
}

// Refused forgets a sign-in host turned down, so that it is asked for anew.
func (c *Credentials) Refused(ctx context.Context, host, password string) error {
	host = strings.ToLower(strings.TrimSpace(host))
	var err error
	if host == github.Host {
		err = c.GitHub.Refused(password)
	} else if _, kept, ok := c.Known(ctx, host); ok && kept == password {
		err = c.Store.DeleteSecret(settings.GitSecretName(host))
	}
	c.Engine.Check(ctx)
	return err
}

const gitStep = "git:"

// host is the step that signs in to a git host other than GitHub.
func (c *Credentials) host(host string) setup.Task {
	return setup.Task{
		ID: gitStep + host, Title: host,
		Why: "To clone from and push to " + host + ".",
		Check: func(ctx context.Context) (bool, string) {
			user, _, ok := c.Known(ctx, host)
			return ok, user
		},
		Run: func(_ context.Context, talk *setup.Talk) error {
			user, err := talk.Ask(setup.Question{Kind: setup.Text, Prompt: "Your user name at " + host}, notEmpty)
			if err != nil {
				return err
			}
			_, err = talk.Ask(setup.Question{
				Kind: setup.Secret, Prompt: "Your access token at " + host,
				Note: "Make one in your account's settings there, allowed to read and write repositories. A password works where the server takes one.",
			}, func(token string) error {
				if err := notEmpty(token); err != nil {
					return err
				}
				if strings.Contains(user, "\n") {
					return errors.New("that is no user name")
				}
				return c.Store.SetSecret(settings.GitSecretName(host), strings.TrimSpace(user)+"\n"+strings.TrimSpace(token))
			})
			return err
		},
	}
}
