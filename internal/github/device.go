package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

// ClientID is endmin's OAuth app at GitHub, with which users sign in by a
// code. It is public, not a secret. It is empty until the project registers
// one, at https://github.com/settings/applications/new with "Enable Device
// Flow" ticked; the github.client_id setting names another.
const ClientID = ""

// scopes are what endmin works with: repositories, their workflows, and
// which organizations the user is in.
const scopes = "repo workflow read:org"

// Client is the OAuth app to sign in with; empty when there is none.
func (g *GitHub) Client() string {
	if id, err := g.Store.String("github.client_id"); err == nil && strings.TrimSpace(id) != "" {
		return strings.TrimSpace(id)
	}
	return ClientID
}

// Login is a sign-in by a code: Code is to be typed at Page.
type Login struct {
	Code, Page string

	g        *GitHub
	client   string
	device   string
	interval time.Duration
	ends     time.Time
}

var (
	// ErrTooLate is a sign-in nobody finished.
	ErrTooLate = errors.New("the code was not used in time; start again for a new one")
	// ErrDenied is a user who said no on GitHub's page.
	ErrDenied = errors.New("the sign-in was turned down on GitHub's page")
)

func (g *GitHub) post(ctx context.Context, path string, form url.Values, out any) error {
	site := g.Site
	if site == "" {
		site = "https://" + Host
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, site+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, body, err := g.do(req)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return &Failure{Status: resp.StatusCode, Message: why(body)}
	}
	return json.Unmarshal(body, out)
}

// Login begins a sign-in by a code.
func (g *GitHub) Login(ctx context.Context) (*Login, error) {
	client := g.Client()
	if client == "" {
		return nil, errors.New("there is no OAuth app to sign in with")
	}
	var said struct {
		Device   string `json:"device_code"`
		Code     string `json:"user_code"`
		Page     string `json:"verification_uri"`
		Expires  int    `json:"expires_in"`
		Interval int    `json:"interval"`
		Error    string `json:"error_description"`
	}
	if err := g.post(ctx, "/login/device/code", url.Values{"client_id": {client}, "scope": {scopes}}, &said); err != nil {
		return nil, err
	}
	if said.Device == "" || said.Code == "" {
		return nil, fmt.Errorf("GitHub gave no code: %s", said.Error)
	}
	return &Login{
		Code: said.Code, Page: said.Page, g: g, client: client, device: said.Device,
		interval: time.Duration(said.Interval) * time.Second,
		ends:     time.Now().Add(time.Duration(said.Expires) * time.Second),
	}, nil
}

// Wait returns once the user entered the code, with the sign-in kept.
func (l *Login) Wait(ctx context.Context) error {
	for {
		timer := time.NewTimer(l.interval)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
		if time.Now().After(l.ends) {
			return ErrTooLate
		}
		var said struct {
			Token    string `json:"access_token"`
			Error    string `json:"error"`
			Why      string `json:"error_description"`
			Interval int    `json:"interval"`
		}
		err := l.g.post(ctx, "/login/oauth/access_token", url.Values{
			"client_id": {l.client}, "device_code": {l.device}, "grant_type": {"urn:ietf:params:oauth:grant-type:device_code"},
		}, &said)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			continue // a connection that dropped for a moment
		}
		switch said.Error {
		case "":
			return l.g.Store.SetSecret(settings.SecretGitHub, said.Token)
		case "authorization_pending":
		case "slow_down":
			l.interval = max(l.interval+5*time.Second, time.Duration(said.Interval)*time.Second)
		case "expired_token":
			return ErrTooLate
		case "access_denied":
			return ErrDenied
		default:
			return fmt.Errorf("GitHub: %s", said.Why)
		}
	}
}
