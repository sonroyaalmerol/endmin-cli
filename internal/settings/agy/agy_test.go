package agy

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func TestAuthCodeURL(t *testing.T) {
	creds := Credentials{ClientID: "client-id", Secrets: []string{"secret"}}
	pending, err := NewPending(time.Now(), time.Minute)
	if err != nil {
		t.Fatalf("new pending: %v", err)
	}
	raw := AuthCodeURL(creds, pending)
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
		"redirect_uri":          RedirectURL,
		"response_type":         "code",
		"scope":                 strings.Join(Scopes, " "),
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
		{name: "state mismatch", input: "code=4/0abc&state=other", wantState: "st", wantErr: ErrStateMismatch},
		{name: "url state mismatch", input: "https://antigravity.google/oauth-callback?code=4/0abc&state=other", wantState: "st", wantErr: ErrStateMismatch},
		{name: "error param", input: "error=access_denied&state=st", wantState: "st"},
		{name: "empty", input: "  "},
		{name: "missing code", input: "https://antigravity.google/oauth-callback?state=st", wantState: "st"},
		{name: "too long", input: long, wantErr: errCodeTooLong},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, err := NormalizeCode(tc.input, tc.wantState)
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
	_, err := NormalizeCode("error=access_denied&error_description=very-sensitive-value", "st")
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

func TestTokenFileMarshal(t *testing.T) {
	expiry := time.Date(2026, time.January, 2, 3, 4, 5, 6, time.UTC)
	data, err := TokenFile{
		Token: Token{
			AccessToken:  "access",
			TokenType:    "Bearer",
			RefreshToken: "refresh",
			Expiry:       expiry,
		},
		AuthMethod: AuthMethod,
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
	if decoded.AuthMethod != AuthMethod || decoded.IDToken != "id" {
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
	creds := Credentials{ClientID: "client-id", Secrets: []string{"first-secret", "second-secret"}}.WithTokenURL(server.URL)
	if _, err := Exchange(context.Background(), server.Client(), creds, "code", "verifier"); err != nil {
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
	creds := Credentials{ClientID: "client-id", Secrets: []string{"one", "two"}}.WithTokenURL(server.URL)
	if _, err := Exchange(context.Background(), server.Client(), creds, "code", "verifier"); err == nil {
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
	creds := Credentials{ClientID: "client-id", Secrets: []string{"secret"}}.WithTokenURL(server.URL)
	_, err := Exchange(context.Background(), server.Client(), creds, "code-value", "verifier")
	if !errors.Is(err, ErrCodeRejected) {
		t.Fatalf("error = %v", err)
	}
	assertNoSecret(t, err)
}

func TestExchangeMissingRefreshToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"access_token":"access-token-value"}`)
	}))
	defer server.Close()
	creds := Credentials{ClientID: "client-id", Secrets: []string{"secret"}}.WithTokenURL(server.URL)
	_, err := Exchange(context.Background(), server.Client(), creds, "code-value", "verifier")
	if !errors.Is(err, ErrNoRefreshToken) {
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
			creds := Credentials{ClientID: "client-id", Secrets: []string{"secret-value"}}.WithTokenURL(server.URL)
			_, err := Exchange(context.Background(), server.Client(), creds, "code-value", "verifier-value")
			if err == nil {
				t.Fatal("expected an error")
			}
			assertNoSecret(t, err)
		})
	}
}

func TestExchangeEmptySecrets(t *testing.T) {
	creds := Credentials{ClientID: "client-id"}
	_, err := Exchange(context.Background(), http.DefaultClient, creds, "code", "verifier")
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("error = %v", err)
	}
}

func TestEmail(t *testing.T) {
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"email":"user@example.test"}`))
	if got := Email("header." + payload + ".signature"); got != "user@example.test" {
		t.Fatalf("email = %q", got)
	}
	for _, value := range []string{"", "header", "header.%%%.signature", "header." + base64.RawURLEncoding.EncodeToString([]byte("not json")) + ".sig"} {
		if got := Email(value); got != "" {
			t.Fatalf("Email(%q) = %q", value, got)
		}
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

func TestAgyErrorMessage(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{ErrStateMismatch, "This code belongs to a different sign-in attempt"},
		{ErrCodeRejected, "Google rejected the code (expired or already used)"},
		{ErrUnavailable, "Google sign-in is not configured; set ENDMIN_ANTIGRAVITY_CLIENT_SECRET"},
		{ErrNoRefreshToken, "Google did not return a refresh token; sign in again"},
		{ErrSignInUnavailable, "antigravity sign-in is not available"},
		{fmt.Errorf("%w: %w", ErrNetwork, errors.New("dial")), "Could not reach Google"},
		{errors.New("configops: paste the antigravity token first"), "paste the antigravity token first"},
		{errors.New("other"), "other"},
	}
	for _, tc := range cases {
		if got := ErrorMessage(tc.err); got != tc.want {
			t.Fatalf("ErrorMessage(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

func writeFile(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(path, data, 0o700); err != nil {
		t.Fatalf("write the file: %v", err)
	}
	return path
}

func TestDiscoverFindsClientIDAndSecret(t *testing.T) {
	path := writeFile(t, []byte("prefix "+ConsumerClientID+" then some bytes "+testkit.AgySecret+" suffix"))
	source := NewSource("", "", path)
	creds, err := source.Credentials()
	if err != nil {
		t.Fatalf("credentials: %v", err)
	}
	if creds.ClientID != ConsumerClientID {
		t.Fatalf("client id = %q", creds.ClientID)
	}
	if len(creds.Secrets) != 1 || creds.Secrets[0] != testkit.AgySecret {
		t.Fatalf("secrets = %v", creds.Secrets)
	}
}

func TestDiscoverFollowsShellWrapper(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "lib", "agy")
	if err := os.MkdirAll(filepath.Dir(real), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(real, []byte("bin "+ConsumerClientID+" x "+testkit.AgySecret), 0o700); err != nil {
		t.Fatalf("write the binary: %v", err)
	}
	wrapper := filepath.Join(dir, "agy")
	script := "#!/bin/sh\nexport AGY_CLI_DISABLE_AUTO_UPDATE=1\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatalf("write the wrapper: %v", err)
	}
	creds, err := NewSource("", "", wrapper).Credentials()
	if err != nil {
		t.Fatalf("credentials: %v", err)
	}
	if len(creds.Secrets) != 1 || creds.Secrets[0] != testkit.AgySecret {
		t.Fatalf("secrets = %v", creds.Secrets)
	}
}

// TestDiscoverFollowsCmdShim covers the npm/yarn launcher form Windows users
// get: a `.cmd` shim that points at the real binary through `%~dp0` rather than
// a `#!` shebang.
func TestDiscoverFollowsCmdShim(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "lib", "agy.exe")
	if err := os.MkdirAll(filepath.Dir(real), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(real, []byte("bin "+ConsumerClientID+" x "+testkit.AgySecret), 0o700); err != nil {
		t.Fatalf("write the binary: %v", err)
	}
	shim := filepath.Join(dir, "agy.cmd")
	script := "@echo off\r\n\"%~dp0lib\\agy.exe\" %*\r\n"
	if err := os.WriteFile(shim, []byte(script), 0o700); err != nil {
		t.Fatalf("write the shim: %v", err)
	}
	creds, err := NewSource("", "", shim).Credentials()
	if err != nil {
		t.Fatalf("credentials: %v", err)
	}
	if len(creds.Secrets) != 1 || creds.Secrets[0] != testkit.AgySecret {
		t.Fatalf("secrets = %v", creds.Secrets)
	}
}

// TestDiscoverFollowsPowerShellShim covers `.ps1` launchers, which reach their
// payload through `$PSScriptRoot` and the `&` call operator.
func TestDiscoverFollowsPowerShellShim(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "lib", "agy.exe")
	if err := os.MkdirAll(filepath.Dir(real), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(real, []byte("bin "+ConsumerClientID+" x "+testkit.AgySecret), 0o700); err != nil {
		t.Fatalf("write the binary: %v", err)
	}
	shim := filepath.Join(dir, "agy.ps1")
	script := "#!/usr/bin/env pwsh\r\n& \"$PSScriptRoot/lib/agy.exe\" @args\r\n"
	if err := os.WriteFile(shim, []byte(script), 0o700); err != nil {
		t.Fatalf("write the shim: %v", err)
	}
	creds, err := NewSource("", "", shim).Credentials()
	if err != nil {
		t.Fatalf("credentials: %v", err)
	}
	if len(creds.Secrets) != 1 || creds.Secrets[0] != testkit.AgySecret {
		t.Fatalf("secrets = %v", creds.Secrets)
	}
}

func TestWrapperTargetRejectsVariables(t *testing.T) {
	path := writeFile(t, []byte("#!/bin/sh\nexec \"$HOME/agy\" \"$@\"\n"))
	if got := wrapperTarget(path); got != "" {
		t.Fatalf("target = %q", got)
	}
}

func TestDiscoverFindsSecretAcrossChunkBoundary(t *testing.T) {
	prefix := make([]byte, scanChunk-10)
	for i := range prefix {
		prefix[i] = 'a'
	}
	data := append(prefix, []byte(testkit.AgySecret+"tail")...)
	path := writeFile(t, data)
	creds, err := NewSource("", "", path).Credentials()
	if err != nil {
		t.Fatalf("credentials: %v", err)
	}
	if len(creds.Secrets) != 1 || creds.Secrets[0] != testkit.AgySecret {
		t.Fatalf("secrets = %v", creds.Secrets)
	}
}

func TestDiscoverCapsSecrets(t *testing.T) {
	var builder strings.Builder
	builder.WriteString(ConsumerClientID)
	for i := range 5 {
		builder.WriteString(strings.Repeat("x", 20))
		builder.WriteString("GOCSPX-" + strings.Repeat(string(rune('a'+i)), 28))
	}
	path := writeFile(t, []byte(builder.String()))
	creds, err := NewSource("", "", path).Credentials()
	if err != nil {
		t.Fatalf("credentials: %v", err)
	}
	if len(creds.Secrets) != 3 {
		t.Fatalf("secrets = %v", creds.Secrets)
	}
}

func TestDiscoverOrdersByDistance(t *testing.T) {
	far := "GOCSPX-" + strings.Repeat("f", 28)
	near := "GOCSPX-" + strings.Repeat("n", 28)
	content := strings.Repeat("x", 600) + far + strings.Repeat("x", 600) + ConsumerClientID + near
	path := writeFile(t, []byte(content))
	creds, err := NewSource("", "", path).Credentials()
	if err != nil {
		t.Fatalf("credentials: %v", err)
	}
	if len(creds.Secrets) != 2 || creds.Secrets[0] != near || creds.Secrets[1] != far {
		t.Fatalf("secrets = %v", creds.Secrets)
	}
}

func TestDiscoverUnavailable(t *testing.T) {
	path := writeFile(t, []byte("no credentials here"))
	_, err := NewSource("", "", path).Credentials()
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("error = %v", err)
	}
	if _, err := NewSource("", "", filepath.Join(t.TempDir(), "missing")).Credentials(); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("error = %v", err)
	}
	dir := t.TempDir()
	if _, err := NewSource("", "", dir).Credentials(); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("error = %v", err)
	}
	for _, name := range []string{"PATH", "HOME", "USERPROFILE", "LOCALAPPDATA"} {
		t.Setenv(name, t.TempDir())
	}
	if _, err := NewSource("", "", "").Credentials(); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("error = %v", err)
	}
}

func TestNewSourceExplicitSecretSkipsScan(t *testing.T) {
	source := NewSource("client-id", "explicit-secret", filepath.Join(t.TempDir(), "missing"))
	creds, err := source.Credentials()
	if err != nil {
		t.Fatalf("credentials: %v", err)
	}
	if creds.ClientID != "client-id" || len(creds.Secrets) != 1 || creds.Secrets[0] != "explicit-secret" {
		t.Fatalf("credentials = %+v", creds)
	}
}

func TestNewStaticSource(t *testing.T) {
	want := Credentials{ClientID: "client-id", Secrets: []string{"secret"}}
	creds, err := NewStaticSource(want).Credentials()
	if err != nil {
		t.Fatalf("credentials: %v", err)
	}
	if creds.ClientID != want.ClientID || len(creds.Secrets) != 1 || creds.Secrets[0] != want.Secrets[0] {
		t.Fatalf("credentials = %+v", creds)
	}
	if _, err := (*Source)(nil).Credentials(); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("error = %v", err)
	}
}

