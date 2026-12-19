package agy

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const (
	ConsumerClientID = "1071006060591-tmhssin2h21lcre235vtolojh4g403ep.apps.googleusercontent.com"
	AuthURL          = "https://accounts.google.com/o/oauth2/auth"
	TokenURL         = "https://oauth2.googleapis.com/token"
	RedirectURL      = "https://antigravity.google/oauth-callback"
	AuthMethod       = "consumer"

	maxCodeLength = 2 << 10
	maxBodyBytes  = 1 << 20
	pendingBytes  = 32
)

var (
	ErrUnavailable    = errors.New("agyoauth: the google sign-in is not configured on this server")
	ErrCodeRejected   = errors.New("agyoauth: google rejected the code (expired or already used)")
	ErrStateMismatch  = errors.New("agyoauth: the code belongs to a different sign-in attempt")
	ErrNoRefreshToken = errors.New("agyoauth: google did not return a refresh token; sign in again")

	errCodeMissing   = errors.New("agyoauth: paste the code shown after signing in")
	errCodeTooLong   = errors.New("agyoauth: the code is too long")
	errTokenRequest  = errors.New("agyoauth: the token request failed")
	errTokenResponse = errors.New("agyoauth: the token endpoint returned an invalid response")
)

var Scopes = []string{
	"https://www.googleapis.com/auth/cloud-platform",
	"https://www.googleapis.com/auth/userinfo.email",
	"https://www.googleapis.com/auth/userinfo.profile",
	"https://www.googleapis.com/auth/cclog",
	"https://www.googleapis.com/auth/experimentsandconfigs",
	"https://www.googleapis.com/auth/aicode",
	"openid",
}

type Credentials struct {
	ClientID string
	Secrets  []string

	tokenURL string
}

func (c Credentials) WithTokenURL(u string) Credentials {
	c.tokenURL = strings.TrimSpace(u)
	return c
}

type Pending struct {
	State    string
	Verifier string
	Expires  time.Time
}

func (p Pending) Expired(now time.Time) bool {
	return !now.Before(p.Expires)
}

func NewPending(now time.Time, ttl time.Duration) (Pending, error) {
	state, err := randomToken()
	if err != nil {
		return Pending{}, err
	}
	verifier, err := randomToken()
	if err != nil {
		return Pending{}, err
	}
	return Pending{State: state, Verifier: verifier, Expires: now.Add(ttl)}, nil
}

