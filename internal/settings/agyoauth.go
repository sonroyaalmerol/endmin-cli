package settings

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
	"strings"
	"time"
)

const (
	AgyConsumerClientID = "1071006060591-tmhssin2h21lcre235vtolojh4g403ep.apps.googleusercontent.com"
	AgyAuthURL          = "https://accounts.google.com/o/oauth2/auth"
	AgyTokenURL         = "https://oauth2.googleapis.com/token"
	AgyRedirectURL      = "https://antigravity.google/oauth-callback"
	AgyAuthMethod       = "consumer"

	maxCodeLength = 2 << 10
	maxBodyBytes  = 1 << 20
	pendingBytes  = 32
)

var (
	ErrAgyUnavailable    = errors.New("agyoauth: the google sign-in is not configured on this server")
	ErrAgyCodeRejected   = errors.New("agyoauth: google rejected the code (expired or already used)")
	ErrAgyStateMismatch  = errors.New("agyoauth: the code belongs to a different sign-in attempt")
	ErrAgyNoRefreshToken = errors.New("agyoauth: google did not return a refresh token; sign in again")

	errCodeMissing   = errors.New("agyoauth: paste the code shown after signing in")
	errCodeTooLong   = errors.New("agyoauth: the code is too long")
	errTokenRequest  = errors.New("agyoauth: the token request failed")
	errTokenResponse = errors.New("agyoauth: the token endpoint returned an invalid response")
)

var AgyScopes = []string{
	"https://www.googleapis.com/auth/cloud-platform",
	"https://www.googleapis.com/auth/userinfo.email",
	"https://www.googleapis.com/auth/userinfo.profile",
	"https://www.googleapis.com/auth/cclog",
	"https://www.googleapis.com/auth/experimentsandconfigs",
	"https://www.googleapis.com/auth/aicode",
	"openid",
}

type AgyDoer interface {
	Do(*http.Request) (*http.Response, error)
}

type AgyCredentials struct {
	ClientID string
	Secrets  []string

	tokenURL string
}

func (c AgyCredentials) WithTokenURL(u string) AgyCredentials {
	c.tokenURL = strings.TrimSpace(u)
	return c
}

type AgyPending struct {
	State    string
	Verifier string
	Expires  time.Time
}

func (p AgyPending) Expired(now time.Time) bool {
	return !now.Before(p.Expires)
}

func NewAgyPending(now time.Time, ttl time.Duration) (AgyPending, error) {
	state, err := randomToken()
	if err != nil {
		return AgyPending{}, err
	}
	verifier, err := randomToken()
	if err != nil {
		return AgyPending{}, err
	}
	return AgyPending{State: state, Verifier: verifier, Expires: now.Add(ttl)}, nil
}

func randomToken() (string, error) {
	data := make([]byte, pendingBytes)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func AgyAuthCodeURL(creds AgyCredentials, p AgyPending) string {
	challenge := sha256.Sum256([]byte(p.Verifier))
	query := url.Values{
		"access_type":           {"offline"},
		"client_id":             {creds.ClientID},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
		"prompt":                {"consent"},
		"redirect_uri":          {AgyRedirectURL},
		"response_type":         {"code"},
		"scope":                 {strings.Join(AgyScopes, " ")},
		"state":                 {p.State},
	}
	return AgyAuthURL + "?" + query.Encode()
}

func AgyNormalizeCode(input, wantState string) (string, error) {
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
		return "", ErrAgyStateMismatch
	}
	return code, nil
}

func codeFromQuery(query url.Values) (string, string, error) {
	if code := strings.TrimSpace(query.Get("error")); code != "" {
		return "", "", oauthError(code)
	}
	return query.Get("code"), query.Get("state"), nil
}

type AgyToken struct {
	AccessToken  string    `json:"access_token"`
	TokenType    string    `json:"token_type"`
	RefreshToken string    `json:"refresh_token"`
	Expiry       time.Time `json:"expiry"`
}

type AgyTokenFile struct {
	Token      AgyToken `json:"token"`
	AuthMethod string   `json:"auth_method"`
	IDToken    string   `json:"id_token,omitempty"`
}

func (t AgyTokenFile) Marshal() ([]byte, error) {
	data, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func AgyEmail(idToken string) string {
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

func AgyExchange(ctx context.Context, doer AgyDoer, creds AgyCredentials, code, verifier string) (AgyTokenFile, error) {
	if doer == nil {
		return AgyTokenFile{}, errors.New("agyoauth: the http client is required")
	}
	if strings.TrimSpace(creds.ClientID) == "" {
		return AgyTokenFile{}, errors.New("agyoauth: the client id is missing")
	}
	if len(creds.Secrets) == 0 {
		return AgyTokenFile{}, ErrAgyUnavailable
	}
	endpoint := creds.tokenURL
	if endpoint == "" {
		endpoint = AgyTokenURL
	}
	var lastCode string
	for index, secret := range creds.Secrets {
		token, oauthCode, retry, err := exchangeOnce(ctx, doer, endpoint, creds.ClientID, secret, code, verifier)
		if err != nil {
			return AgyTokenFile{}, err
		}
		if oauthCode == "" {
			return token, nil
		}
		if retry && index+1 < len(creds.Secrets) {
			lastCode = oauthCode
			continue
		}
		return AgyTokenFile{}, oauthError(oauthCode)
	}
	return AgyTokenFile{}, oauthError(lastCode)
}

func exchangeOnce(ctx context.Context, doer AgyDoer, endpoint, clientID, secret, code, verifier string) (AgyTokenFile, string, bool, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {verifier},
		"client_id":     {clientID},
		"client_secret": {secret},
		"redirect_uri":  {AgyRedirectURL},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return AgyTokenFile{}, "", false, errTokenRequest
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := doer.Do(req)
	if err != nil {
		return AgyTokenFile{}, "", false, fmt.Errorf("%w: %v", errTokenRequest, err)
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	closeErr := resp.Body.Close()
	if readErr != nil || closeErr != nil {
		return AgyTokenFile{}, "", false, errTokenResponse
	}
	var payload tokenResponse
	parsed := json.Unmarshal(body, &payload) == nil
	if payload.Error != "" {
		switch payload.Error {
		case "invalid_client", "unauthorized_client":
			return AgyTokenFile{}, payload.Error, true, nil
		case "invalid_grant":
			return AgyTokenFile{}, payload.Error, false, nil
		default:
			return AgyTokenFile{}, payload.Error, false, nil
		}
	}
	if resp.StatusCode != http.StatusOK {
		return AgyTokenFile{}, "", false, fmt.Errorf("agyoauth: the token endpoint returned HTTP %d", resp.StatusCode)
	}
	if !parsed {
		return AgyTokenFile{}, "", false, errTokenResponse
	}
	if payload.AccessToken == "" {
		return AgyTokenFile{}, "", false, errTokenResponse
	}
	if payload.RefreshToken == "" {
		return AgyTokenFile{}, "", false, ErrAgyNoRefreshToken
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
	return AgyTokenFile{
		Token: AgyToken{
			AccessToken:  payload.AccessToken,
			TokenType:    tokenType,
			RefreshToken: payload.RefreshToken,
			Expiry:       now.Add(time.Duration(expiresIn) * time.Second),
		},
		AuthMethod: AgyAuthMethod,
		IDToken:    payload.IDToken,
	}, "", false, nil
}

func oauthError(code string) error {
	switch code {
	case "invalid_grant":
		return ErrAgyCodeRejected
	case "":
		return errors.New("agyoauth: google rejected the sign-in")
	}
	return fmt.Errorf("agyoauth: google responded %q", code)
}