func TestRankSecrets(t *testing.T) {
	candidates := []secretCandidate{
		{value: "far", offset: 9000},
		{value: "near", offset: 1100},
		{value: "known", offset: 8000, known: true},
	}
	ids := []int64{1000}
	got := rankSecrets(candidates, ids, true, 3)
	if len(got) != 3 || got[0] != "known" || got[1] != "near" || got[2] != "far" {
		t.Fatalf("known-first order = %v", got)
	}
	got = rankSecrets(candidates, ids, false, 2)
	if len(got) != 2 || got[0] != "near" || got[1] != "known" {
		t.Fatalf("distance order = %v", got)
	}
	got = rankSecrets(candidates, nil, false, 3)
	if len(got) != 3 || got[0] != "near" || got[1] != "known" || got[2] != "far" {
		t.Fatalf("offset order = %v", got)
	}
}

func TestParseDownloadBaseURLSchemeGate(t *testing.T) {
	script := []byte("#!/bin/sh\nexport DOWNLOAD_BASE_URL=\"http://mirror.example.test/cli\"\n")
	if got := parseDownloadBaseURL(script, false); got != "" {
		t.Fatalf("base = %q, want the cleartext mirror refused on an https host", got)
	}
	if got, want := parseDownloadBaseURL(script, true), "http://mirror.example.test/cli"; got != want {
		t.Fatalf("base = %q, want %q", got, want)
	}

	secure := []byte("DOWNLOAD_BASE_URL=https://mirror.example.test/cli/\n")
	if got, want := parseDownloadBaseURL(secure, false), "https://mirror.example.test/cli"; got != want {
		t.Fatalf("base = %q, want %q with the trailing slash trimmed", got, want)
	}

	for _, body := range []string{
		"#!/bin/sh\n",
		"DOWNLOAD_BASE_URL=ftp://mirror.example.test/cli\n",
		"DOWNLOAD_BASE_URL=/relative/path\n",
		"DOWNLOAD_BASE_URL=\"\"\n",
	} {
		if got := parseDownloadBaseURL([]byte(body), true); got != "" {
			t.Fatalf("base(%q) = %q, want no base", body, got)
		}
	}
}

