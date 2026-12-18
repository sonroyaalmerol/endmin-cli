package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/oauth"
	"golang.org/x/oauth2"
)

const (
	authorizeEndpoint = "https://claude.ai/oauth/authorize"
	tokenEndpoint     = "https://console.anthropic.com/v1/oauth/token"
	redirectURI       = "https://console.anthropic.com/oauth/code/callback"
	clientID          = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
	oauthScope        = "org:create_api_key user:profile user:inference"
	maxTokenBody      = 1 << 20
)

var (
	// ErrOtherSignIn says the code belongs to another attempt to sign in.
	ErrOtherSignIn = errors.New("anthropic: this belongs to a different sign-in")
	// ErrDenied says the user or Anthropic turned the sign-in down.
	ErrDenied = errors.New("anthropic: the sign-in was turned down")
)

// Doer sends HTTP requests.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// OAuth is an OAuth client of Anthropic's Claude subscription sign-in. It has
// no secret, as an app on a user's machine could not keep one.
type OAuth struct {
	Doer Doer
	// TokenURL is where codes and refresh tokens become tokens; empty is
	// Anthropic's.
	TokenURL string
	Now      func() time.Time
}

// SignIn is one attempt to sign in with the browser.
type SignIn struct {
	oauth           OAuth
	state, verifier string
}

// Start begins a sign-in. There is no local listener: the user pastes the code
// the callback page shows back into Complete.
func (o OAuth) Start() (*SignIn, string) {
	verifier := oauth2.GenerateVerifier()
	query := url.Values{
		"code":                  {"true"},
		"client_id":             {clientID},
		"response_type":         {"code"},
		"redirect_uri":          {redirectURI},
		"scope":                 {oauthScope},
		"code_challenge":        {oauth2.S256ChallengeFromVerifier(verifier)},
		"code_challenge_method": {"S256"},
		"state":                 {verifier},
	}
	return &SignIn{oauth: o, state: verifier, verifier: verifier}, authorizeEndpoint + "?" + query.Encode()
}

type exchangeBody struct {
	GrantType    string `json:"grant_type"`
	Code         string `json:"code"`
	State        string `json:"state"`
	ClientID     string `json:"client_id"`
	RedirectURI  string `json:"redirect_uri"`
	CodeVerifier string `json:"code_verifier"`
}

type refreshBody struct {
	GrantType    string `json:"grant_type"`
	RefreshToken string `json:"refresh_token"`
	ClientID     string `json:"client_id"`
}

type tokenReply struct {
	AccessToken  string          `json:"access_token"`
	RefreshToken string          `json:"refresh_token"`
	ExpiresIn    int64           `json:"expires_in"`
	Error        json.RawMessage `json:"error"`
}

// splitPastedCode accepts CODE#STATE or a bare CODE and returns the two parts.
func splitPastedCode(pasted string) (code, state string) {
	code, state, ok := strings.Cut(pasted, "#")
	if !ok {
		return strings.TrimSpace(pasted), ""
	}
	return strings.TrimSpace(code), strings.TrimSpace(state)
}

// exchangeRequest builds the code exchange body. It is kept here so the shape
// Anthropic expects of the pasted code can be corrected in one place.
func exchangeRequest(pasted, attemptState, verifier string) (exchangeBody, error) {
	code, pastedState := splitPastedCode(pasted)
	if pastedState != "" && pastedState != attemptState {
		return exchangeBody{}, ErrOtherSignIn
	}
	if code == "" {
		return exchangeBody{}, fmt.Errorf("%w: there is no code in it", ErrDenied)
	}
	return exchangeBody{
		GrantType:    "authorization_code",
		Code:         code,
		State:        attemptState,
		ClientID:     clientID,
		RedirectURI:  redirectURI,
		CodeVerifier: verifier,
	}, nil
}

// Complete trades what the callback page showed for a grant.
func (s *SignIn) Complete(ctx context.Context, pasted string) (oauth.Grant, error) {
	body, err := exchangeRequest(strings.TrimSpace(pasted), s.state, s.verifier)
	if err != nil {
		return oauth.Grant{}, err
	}
	return s.oauth.token(ctx, body, "")
}

// Renew gets a new token for a grant.
func (o OAuth) Renew(ctx context.Context, g oauth.Grant) (oauth.Grant, error) {
	body := refreshBody{GrantType: "refresh_token", RefreshToken: g.Refresh, ClientID: clientID}
	renewed, err := o.token(ctx, body, g.Refresh)
	if err != nil {
		return oauth.Grant{}, err
	}
	renewed.Client = g.Client
	return renewed, nil
}

func (o OAuth) token(ctx context.Context, body any, keepRefresh string) (oauth.Grant, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return oauth.Grant{}, fmt.Errorf("anthropic: sign in: %w", err)
	}
	endpoint := o.TokenURL
	if endpoint == "" {
		endpoint = tokenEndpoint
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return oauth.Grant{}, fmt.Errorf("anthropic: sign in: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	doer := o.Doer
	if doer == nil {
		doer = http.DefaultClient
	}
	resp, err := doer.Do(req)
	if err != nil {
		return oauth.Grant{}, fmt.Errorf("anthropic: could not reach the sign-in: %w", err)
	}
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxTokenBody+1))
	closeErr := resp.Body.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return oauth.Grant{}, fmt.Errorf("anthropic: could not read the sign-in answer: %w", err)
	}
	if len(data) > maxTokenBody {
		return oauth.Grant{}, errors.New("anthropic: the sign-in answer is too large")
	}
	var reply tokenReply
	parsed := json.Unmarshal(data, &reply) == nil
	if code := reply.errorCode(); code != "" {
		return oauth.Grant{}, refused(code)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return oauth.Grant{}, fmt.Errorf("anthropic: the sign-in endpoint returned HTTP %d", resp.StatusCode)
	}
	if !parsed {
		return oauth.Grant{}, errors.New("anthropic: the sign-in endpoint sent an unreadable answer")
	}
	if reply.AccessToken == "" {
		return oauth.Grant{}, errors.New("anthropic: the sign-in answer has no access token")
	}
	if reply.RefreshToken != "" {
		keepRefresh = reply.RefreshToken
	}
	now := time.Now
	if o.Now != nil {
		now = o.Now
	}
	return oauth.Grant{
		Access:  reply.AccessToken,
		Refresh: keepRefresh,
		Expires: now().Add(time.Duration(reply.ExpiresIn) * time.Second),
	}, nil
}

// errorCode reads the OAuth error field, which may be a bare string or an
// object carrying a code or type.
func (r tokenReply) errorCode() string {
	if len(r.Error) == 0 {
		return ""
	}
	var bare string
	if json.Unmarshal(r.Error, &bare) == nil {
		return bare
	}
	var shaped struct {
		Code  string `json:"code"`
		Type  string `json:"type"`
		Error string `json:"error"`
	}
	if json.Unmarshal(r.Error, &shaped) != nil {
		return ""
	}
	if shaped.Code != "" {
		return shaped.Code
	}
	if shaped.Type != "" {
		return shaped.Type
	}
	return shaped.Error
}

// refused maps a token endpoint error code without echoing the answer body,
// which may repeat what was sent.
func refused(code string) error {
	switch code {
	case "invalid_grant":
		return oauth.ErrEnded
	case "access_denied":
		return ErrDenied
	}
	return errors.New("anthropic: the sign-in endpoint refused the request")
}
