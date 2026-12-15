package settings

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestAuthCodeURL(t *testing.T) {
	creds := AgyCredentials{ClientID: "client-id", Secrets: []string{"secret"}}
	pending, err := NewAgyPending(time.Now(), time.Minute)
	if err != nil {
		t.Fatalf("new pending: %v", err)
	}
	raw := AgyAuthCodeURL(creds, pending)
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse the auth url: %v", err)
	}
	if parsed.Scheme != "https" || parsed.Host != "accounts.google.com" || parsed.Path != "/o/oauth2/auth" {
		t.Fatalf("auth url = %q", raw)
	}
	query := parsed.Query()
	want := map[string]string{
		"access_type":           "offline",
		"client_id":             "client-id",
		"code_challenge_method": "S256",
		"prompt":                "consent",
		"redirect_uri":          AgyRedirectURL,
		"response_type":         "code",
		"scope":                 strings.Join(AgyScopes, " "),
		"state":                 pending.State,
	}
	for key, value := range want {
		if got := query.Get(key); got != value {
			t.Errorf("query %s = %q, want %q", key, got, value)
		}
	}
	challenge := sha256.Sum256([]byte(pending.Verifier))
	if got := query.Get("code_challenge"); got != base64.RawURLEncoding.EncodeToString(challenge[:]) {
		t.Fatalf("code challenge = %q", got)
	}
}

func TestNormalizeCode(t *testing.T) {
	long := strings.Repeat("a", maxCodeLength+1)
	cases := []struct {
		name      string
		input     string
		wantState string
		want      string
		wantErr   error
	}{
		{name: "bare", input: " 4/0abc ", want: "4/0abc"},
		{name: "url", input: "https://antigravity.google/oauth-callback?code=4/0abc&state=st", wantState: "st", want: "4/0abc"},
		{name: "query", input: "code=4/0abc&state=st", wantState: "st", want: "4/0abc"},
		{name: "state mismatch", input: "code=4/0abc&state=other", wantState: "st", wantErr: ErrAgyStateMismatch},
		{name: "url state mismatch", input: "https://antigravity.google/oauth-callback?code=4/0abc&state=other", wantState: "st", wantErr: ErrAgyStateMismatch},
		{name: "error param", input: "error=access_denied&state=st", wantState: "st"},
		{name: "empty", input: "  "},
		{name: "missing code", input: "https://antigravity.google/oauth-callback?state=st", wantState: "st"},
		{name: "too long", input: long, wantErr: errCodeTooLong},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, err := AgyNormalizeCode(tc.input, tc.wantState)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("error = %v, want %v", err, tc.wantErr)
				}
				assertNoSecret(t, err)
				return
			}
			if tc.want == "" {
				if err == nil {
					t.Fatalf("expected an error, got code %q", code)
				}
				assertNoSecret(t, err)
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if code != tc.want {
				t.Fatalf("code = %q, want %q", code, tc.want)
			}
		})
	}
}

func TestNormalizeCodeErrorNamesOnlyCode(t *testing.T) {
	_, err := AgyNormalizeCode("error=access_denied&error_description=very-sensitive-value", "st")
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "access_denied") {
		t.Fatalf("error = %q", err)
	}
	if strings.Contains(err.Error(), "very-sensitive-value") {
		t.Fatalf("the error leaked the description: %q", err)
	}
}

func TestExchangeSuccess(t *testing.T) {
	var received url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		received = r.PostForm
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"access_token":"access-token-value","token_type":"","refresh_token":"refresh-token-value","expires_in":1800,"id_token":"header.payload.sig"}`)
	}))
	defer server.Close()
	creds := AgyCredentials{ClientID: "client-id", Secrets: []string{"secret-value"}}.WithTokenURL(server.URL)
	before := time.Now()
	token, err := AgyExchange(context.Background(), server.Client(), creds, "code-value", "verifier-value")
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	if received.Get("grant_type") != "authorization_code" || received.Get("code") != "code-value" ||
		received.Get("code_verifier") != "verifier-value" || received.Get("client_id") != "client-id" ||
		received.Get("client_secret") != "secret-value" || received.Get("redirect_uri") != AgyRedirectURL {
		t.Fatalf("form = %v", received)
	}
	if token.Token.AccessToken != "access-token-value" || token.Token.RefreshToken != "refresh-token-value" {
		t.Fatalf("token = %+v", token.Token)
	}
	if token.Token.TokenType != "Bearer" {
		t.Fatalf("token type = %q", token.Token.TokenType)
	}
	if token.AuthMethod != AgyAuthMethod || token.IDToken != "header.payload.sig" {
		t.Fatalf("token file = %+v", token)
	}
	if token.Token.Expiry.Before(before.Add(1799*time.Second)) || token.Token.Expiry.After(time.Now().Add(1801*time.Second)) {
		t.Fatalf("expiry = %v", token.Token.Expiry)
	}
}

func TestTokenFileMarshal(t *testing.T) {
	expiry := time.Date(2026, time.January, 2, 3, 4, 5, 6, time.UTC)
	data, err := AgyTokenFile{
		Token: AgyToken{
			AccessToken:  "access",
			TokenType:    "Bearer",
			RefreshToken: "refresh",
			Expiry:       expiry,
		},
		AuthMethod: AgyAuthMethod,
		IDToken:    "id",
	}.Marshal()
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	text := string(data)
	if !strings.HasSuffix(text, "\n") {
		t.Fatalf("the token file does not end with a newline: %q", text)
	}
	if !strings.Contains(text, "\n  \"token\": {") {
		t.Fatalf("the token file is not indented with two spaces: %q", text)
	}
	var decoded struct {
		Token      map[string]json.RawMessage `json:"token"`
		AuthMethod string                     `json:"auth_method"`
		IDToken    string                     `json:"id_token"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, key := range []string{"access_token", "token_type", "refresh_token", "expiry"} {
		if _, ok := decoded.Token[key]; !ok {
			t.Fatalf("missing token key %q in %s", key, text)
		}
	}
	if decoded.AuthMethod != AgyAuthMethod || decoded.IDToken != "id" {
		t.Fatalf("decoded = %+v", decoded)
	}
	if !strings.Contains(text, expiry.Format(time.RFC3339Nano)) {
		t.Fatalf("expiry is not RFC3339Nano: %s", text)
	}
}