func TestRecordFailureStateDefaultsZeroRetryBase(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	state := updateState{}
	(&InstallManager{}).recordFailureState(&state, now, 0, 24*time.Hour, slog.Default())
	if !state.NextRetryAt.Equal(now.Add(DefaultRetryInterval)) {
		t.Fatalf("next retry = %v, want %v so a zero base still waits the default interval", state.NextRetryAt, now.Add(DefaultRetryInterval))
	}
}

func TestValidateScriptRejectsHostileBodies(t *testing.T) {
	cases := []struct {
		name        string
		scriptURL   string
		contentType string
		body        string
		want        string
	}{
		{name: "empty", scriptURL: "https://x.test/install.sh", body: "   \n"},
		{name: "nul", scriptURL: "https://x.test/install.sh", body: "#!/bin/sh\x00"},
		{name: "html type", scriptURL: "https://x.test/install.sh", contentType: "text/html; charset=utf-8", body: "#!/bin/sh\n"},
		{name: "xhtml type", scriptURL: "https://x.test/install.sh", contentType: "application/xhtml+xml", body: "#!/bin/sh\n"},
		{name: "json type", scriptURL: "https://x.test/install.sh", contentType: "application/json", body: "#!/bin/sh\n"},
		{name: "xml type", scriptURL: "https://x.test/install.sh", contentType: "application/xml", body: "#!/bin/sh\n"},
		{name: "doctype", scriptURL: "https://x.test/install.sh", body: "<!DOCTYPE html>"},
		{name: "html", scriptURL: "https://x.test/install.sh", body: "<HTML><body>x</body></HTML>"},
		{name: "head", scriptURL: "https://x.test/install.sh", body: "  <head>"},
		{name: "body", scriptURL: "https://x.test/install.sh", body: "<body>"},
		{name: "xml decl", scriptURL: "https://x.test/install.sh", body: "<?XML version=\"1.0\"?>"},
		{name: "no shebang", scriptURL: "https://x.test/install.sh", body: "echo hi\n"},
		{name: "python shebang", scriptURL: "https://x.test/install.sh", body: "#!/usr/bin/python\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateScript(tc.scriptURL, tc.contentType, []byte(tc.body)); err == nil {
				t.Fatalf("validateScript(%q) = nil, want a rejection", tc.body)
			}
		})
	}

	if err := validateScript("https://x.test/install.sh", "text/plain", []byte("#!/bin/bash\necho hi\n")); err != nil {
		t.Fatalf("a valid bash script was rejected: %v", err)
	}
	if err := validateScript("https://x.test/install.ps1", "", []byte("Write-Output 'hi'\n")); err != nil {
		t.Fatalf("a valid ps1 script was rejected: %v", err)
	}
}

