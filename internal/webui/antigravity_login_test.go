package webui

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

func newAntigravityLoginServer(t *testing.T, source *settings.AgySource) *Server {
	t.Helper()
	s, _, _ := newTenantServer(t, func(o *Options) {
		o.AntigravityOAuth = source
	})
	return s
}

func staticAntigravitySource(t *testing.T) *settings.AgySource {
	t.Helper()
	return settings.NewAgyStaticSource(settings.AgyCredentials{ClientID: "test-client", Secrets: []string{"test-secret"}})
}

func TestAntigravityLoginRedirectsWithState(t *testing.T) {
	s := newAntigravityLoginServer(t, staticAntigravitySource(t))
	rec := get(t, s, "/config/antigravity/login", nil)
	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302: %s", rec.Code, rec.Body.String())
	}
	location := rec.Header().Get("Location")
	if !strings.HasPrefix(location, "https://accounts.google.com/o/oauth2/auth?") {
		t.Fatalf("location = %q", location)
	}
	if !strings.Contains(location, "state=") || !strings.Contains(location, "code_challenge_method=S256") {
		t.Fatalf("location is missing the state or pkce challenge: %q", location)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("cache-control = %q", rec.Header().Get("Cache-Control"))
	}
	if rec.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("referrer-policy = %q", rec.Header().Get("Referrer-Policy"))
	}
	if s.agyPending == nil {
		t.Fatal("the pending login was not stored")
	}
	if len(s.agyPending.State) < 32 {
		t.Fatalf("state is too short: %q", s.agyPending.State)
	}
}

func TestAntigravityCardSignedInOffersReSignInForm(t *testing.T) {
	s := newAntigravityLoginServer(t, staticAntigravitySource(t))
	path := settings.AgyTokenPath(s.opts.Tenant.AntigravityHome)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(`{"token":{"access_token":"stored"}}`), 0o600); err != nil {
		t.Fatalf("write token: %v", err)
	}
	body := get(t, s, "/config", nil).Body.String()
	if !strings.Contains(body, "Sign in again") {
		t.Fatalf("signed-in card is missing the sign in again link: %s", body)
	}
	if !strings.Contains(body, `hx-post="/config/antigravity/login/complete"`) {
		t.Fatalf("signed-in card is missing the re-sign-in code form: %s", body)
	}
	if !strings.Contains(body, "Paste the new code") {
		t.Fatalf("signed-in card is missing the code input label: %s", body)
	}
}

func TestAntigravityCardHidesSignInAgainWhenUnavailable(t *testing.T) {
	s := newAntigravityLoginServer(t, nil)
	path := settings.AgyTokenPath(s.opts.Tenant.AntigravityHome)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(`{"token":{"access_token":"stored"}}`), 0o600); err != nil {
		t.Fatalf("write token: %v", err)
	}
	body := get(t, s, "/config", nil).Body.String()
	if strings.Contains(body, "Sign in again") {
		t.Fatal("the sign in again link renders while sign-in is unavailable")
	}
	if strings.Contains(body, `hx-post="/config/antigravity/login/complete"`) {
		t.Fatal("the re-sign-in code form renders while sign-in is unavailable")
	}
}

func TestAntigravityLoginUnavailable(t *testing.T) {
	s := newAntigravityLoginServer(t, nil)
	rec := get(t, s, "/config/antigravity/login", nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303: %s", rec.Code, rec.Body.String())
	}
	if location := rec.Header().Get("Location"); location != "/config?agy=unavailable" {
		t.Fatalf("location = %q", location)
	}
	page := get(t, s, "/config?agy=unavailable", nil)
	body := page.Body.String()
	if page.Code != http.StatusOK {
		t.Fatalf("config status = %d", page.Code)
	}
	if !strings.Contains(body, "Google sign-in is not configured on this server; ask the operator.") {
		t.Fatalf("config page is missing the unavailable notice: %s", body)
	}
	if strings.Contains(body, "Sign in with Google") {
		t.Fatal("the sign-in button renders while sign-in is unavailable")
	}
	plain := get(t, s, "/config", nil).Body.String()
	if !strings.Contains(plain, "Google sign-in is not configured on this server; ask the operator.") {
		t.Fatalf("config page only shows the unavailable notice with the query flag: %s", plain)
	}
}

func TestAntigravityLoginCompleteRejectsWrongState(t *testing.T) {
	s := newAntigravityLoginServer(t, staticAntigravitySource(t))
	s.agyPending = &settings.AgyPending{State: "expected-state", Verifier: "verifier", Expires: time.Now().Add(time.Minute)}
	rec := configFormHeaders(t, s, "/config/antigravity/login/complete", url.Values{"code": {"code=abc&state=other-state"}}, loopbackAddr, map[string]string{"HX-Request": "true"})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "different sign-in attempt") {
		t.Fatalf("response is missing the state mismatch message: %s", rec.Body.String())
	}
	if s.agyPending == nil {
		t.Fatal("the pending login was cleared on a state mismatch")
	}
	if _, err := os.Stat(settings.AgyTokenPath(s.opts.Tenant.AntigravityHome)); !os.IsNotExist(err) {
		t.Fatalf("a rejected code wrote a token file: %v", err)
	}
}