func randomToken() (string, error) {
	data := make([]byte, pendingBytes)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func AuthCodeURL(creds Credentials, p Pending) string {
	challenge := sha256.Sum256([]byte(p.Verifier))
	query := url.Values{
		"access_type":           {"offline"},
		"client_id":             {creds.ClientID},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
		"prompt":                {"consent"},
		"redirect_uri":          {RedirectURL},
		"response_type":         {"code"},
		"scope":                 {strings.Join(Scopes, " ")},
		"state":                 {p.State},
	}
	return AuthURL + "?" + query.Encode()
}

func NormalizeCode(input, wantState string) (string, error) {
	value := strings.TrimSpace(input)
	if value == "" {
		return "", errCodeMissing
	}
	if len(value) > maxCodeLength {
		return "", errCodeTooLong
	}
	code := value
	state := ""
	lower := strings.ToLower(value)
	switch {
	case strings.HasPrefix(lower, "https://"), strings.HasPrefix(lower, "http://"):
		parsed, err := url.Parse(value)
		if err != nil {
			return "", errCodeMissing
		}
		code, state, err = codeFromQuery(parsed.Query())
		if err != nil {
			return "", err
		}
	case strings.Contains(value, "="):
		query, err := url.ParseQuery(value)
		if err != nil {
			return "", errCodeMissing
		}
		code, state, err = codeFromQuery(query)
		if err != nil {
			return "", err
		}
	}
	code = strings.TrimSpace(code)
	if code == "" {
		return "", errCodeMissing
	}
	if len(code) > maxCodeLength {
		return "", errCodeTooLong
	}
	if state != "" && subtle.ConstantTimeCompare([]byte(state), []byte(wantState)) != 1 {
		return "", ErrStateMismatch
	}
	return code, nil
}

func codeFromQuery(query url.Values) (string, string, error) {
	if code := strings.TrimSpace(query.Get("error")); code != "" {
		return "", "", oauthError(code)
	}
	return query.Get("code"), query.Get("state"), nil
}

type Token struct {
	AccessToken  string    `json:"access_token"`
	TokenType    string    `json:"token_type"`
	RefreshToken string    `json:"refresh_token"`
	Expiry       time.Time `json:"expiry"`
}

type TokenFile struct {
	Token      Token  `json:"token"`
	AuthMethod string `json:"auth_method"`
	IDToken    string `json:"id_token,omitempty"`
}

func (t TokenFile) Marshal() ([]byte, error) {
	data, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func TokenEmail(raw []byte) string {
	var token TokenFile
	if json.Unmarshal(raw, &token) != nil {
		return ""
	}
	return Email(token.IDToken)
}

func Email(idToken string) string {
	parts := strings.Split(strings.TrimSpace(idToken), ".")
	if len(parts) < 2 || parts[1] == "" {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Email string `json:"email"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return ""
	}
	return strings.TrimSpace(claims.Email)
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	IDToken      string `json:"id_token"`
	Error        string `json:"error"`
}

func Exchange(ctx context.Context, doer spec.Doer, creds Credentials, code, verifier string) (TokenFile, error) {
	if doer == nil {
		return TokenFile{}, errors.New("agyoauth: the http client is required")
	}
	if strings.TrimSpace(creds.ClientID) == "" {
		return TokenFile{}, errors.New("agyoauth: the client id is missing")
	}
	if len(creds.Secrets) == 0 {
		return TokenFile{}, ErrUnavailable
	}
	endpoint := creds.tokenURL
	if endpoint == "" {
		endpoint = TokenURL
	}
	var lastCode string
	for index, secret := range creds.Secrets {
		token, oauthCode, retry, err := exchangeOnce(ctx, doer, endpoint, creds.ClientID, secret, code, verifier)
		if err != nil {
			return TokenFile{}, err
		}
		if oauthCode == "" {
			return token, nil
		}
		if retry && index+1 < len(creds.Secrets) {
			lastCode = oauthCode
			continue
		}
		return TokenFile{}, oauthError(oauthCode)
	}
	return TokenFile{}, oauthError(lastCode)
}

func exchangeOnce(ctx context.Context, doer spec.Doer, endpoint, clientID, secret, code, verifier string) (TokenFile, string, bool, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {verifier},
		"client_id":     {clientID},
		"client_secret": {secret},
		"redirect_uri":  {RedirectURL},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return TokenFile{}, "", false, errTokenRequest
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := doer.Do(req)
	if err != nil {
		return TokenFile{}, "", false, fmt.Errorf("%w: %v", errTokenRequest, err)
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	closeErr := resp.Body.Close()
	if readErr != nil || closeErr != nil {
		return TokenFile{}, "", false, errTokenResponse
	}
	var payload tokenResponse
	parsed := json.Unmarshal(body, &payload) == nil
	if payload.Error != "" {
		switch payload.Error {
		case "invalid_client", "unauthorized_client":
			return TokenFile{}, payload.Error, true, nil
		case "invalid_grant":
			return TokenFile{}, payload.Error, false, nil
		default:
			return TokenFile{}, payload.Error, false, nil
		}
	}
	if resp.StatusCode != http.StatusOK {
		return TokenFile{}, "", false, fmt.Errorf("agyoauth: the token endpoint returned HTTP %d", resp.StatusCode)
	}
	if !parsed {
		return TokenFile{}, "", false, errTokenResponse
	}
	if payload.AccessToken == "" {
		return TokenFile{}, "", false, errTokenResponse
	}
	if payload.RefreshToken == "" {
		return TokenFile{}, "", false, ErrNoRefreshToken
	}
	tokenType := strings.TrimSpace(payload.TokenType)
	if tokenType == "" {
		tokenType = "Bearer"
	}
	expiresIn := payload.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 3600
	}
	now := time.Now()
	return TokenFile{
		Token: Token{
			AccessToken:  payload.AccessToken,
			TokenType:    tokenType,
			RefreshToken: payload.RefreshToken,
			Expiry:       now.Add(time.Duration(expiresIn) * time.Second),
		},
		AuthMethod: AuthMethod,
		IDToken:    payload.IDToken,
	}, "", false, nil
}

func oauthError(code string) error {
	switch code {
	case "invalid_grant":
		return ErrCodeRejected
	case "":
		return errors.New("agyoauth: google rejected the sign-in")
	}
	return fmt.Errorf("agyoauth: google responded %q", code)
}

const (
	LoginTTL     = 10 * time.Minute
	ExchangeWait = 20 * time.Second
	MaxToken     = 64 * 1024
)

var (
	ErrSignInUnavailable = errors.New("configops: antigravity sign-in is not available")
	ErrNetwork           = errors.New("configops: could not reach Google")
	ErrInstallFailed     = errors.New("configops: could not install agy")
)

func TokenPath(home string) string {
	return filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token")
}

func ErrorMessage(err error) string {
	switch {
	case errors.Is(err, ErrStateMismatch):
		return "This code belongs to a different sign-in attempt"
	case errors.Is(err, ErrCodeRejected):
		return "Google rejected the code (expired or already used)"
	case errors.Is(err, ErrUnavailable):
		return "Google sign-in is not configured; set ENDMIN_ANTIGRAVITY_CLIENT_SECRET"
	case errors.Is(err, ErrNoRefreshToken):
		return "Google did not return a refresh token; sign in again"
	case errors.Is(err, ErrSignInUnavailable):
		return "antigravity sign-in is not available"
	case errors.Is(err, ErrNetwork):
		return "Could not reach Google"
	case errors.Is(err, ErrInstallFailed):
		return "Could not install agy for the sign-in: install it, then sign in again"
	default:
		return strings.TrimPrefix(err.Error(), "configops: ")
	}
}

func WrapExchange(err error) error {
	for _, sentinel := range []error{ErrStateMismatch, ErrCodeRejected, ErrUnavailable, ErrNoRefreshToken} {
		if errors.Is(err, sentinel) {
			return err
		}
	}
	return fmt.Errorf("%w: %w", ErrNetwork, err)
}