func TestPlatformKeyNames(t *testing.T) {
	cases := []struct {
		goos   string
		goarch string
		musl   bool
		want   string
		ok     bool
	}{
		{goos: "linux", goarch: "amd64", want: "linux_amd64", ok: true},
		{goos: "linux", goarch: "arm64", musl: true, want: "linux_arm64_musl", ok: true},
		{goos: "darwin", goarch: "arm64", want: "darwin_arm64", ok: true},
		{goos: "windows", goarch: "amd64", want: "windows_amd64", ok: true},
		{goos: "linux", goarch: "386"},
		{goos: "freebsd", goarch: "amd64"},
	}
	for _, tc := range cases {
		got, ok := platformKey(tc.goos, tc.goarch, tc.musl)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("platformKey(%q, %q, %v) = %q, %v, want %q, %v", tc.goos, tc.goarch, tc.musl, got, ok, tc.want, tc.ok)
		}
	}
}

func TestSafeArchiveName(t *testing.T) {
	for _, name := range []string{"antigravity", "release/antigravity", "agy.exe"} {
		if !safeArchiveName(strings.ReplaceAll(name, `\`, "/")) {
			t.Fatalf("safeArchiveName(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"", "/etc/passwd", "../agy", "release/../../agy", `C:\agy.exe`} {
		if safeArchiveName(strings.ReplaceAll(name, `\`, "/")) {
			t.Fatalf("safeArchiveName(%q) = true, want false", name)
		}
	}
}