func TestAntigravityLoginCompleteRejectsExpiredPending(t *testing.T) {
	s := newAntigravityLoginServer(t, staticAntigravitySource(t))
	s.agyPending = &settings.AgyPending{State: "state", Verifier: "verifier", Expires: time.Now().Add(-time.Second)}
	rec := configFormHeaders(t, s, "/config/antigravity/login/complete", url.Values{"code": {"abc"}}, loopbackAddr, map[string]string{"HX-Request": "true"})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Sign-in expired") {
		t.Fatalf("response is missing the expiry message: %s", rec.Body.String())
	}
	if s.agyPending != nil {
		t.Fatal("the expired pending login was kept")
	}
	if _, err := os.Stat(settings.AgyTokenPath(s.opts.Tenant.AntigravityHome)); !os.IsNotExist(err) {
		t.Fatalf("an expired login wrote a token file: %v", err)
	}
}

func TestAntigravityLoginCompleteSuccess(t *testing.T) {
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"email":"alice@example.com"}`))
	idToken := "header." + payload + ".signature"
	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "ACCESS-TOKEN-VALUE",
			"refresh_token": "REFRESH-TOKEN-VALUE",
			"token_type":    "Bearer",
			"expires_in":    3600,
			"id_token":      idToken,
		})
	}))
	t.Cleanup(tokenServer.Close)
	creds := settings.AgyCredentials{ClientID: "test-client", Secrets: []string{"test-secret"}}.WithTokenURL(tokenServer.URL)
	s, _, _ := newTenantServer(t, func(o *Options) {
		o.AntigravityOAuth = settings.NewAgyStaticSource(creds)
		o.Tenant.Egress = &base.NetPolicy{Allow: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}}
	})
	s.agyPending = &settings.AgyPending{State: "state-value", Verifier: "verifier-value", Expires: time.Now().Add(time.Minute)}
	rec := configFormHeaders(t, s, "/config/antigravity/login/complete", url.Values{"code": {"code-value"}}, loopbackAddr, map[string]string{"HX-Request": "true"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Connected as alice@example.com.") {
		t.Fatalf("response is missing the connected identity: %s", body)
	}
	for _, secret := range []string{"ACCESS-TOKEN-VALUE", "REFRESH-TOKEN-VALUE", "code-value", "verifier-value", tokenServer.URL} {
		if strings.Contains(body, secret) {
			t.Fatalf("response leaks %q: %s", secret, body)
		}
	}
	if s.agyPending != nil {
		t.Fatal("the pending login was not cleared after success")
	}
	path := settings.AgyTokenPath(s.opts.Tenant.AntigravityHome)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat token: %v", err)
	}
	if info.Mode().Perm() != 0o600 && runtime.GOOS != "windows" {
		t.Fatalf("token mode = %04o, want 0600", info.Mode().Perm())
	}
	stored, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read token: %v", err)
	}
	var parsed settings.AgyTokenFile
	if err := json.Unmarshal(stored, &parsed); err != nil {
		t.Fatalf("unmarshal token: %v", err)
	}
	if parsed.Token.AccessToken != "ACCESS-TOKEN-VALUE" || parsed.Token.RefreshToken != "REFRESH-TOKEN-VALUE" {
		t.Fatalf("stored token does not match: %+v", parsed)
	}
	if parsed.AuthMethod != "consumer" || parsed.IDToken != idToken {
		t.Fatalf("stored token metadata does not match: %+v", parsed)
	}
	page := get(t, s, "/config", nil).Body.String()
	if !strings.Contains(page, "Connected as alice@example.com") {
		t.Fatalf("config page is missing the connected identity: %s", page)
	}
	if strings.Contains(page, "ACCESS-TOKEN-VALUE") || strings.Contains(page, "REFRESH-TOKEN-VALUE") {
		t.Fatal("the config page renders a token value")
	}
}

func TestAntigravityLoginRoutesRequireTheCard(t *testing.T) {
	off := newAntigravityLoginServer(t, staticAntigravitySource(t))
	off.opts.Tenant.AntigravityOff = true
	if rec := get(t, off, "/config/antigravity/login", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("login status = %d, want 404", rec.Code)
	}
	if rec := configForm(t, off, "/config/antigravity/login/complete", url.Values{}, loopbackAddr); rec.Code != http.StatusNotFound {
		t.Fatalf("complete status = %d, want 404", rec.Code)
	}
	locked := newAntigravityLoginServer(t, staticAntigravitySource(t))
	locked.opts.Settings = nil
	if rec := get(t, locked, "/config/antigravity/login", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("login status = %d, want 403", rec.Code)
	}
	if rec := configForm(t, locked, "/config/antigravity/login/complete", url.Values{}, loopbackAddr); rec.Code != http.StatusForbidden {
		t.Fatalf("complete status = %d, want 403", rec.Code)
	}
}