func TestExchangeRetriesNextSecret(t *testing.T) {
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		seen = append(seen, r.PostForm.Get("client_secret"))
		w.Header().Set("Content-Type", "application/json")
		if r.PostForm.Get("client_secret") != "second-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = fmt.Fprint(w, `{"error":"invalid_client"}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"access_token":"access","refresh_token":"refresh","expires_in":60}`)
	}))
	defer server.Close()
	creds := AgyCredentials{ClientID: "client-id", Secrets: []string{"first-secret", "second-secret"}}.WithTokenURL(server.URL)
	if _, err := AgyExchange(context.Background(), server.Client(), creds, "code", "verifier"); err != nil {
		t.Fatalf("exchange: %v", err)
	}
	if len(seen) != 2 || seen[0] != "first-secret" || seen[1] != "second-secret" {
		t.Fatalf("secrets tried = %v", seen)
	}
}

func TestExchangeDoesNotRetryOtherErrors(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"error":"invalid_request"}`)
	}))
	defer server.Close()
	creds := AgyCredentials{ClientID: "client-id", Secrets: []string{"one", "two"}}.WithTokenURL(server.URL)
	if _, err := AgyExchange(context.Background(), server.Client(), creds, "code", "verifier"); err == nil {
		t.Fatal("expected an error")
	}
	if calls != 1 {
		t.Fatalf("calls = %d", calls)
	}
}

func TestExchangeCodeRejected(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprint(w, `{"error":"invalid_grant"}`)
	}))
	defer server.Close()
	creds := AgyCredentials{ClientID: "client-id", Secrets: []string{"secret"}}.WithTokenURL(server.URL)
	_, err := AgyExchange(context.Background(), server.Client(), creds, "code-value", "verifier")
	if !errors.Is(err, ErrAgyCodeRejected) {
		t.Fatalf("error = %v", err)
	}
	assertNoSecret(t, err)
}

func TestExchangeMissingRefreshToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"access_token":"access-token-value"}`)
	}))
	defer server.Close()
	creds := AgyCredentials{ClientID: "client-id", Secrets: []string{"secret"}}.WithTokenURL(server.URL)
	_, err := AgyExchange(context.Background(), server.Client(), creds, "code-value", "verifier")
	if !errors.Is(err, ErrAgyNoRefreshToken) {
		t.Fatalf("error = %v", err)
	}
	assertNoSecret(t, err)
}

func TestExchangeErrorsHideSecrets(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{name: "oauth error", status: http.StatusBadRequest, body: `{"error":"invalid_request","error_description":"code-value secret-value"}`},
		{name: "http status", status: http.StatusBadGateway, body: `upstream said code-value and secret-value`},
		{name: "invalid json", status: http.StatusOK, body: `{"access_token":`},
		{name: "missing access token", status: http.StatusOK, body: `{"refresh_token":"refresh-token-value"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			creds := AgyCredentials{ClientID: "client-id", Secrets: []string{"secret-value"}}.WithTokenURL(server.URL)
			_, err := AgyExchange(context.Background(), server.Client(), creds, "code-value", "verifier-value")
			if err == nil {
				t.Fatal("expected an error")
			}
			assertNoSecret(t, err)
		})
	}
}

func TestExchangeEmptySecrets(t *testing.T) {
	creds := AgyCredentials{ClientID: "client-id"}
	_, err := AgyExchange(context.Background(), http.DefaultClient, creds, "code", "verifier")
	if !errors.Is(err, ErrAgyUnavailable) {
		t.Fatalf("error = %v", err)
	}
}

func TestEmail(t *testing.T) {
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"email":"user@example.test"}`))
	if got := AgyEmail("header." + payload + ".signature"); got != "user@example.test" {
		t.Fatalf("email = %q", got)
	}
	for _, value := range []string{"", "header", "header.%%%.signature", "header." + base64.RawURLEncoding.EncodeToString([]byte("not json")) + ".sig"} {
		if got := AgyEmail(value); got != "" {
			t.Fatalf("Email(%q) = %q", value, got)
		}
	}
}

func TestNewPending(t *testing.T) {
	now := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	first, err := NewAgyPending(now, 10*time.Minute)
	if err != nil {
		t.Fatalf("new pending: %v", err)
	}
	second, err := NewAgyPending(now, 10*time.Minute)
	if err != nil {
		t.Fatalf("new pending: %v", err)
	}
	if first.State == second.State || first.Verifier == second.Verifier {
		t.Fatal("the pending values are not random")
	}
	if len(first.State) < 40 || len(first.Verifier) < 40 {
		t.Fatalf("pending = %+v", first)
	}
	if !first.Expires.Equal(now.Add(10 * time.Minute)) {
		t.Fatalf("expires = %v", first.Expires)
	}
	if first.Expired(now) || !first.Expired(now.Add(11*time.Minute)) {
		t.Fatalf("expiry check is wrong")
	}
}

func assertNoSecret(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		return
	}
	text := err.Error()
	for _, secret := range []string{"code-value", "verifier-value", "secret-value", "access-token-value", "refresh-token-value"} {
		if strings.Contains(text, secret) {
			t.Fatalf("the error leaked %q: %q", secret, text)
		}
	}
}
