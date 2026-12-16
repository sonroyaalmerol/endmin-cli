package cloudflare

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
)

const (
	authURL  = "https://dash.cloudflare.com/oauth2/auth"
	tokenURL = "https://dash.cloudflare.com/oauth2/token"
	newToken = "https://dash.cloudflare.com/"

	callbackAddress = "localhost:8977"
	// CallbackURL is the redirect URL an OAuth client for endmin needs.
	CallbackURL = "http://" + callbackAddress + "/callback"

	// workersAI is the permission Workers AI Read, which has no short name.
	workersAI = "a92d2450e05d4e7bb7d0a64968f83d11"
)

// Scopes are what an OAuth client for endmin has to allow, for models and for
// work on the account.
var Scopes = strings.Fields(`offline_access ai.read account-settings.read zone.read zone-settings.write dns.write firewall-services.write
cache.purge page-rules.write argotunnel.read workers-scripts.read workers-routes.read workers-r2.read workers-kv-storage.read d1.read page.read`)

type permission struct {
	Key  string `json:"key"`
	Type string `json:"type"`
}

var (
	forModels = []permission{{workersAI, "read"}, {"account_settings", "read"}}
	forOps    = append(forModels[:len(forModels):len(forModels)],
		permission{"zone", "read"}, permission{"zone_settings", "edit"}, permission{"dns", "edit"}, permission{"firewall_services", "edit"},
		permission{"cache", "purge"}, permission{"page_rules", "edit"}, permission{"ssl_and_certificates", "read"}, permission{"analytics", "read"},
		permission{"workers_scripts", "read"}, permission{"workers_routes", "read"}, permission{"workers_r2", "read"}, permission{"workers_kv_storage", "read"},
		permission{"d1", "read"}, permission{"page", "read"}, permission{"access", "read"}, permission{"teams", "read"})
)

// TokenURL is the page that makes a token, with what endmin needs filled in:
// for models, or for work on the account as well.
func TokenURL(ops bool) (string, error) {
	want := forModels
	if ops {
		want = forOps
	}
	keys, err := json.Marshal(want)
	if err != nil {
		return "", err
	}
	return newToken + "?to=/:account/api-tokens&permissionGroupKeys=" + url.QueryEscape(string(keys)) + "&name=endmin", nil
}

var (
	// ErrOtherSignIn says the code is of another attempt to sign in.
	ErrOtherSignIn = errors.New("cloudflare: this belongs to a different sign-in")
	// ErrDenied says the user or Cloudflare said no.
	ErrDenied = errors.New("cloudflare: the sign-in was turned down")
	// ErrEnded says a sign-in can no longer be renewed.
	ErrEnded = errors.New("cloudflare: the sign-in has ended")
)

// Grant is a sign-in in the browser.
type Grant struct {
	Client  string    `json:"client"`
	Access  string    `json:"access"`
	Refresh string    `json:"refresh"`
	Expires time.Time `json:"expires"`
}

// OAuth is an OAuth client of Cloudflare. It has no secret, as an app on a
// user's machine could not keep one.
type OAuth struct {
	Client string
	Scopes []string
	Doer   Doer
	// TokenURL is where codes become tokens; empty is Cloudflare's.
	TokenURL string
}

type transport struct{ doer Doer }

func (t transport) RoundTrip(req *http.Request) (*http.Response, error) { return t.doer.Do(req) }

func (o OAuth) config(ctx context.Context) (context.Context, *oauth2.Config) {
	if o.Doer != nil {
		ctx = context.WithValue(ctx, oauth2.HTTPClient, &http.Client{Transport: transport{o.Doer}})
	}
	endpoint := o.TokenURL
	if endpoint == "" {
		endpoint = tokenURL
	}
	return ctx, &oauth2.Config{
		ClientID: o.Client, Scopes: o.Scopes, RedirectURL: CallbackURL,
		Endpoint: oauth2.Endpoint{AuthURL: authURL, TokenURL: endpoint, AuthStyle: oauth2.AuthStyleInParams},
	}
}

// SignIn is one attempt to sign in with the browser.
type SignIn struct {
	oauth           OAuth
	state, verifier string
	listener        net.Listener
}

