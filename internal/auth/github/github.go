// Package github signs the user in to GitHub and speaks its API, on its own:
// nothing has to be installed. Where GitHub's program gh is here and signed
// in already, its sign-in does too.
package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// Host is GitHub's host.
const Host = "github.com"

// NewTokenURL is GitHub's page for a new token, filled in with what endmin
// works with: the user only looks it over.
const NewTokenURL = "https://github.com/settings/personal-access-tokens/new?name=endmin&description=endmin+on+your+machine&contents=write&pull_requests=write&issues=write&workflows=write&actions=read"

// Account is who is signed in.
type Account struct {
	Login string `json:"login"`
	Name  string `json:"name"`
	ID    int64  `json:"id"`
}

// Email is the address GitHub gives every account, which shows no other.
func (a Account) Email() string {
	return fmt.Sprintf("%d+%s@users.noreply.github.com", a.ID, a.Login)
}

// GitHub knows how the user is signed in.
type GitHub struct {
	Store *settings.Store
	// Program is gh, whose sign-in is used when there is one; empty finds it.
	Program string
	// API and Site are where GitHub answers; empty is its own.
	API, Site string
	Doer      spec.Doer

	mu      sync.Mutex
	account Account
	of      string // the token account belongs to
	// missed is when GitHub could not be asked last.
	missed time.Time
	token  string
	at     time.Time
}

// ErrRefused is a token GitHub does not know.
var ErrRefused = errors.New("GitHub does not accept this token")

// ErrAway is GitHub that could not be asked a moment ago.
var ErrAway = errors.New("GitHub could not be reached a moment ago")

func (g *GitHub) program() (string, bool) {
	name := g.Program
	if name == "" {
		name = "gh"
	}
	path, err := exec.LookPath(name)
	return path, err == nil
}

const tokenFor = 20 * time.Second

// Token is what signs in to GitHub: the one kept here, the one in the
// environment, or gh's.
func (g *GitHub) Token(ctx context.Context) (string, bool) {
	if g.Store != nil {
		if token, ok, err := g.Store.Secret(settings.SecretGitHub); err == nil && ok {
			return token, true
		}
	}
	for _, name := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		if token := strings.TrimSpace(os.Getenv(name)); token != "" {
			return token, true
		}
	}
	path, ok := g.program()
	if !ok {
		return "", false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if time.Since(g.at) < tokenFor {
		return g.token, g.token != ""
	}
	out, err := exec.CommandContext(ctx, path, "auth", "token", "--hostname", Host).Output()
	if ctx.Err() != nil {
		return "", false
	}
	g.token, g.at = "", time.Now()
	if err == nil {
		g.token = strings.TrimSpace(string(out))
	}
	return g.token, g.token != ""
}

// Forget has the next Token look again.
func (g *GitHub) Forget() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.at = time.Time{}
}

// Whose asks GitHub whose token it is, once for each.
func (g *GitHub) Whose(ctx context.Context, token string) (Account, error) {
	g.mu.Lock()
	if g.of == token && g.account.Login != "" {
		defer g.mu.Unlock()
		return g.account, nil
	}
	missed := g.missed
	g.mu.Unlock()
	if time.Since(missed) < tokenFor {
		return Account{}, ErrAway
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	answer, err := g.Call(ctx, token, http.MethodGet, "/user", nil)
	if err != nil {
		if !errors.Is(err, ErrRefused) {
			g.mu.Lock()
			g.missed = time.Now()
			g.mu.Unlock()
		}
		return Account{}, err
	}
	var account Account
	if err := json.Unmarshal(answer.Body, &account); err != nil {
		return Account{}, err
	}
	g.mu.Lock()
	g.account, g.of = account, token
	g.mu.Unlock()
	return account, nil
}

// Keep keeps a token the user made, when GitHub knows it.
func (g *GitHub) Keep(ctx context.Context, token string) (Account, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return Account{}, errors.New("there is no token in it")
	}
	g.mu.Lock()
	g.missed = time.Time{}
	g.mu.Unlock()
	account, err := g.Whose(ctx, token)
	if err != nil {
		return Account{}, err
	}
	return account, g.Store.SetSecret(settings.SecretGitHub, token)
}

// Refused drops the kept token when it is the one GitHub turned down.
func (g *GitHub) Refused(token string) error {
	g.mu.Lock()
	g.at, g.of = time.Time{}, ""
	g.mu.Unlock()
	kept, ok, err := g.Store.Secret(settings.SecretGitHub)
	if err != nil || !ok || kept != token {
		return err
	}
	return g.Store.DeleteSecret(settings.SecretGitHub)
}