// Start begins a sign-in. It listens for the browser to come back; where it
// cannot, the user brings the address the browser ended at.
func (o OAuth) Start(ctx context.Context) (*SignIn, string) {
	s := &SignIn{oauth: o, state: oauth2.GenerateVerifier(), verifier: oauth2.GenerateVerifier()}
	var lc net.ListenConfig
	if listener, err := lc.Listen(ctx, "tcp", callbackAddress); err == nil {
		s.listener = listener
	}
	_, cfg := o.config(ctx)
	return s, cfg.AuthCodeURL(s.state, oauth2.S256ChallengeOption(s.verifier))
}

// Wait is what the browser came back with: the address it was sent to. It
// waits for it until ctx ends, and for good where it cannot listen.
func (s *SignIn) Wait(ctx context.Context) (came string, err error) {
	if s.listener == nil {
		<-ctx.Done()
		return "", ctx.Err()
	}
	back := make(chan string, 1)
	server := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/callback" || r.URL.Query().Get("state") != s.state {
				http.NotFound(w, r)
				return
			}
			text := "Signed in to Cloudflare. You can close this page and go back to endmin."
			if r.URL.Query().Get("code") == "" {
				text = "Cloudflare did not sign you in. Go back to endmin to see why."
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			if _, err := fmt.Fprintln(w, text); err != nil {
				return
			}
			select {
			case back <- r.URL.String():
			default:
			}
		}),
	}
	var wait sync.WaitGroup
	wait.Go(func() {
		if serveErr := server.Serve(s.listener); !errors.Is(serveErr, http.ErrServerClosed) {
			err = serveErr
		}
	})
	defer wait.Wait()
	select {
	case came = <-back:
		// Let the page reach the browser.
		closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		return came, ignoreLate(server.Shutdown(closing))
	case <-ctx.Done():
		return "", errors.Join(ctx.Err(), server.Close())
	}
}

func ignoreLate(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return nil
	}
	return err
}

// Finish trades what the browser came back with, its address or only the
// code in it, for a grant.
func (s *SignIn) Finish(ctx context.Context, came string) (Grant, error) {
	code := strings.TrimSpace(came)
	if at, err := url.Parse(code); err == nil && at.RawQuery != "" {
		back := at.Query()
		if back.Get("state") != s.state {
			return Grant{}, ErrOtherSignIn
		}
		if why := back.Get("error"); why != "" {
			return Grant{}, fmt.Errorf("%w: %s", ErrDenied, strings.TrimSpace(why+" "+back.Get("error_description")))
		}
		code = back.Get("code")
	}
	if code == "" {
		return Grant{}, fmt.Errorf("%w: there is no code in it", ErrDenied)
	}
	ctx, cfg := s.oauth.config(ctx)
	token, err := cfg.Exchange(ctx, code, oauth2.VerifierOption(s.verifier))
	if err != nil {
		return Grant{}, refused(err)
	}
	return s.oauth.grant(token, ""), nil
}

// Renew gets a new token for a grant. The old one is used up with it.
func (o OAuth) Renew(ctx context.Context, g Grant) (Grant, error) {
	o.Client = g.Client
	ctx, cfg := o.config(ctx)
	token, err := cfg.TokenSource(ctx, &oauth2.Token{RefreshToken: g.Refresh}).Token()
	if err != nil {
		return Grant{}, refused(err)
	}
	return o.grant(token, g.Refresh), nil
}

func (o OAuth) grant(token *oauth2.Token, refresh string) Grant {
	if token.RefreshToken != "" {
		refresh = token.RefreshToken
	}
	expires := token.Expiry
	if expires.IsZero() {
		expires = time.Now().Add(time.Hour)
	}
	return Grant{Client: o.Client, Access: token.AccessToken, Refresh: refresh, Expires: expires}
}

// refused words an error of the token endpoint without its body, which may
// repeat what was sent.
func refused(err error) error {
	var answer *oauth2.RetrieveError
	if !errors.As(err, &answer) {
		return fmt.Errorf("cloudflare: sign in: %w", err)
	}
	if answer.ErrorCode == "invalid_grant" {
		return ErrEnded
	}
	why := answer.ErrorCode
	if why == "" && answer.Response != nil {
		why = answer.Response.Status
	}
	return fmt.Errorf("%w: %s", ErrDenied, why)
}
