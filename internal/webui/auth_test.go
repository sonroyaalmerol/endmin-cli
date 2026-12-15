package webui_test

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testClientID     = "endmin-web"
	testClientSecret = "secret"
	testRedirectURL  = "https://rp.example.test/auth/callback"
	testSubject      = "subject-1"
	testUsername     = "alice"
	testEmail        = "alice@example.test"
)

type authCode struct {
	nonce     string
	challenge string
}

type fakeOP struct {
	t        *testing.T
	server   *httptest.Server
	key      *rsa.PrivateKey
	kid      string
	clientID string

	mu          sync.Mutex
	codes       map[string]authCode
	authorize   url.Values
	logout      url.Values
	invalid     bool
	noUserInfo  bool
	unsigned    bool
	mutate      func(claims map[string]any)
	userInfo    map[string]any
	accessToken string
}

func newFakeOP(t *testing.T) *fakeOP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	op := &fakeOP{t: t, key: key, kid: "test-key", clientID: testClientID, codes: make(map[string]authCode)}
	op.userInfo = map[string]any{
		"sub":                testSubject,
		"preferred_username": testUsername,
		"email":              testEmail,
		"name":               "Alice Example",
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", op.discovery)
	mux.HandleFunc("GET /jwks", op.jwks)
	mux.HandleFunc("GET /authorize", op.authorizeHandler)
	mux.HandleFunc("POST /token", op.token)
	mux.HandleFunc("GET /userinfo", op.userinfo)
	mux.HandleFunc("GET /logout", op.logoutHandler)
	op.server = httptest.NewServer(mux)
	t.Cleanup(op.server.Close)
	return op
}

func (o *fakeOP) discovery(w http.ResponseWriter, _ *http.Request) {
	document := map[string]any{
		"issuer":                                o.server.URL,
		"authorization_endpoint":                o.server.URL + "/authorize",
		"token_endpoint":                        o.server.URL + "/token",
		"jwks_uri":                              o.server.URL + "/jwks",
		"userinfo_endpoint":                     o.server.URL + "/userinfo",
		"end_session_endpoint":                  o.server.URL + "/logout",
		"response_types_supported":              []string{"code"},
		"id_token_signing_alg_values_supported": []string{"RS256"},
		"code_challenge_methods_supported":      []string{"S256"},
		"scopes_supported":                      []string{"openid", "profile", "email"},
	}
	writeJSON(w, document)
}

func (o *fakeOP) jwks(w http.ResponseWriter, _ *http.Request) {
	exponent := big.NewInt(int64(o.key.PublicKey.E))
	key := map[string]any{
		"kty": "RSA",
		"alg": "RS256",
		"use": "sig",
		"kid": o.kid,
		"n":   base64.RawURLEncoding.EncodeToString(o.key.PublicKey.N.Bytes()),
		"e":   base64.RawURLEncoding.EncodeToString(exponent.Bytes()),
	}
	writeJSON(w, map[string]any{"keys": []any{key}})
}

func (o *fakeOP) authorizeHandler(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	o.mu.Lock()
	o.authorize = query
	code := fmt.Sprintf("code-%d", len(o.codes)+1)
	o.codes[code] = authCode{
		nonce:     query.Get("nonce"),
		challenge: query.Get("code_challenge"),
	}
	o.mu.Unlock()
	redirect, err := url.Parse(query.Get("redirect_uri"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	params := redirect.Query()
	params.Set("code", code)
	params.Set("state", query.Get("state"))
	redirect.RawQuery = params.Encode()
	http.Redirect(w, r, redirect.String(), http.StatusFound)
}

func (o *fakeOP) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if secret := r.Form.Get("client_secret"); secret != "" && secret != testClientSecret {
		http.Error(w, "bad client secret", http.StatusUnauthorized)
		return
	}
	o.mu.Lock()
	invalid := o.invalid
	o.mu.Unlock()
	grant := r.Form.Get("grant_type")
	if r.Form.Get("client_secret") != testClientSecret {
		user, pass, ok := r.BasicAuth()
		if !ok || user != testClientID || pass != testClientSecret {
			http.Error(w, "client auth required", http.StatusUnauthorized)
			return
		}
	}
	if grant == "refresh_token" {
		if invalid {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid_grant", "error_description": "revoked"})
			return
		}
		o.writeToken(w, o.claims(map[string]any{}), "refresh-2", "access-2")
		return
	}
	o.mu.Lock()
	entry, ok := o.codes[r.Form.Get("code")]
	o.mu.Unlock()
	if !ok {
		http.Error(w, "unknown code", http.StatusBadRequest)
		return
	}
	if verifier := r.Form.Get("code_verifier"); verifier != "" {
		sum := sha256.Sum256([]byte(verifier))
		if base64.RawURLEncoding.EncodeToString(sum[:]) != entry.challenge {
			http.Error(w, "pkce mismatch", http.StatusBadRequest)
			return
		}
	} else {
		http.Error(w, "pkce required", http.StatusBadRequest)
		return
	}
	o.writeToken(w, o.claims(map[string]any{"nonce": entry.nonce}), "refresh-1", "access-1")
}

func (o *fakeOP) writeToken(w http.ResponseWriter, claims map[string]any, refresh, access string) {
	o.mu.Lock()
	o.accessToken = access
	unsigned := o.unsigned
	o.mu.Unlock()
	idToken := o.sign(claims)
	if unsigned {
		header, _ := json.Marshal(map[string]any{"alg": "none", "typ": "JWT"})
		payload, _ := json.Marshal(claims)
		idToken = base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload) + "."
	}
	body := map[string]any{
		"access_token":  access,
		"token_type":    "Bearer",
		"expires_in":    3600,
		"refresh_token": refresh,
		"id_token":      idToken,
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

func (o *fakeOP) claims(extra map[string]any) map[string]any {
	claims := map[string]any{
		"iss":                o.server.URL,
		"aud":                testClientID,
		"sub":                testSubject,
		"exp":                time.Now().Add(time.Hour).Unix(),
		"iat":                time.Now().Add(-time.Second).Unix(),
		"auth_time":          time.Now().Add(-time.Minute).Unix(),
		"preferred_username": testUsername,
		"email":              testEmail,
		"name":               "Alice Example",
		"sid":                "sid-1",
	}
	maps.Copy(claims, extra)
	o.mu.Lock()
	mutate := o.mutate
	o.mu.Unlock()
	if mutate != nil {
		mutate(claims)
	}
	return claims
}

func (o *fakeOP) sign(claims map[string]any) string {
	header := map[string]any{"alg": "RS256", "typ": "JWT", "kid": o.kid}
	encodedHeader, err := json.Marshal(header)
	if err != nil {
		o.t.Fatalf("marshal header: %v", err)
	}
	encodedClaims, err := json.Marshal(claims)
	if err != nil {
		o.t.Fatalf("marshal claims: %v", err)
	}
	payload := base64.RawURLEncoding.EncodeToString(encodedHeader) + "." + base64.RawURLEncoding.EncodeToString(encodedClaims)
	sum := sha256.Sum256([]byte(payload))
	signature, err := rsa.SignPKCS1v15(rand.Reader, o.key, crypto.SHA256, sum[:])
	if err != nil {
		o.t.Fatalf("sign: %v", err)
	}
	return payload + "." + base64.RawURLEncoding.EncodeToString(signature)
}

func (o *fakeOP) logoutToken(claims map[string]any) string {
	base := map[string]any{
		"iss": o.server.URL,
		"aud": testClientID,
		"iat": time.Now().Unix(),
		"exp": time.Now().Add(2 * time.Minute).Unix(),
		"jti": fmt.Sprintf("jti-%d", time.Now().UnixNano()),
		"events": map[string]any{
			"http://schemas.openid.net/event/backchannel-logout": map[string]any{},
		},
	}
	maps.Copy(base, claims)
	return o.sign(base)
}

func (o *fakeOP) userinfo(w http.ResponseWriter, r *http.Request) {
	if o.noUserInfo {
		http.NotFound(w, r)
		return
	}
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		http.Error(w, "missing token", http.StatusUnauthorized)
		return
	}
	claims := map[string]any{}
	maps.Copy(claims, o.userInfo)
	writeJSON(w, claims)
}

func (o *fakeOP) logoutHandler(w http.ResponseWriter, r *http.Request) {
	o.mu.Lock()
	o.logout = r.URL.Query()
	o.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

type harness struct {
	t     *testing.T
	op    *fakeOP
	store *webui.AccountStore
	auth  *webui.OIDCProvider
	evict *evicted
}

type evicted struct {
	mu  sync.Mutex
	ids []string
}

func (e *evicted) add(id string) {
	e.mu.Lock()
	e.ids = append(e.ids, id)
	e.mu.Unlock()
}

func (e *evicted) list() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.ids...)
}

func newHarness(t *testing.T, mutate func(*webui.OIDCConfig)) *harness {
	t.Helper()
	op := newFakeOP(t)
	store, err := webui.OpenAccountStore(filepath.Join(t.TempDir(), "accounts.db"))
	if err != nil {
		t.Fatalf("accounts.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	cfg := webui.OIDCConfig{
		Issuer:        op.server.URL,
		ClientID:      testClientID,
		ClientSecret:  testClientSecret,
		RedirectURL:   testRedirectURL,
		SessionTTL:    time.Hour,
		SecureCookies: true,
		CookieKeyPath: filepath.Join(t.TempDir(), "oidc-cookie.key"),
	}
	if mutate != nil {
		mutate(&cfg)
	}
	evicted := &evicted{}
	auth, err := webui.NewOIDC(t.Context(), webui.OIDCOptions{
		Config:       cfg,
		Store:        store,
		OnSessionEnd: evicted.add,
	})
	if err != nil {
		t.Fatalf("oidcauth.New: %v", err)
	}
	return &harness{t: t, op: op, store: store, auth: auth, evict: evicted}
}

func (h *harness) authorize(t *testing.T, next string) (*http.Response, *http.Request) {
	t.Helper()
	target := "/login"
	if next != "" {
		target += "?next=" + url.QueryEscape(next)
	}
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	h.auth.LoginHandler(rec, req)
	resp := rec.Result()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("login status = %d, want 302", resp.StatusCode)
	}
	location := resp.Header.Get("Location")
	if !strings.HasPrefix(location, h.op.server.URL+"/authorize") {
		t.Fatalf("login location = %q", location)
	}
	authorizeReq := httptest.NewRequest(http.MethodGet, location, nil)
	authorizeRec := httptest.NewRecorder()
	h.op.authorizeHandler(authorizeRec, authorizeReq)
	callback := authorizeRec.Result()
	if callback.StatusCode != http.StatusFound {
		t.Fatalf("authorize status = %d", callback.StatusCode)
	}
	callbackReq := httptest.NewRequest(http.MethodGet, callback.Header.Get("Location"), nil)
	for _, cookie := range resp.Cookies() {
		callbackReq.AddCookie(cookie)
	}
	return resp, callbackReq
}

func (h *harness) login(t *testing.T, next string) []*http.Cookie {
	t.Helper()
	_, callbackReq := h.authorize(t, next)
	rec := httptest.NewRecorder()
	if err := h.auth.CallbackHandler(rec, callbackReq); err != nil {
		t.Fatalf("CallbackHandler: %v", err)
	}
	resp := rec.Result()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("callback status = %d, want 303", resp.StatusCode)
	}
	cookies := resp.Cookies()
	if len(cookies) == 0 {
		t.Fatal("the callback set no cookies")
	}
	return cookies
}

func (h *harness) sessionRequest(t *testing.T, cookies []*http.Cookie, method, target string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	return req
}

func sessionCookie(t *testing.T, cookies []*http.Cookie) *http.Cookie {
	t.Helper()
	for _, cookie := range cookies {
		if cookie.Name == webui.OIDCDefaultSessionCookie {
			return cookie
		}
	}
	t.Fatal("no session cookie")
	return nil
}

func TestLoginHappyPath(t *testing.T) {
	h := newHarness(t, nil)
	cookies := h.login(t, "/workspace")
	cookie := sessionCookie(t, cookies)
	if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("session cookie flags = %+v", cookie)
	}
	req := h.sessionRequest(t, cookies, http.MethodGet, "/workspace")
	user, ok := h.auth.Authenticate(httptest.NewRecorder(), req)
	if !ok {
		t.Fatal("Authenticate failed after a successful login")
	}
	if user.Username != testUsername || user.Email != testEmail {
		t.Fatalf("user = %+v", user)
	}
	if !user.Admin {
		t.Fatal("the first user is not an admin")
	}
	if user.ID != webui.IdentityID(h.op.server.URL, testSubject) {
		t.Fatalf("ID = %q", user.ID)
	}
	_, data, err := h.store.Session(cookie.Value)
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if data.SID != "sid-1" || data.IDToken == "" || data.RefreshToken != "refresh-1" {
		t.Fatalf("session data = %+v", data)
	}
	if q := h.op.authorize; q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256" || q.Get("nonce") == "" || q.Get("state") == "" {
		t.Fatalf("authorize params = %v", q)
	}
}

func TestLoginRedirectsToSafeNext(t *testing.T) {
	h := newHarness(t, nil)
	rec := httptest.NewRecorder()
	_, callbackReq := h.authorize(t, "/history")
	if err := h.auth.CallbackHandler(rec, callbackReq); err != nil {
		t.Fatalf("CallbackHandler: %v", err)
	}
	if location := rec.Result().Header.Get("Location"); location != "/history" {
		t.Fatalf("location = %q", location)
	}
	for _, next := range []string{"//evil.example", "https://evil.example", "/\\evil", ""} {
		if got := webui.OIDCSafeNext(next); got != "/" {
			t.Errorf("SafeNext(%q) = %q, want /", next, got)
		}
	}
	if got := webui.OIDCSafeNext("/ok?x=1"); got != "/ok?x=1" {
		t.Errorf("SafeNext(/ok?x=1) = %q", got)
	}
}

func TestLoginRejectsOpenRedirect(t *testing.T) {
	h := newHarness(t, nil)
	rec := httptest.NewRecorder()
	_, callbackReq := h.authorize(t, "//evil.example/steal")
	if err := h.auth.CallbackHandler(rec, callbackReq); err != nil {
		t.Fatalf("CallbackHandler: %v", err)
	}
	if location := rec.Result().Header.Get("Location"); location != "/" {
		t.Fatalf("location = %q, want /", location)
	}
}

func TestCallbackRejectsBadState(t *testing.T) {
	h := newHarness(t, nil)
	_, callbackReq := h.authorize(t, "")
	params := callbackReq.URL.Query()
	params.Set("state", "forged")
	callbackReq.URL.RawQuery = params.Encode()
	rec := httptest.NewRecorder()
	if err := h.auth.CallbackHandler(rec, callbackReq); err == nil {
		t.Fatal("CallbackHandler accepted a forged state")
	}
}

func TestCallbackRejectsMissingFlowCookie(t *testing.T) {
	h := newHarness(t, nil)
	_, callbackReq := h.authorize(t, "")
	callbackReq.Header.Del("Cookie")
	if err := h.auth.CallbackHandler(httptest.NewRecorder(), callbackReq); err == nil {
		t.Fatal("CallbackHandler accepted a callback without a flow cookie")
	}
}

func TestCallbackRejectsProviderError(t *testing.T) {
	h := newHarness(t, nil)
	req := httptest.NewRequest(http.MethodGet, "/auth/callback?error=access_denied&error_description=no", nil)
	err := h.auth.CallbackHandler(httptest.NewRecorder(), req)
	if err == nil {
		t.Fatal("CallbackHandler accepted an error response")
	}
}

func TestCallbackRejectsBadNonce(t *testing.T) {
	h := newHarness(t, nil)
	h.op.mutate = func(claims map[string]any) { claims["nonce"] = "wrong-nonce" }
	_, callbackReq := h.authorize(t, "")
	if err := h.auth.CallbackHandler(httptest.NewRecorder(), callbackReq); err == nil {
		t.Fatal("CallbackHandler accepted a bad nonce")
	}
}

func TestCallbackRejectsWrongAudience(t *testing.T) {
	h := newHarness(t, nil)
	h.op.mutate = func(claims map[string]any) { claims["aud"] = "another-client" }
	_, callbackReq := h.authorize(t, "")
	if err := h.auth.CallbackHandler(httptest.NewRecorder(), callbackReq); err == nil {
		t.Fatal("CallbackHandler accepted a foreign audience")
	}
}

func TestCallbackRejectsExpiredToken(t *testing.T) {
	h := newHarness(t, nil)
	h.op.mutate = func(claims map[string]any) { claims["exp"] = time.Now().Add(-time.Hour).Unix() }
	_, callbackReq := h.authorize(t, "")
	if err := h.auth.CallbackHandler(httptest.NewRecorder(), callbackReq); err == nil {
		t.Fatal("CallbackHandler accepted an expired token")
	}
}

func TestCallbackRejectsUnsignedToken(t *testing.T) {
	h := newHarness(t, nil)
	h.op.unsigned = true
	_, callbackReq := h.authorize(t, "")
	if err := h.auth.CallbackHandler(httptest.NewRecorder(), callbackReq); err == nil {
		t.Fatal("CallbackHandler accepted an alg=none token")
	}
}

func TestCallbackRejectsUserInfoSubjectMismatch(t *testing.T) {
	h := newHarness(t, nil)
	h.op.userInfo["sub"] = "someone-else"
	_, callbackReq := h.authorize(t, "")
	if err := h.auth.CallbackHandler(httptest.NewRecorder(), callbackReq); err == nil {
		t.Fatal("CallbackHandler accepted a userinfo subject mismatch")
	}
}

func TestCallbackEnforcesAllowedClaims(t *testing.T) {
	h := newHarness(t, func(cfg *webui.OIDCConfig) {
		cfg.AllowedClaim = "groups"
		cfg.AllowedValues = []string{"endmin-users"}
	})
	_, callbackReq := h.authorize(t, "")
	if err := h.auth.CallbackHandler(httptest.NewRecorder(), callbackReq); err == nil {
		t.Fatal("CallbackHandler allowed a disallowed identity")
	}
	h = newHarness(t, func(cfg *webui.OIDCConfig) {
		cfg.AllowedClaim = "groups"
		cfg.AllowedValues = []string{"endmin-users"}
	})
	h.op.mutate = func(claims map[string]any) { claims["groups"] = []any{"other", "endmin-users"} }
	cookies := h.login(t, "")
	if sessionCookie(t, cookies) == nil {
		t.Fatal("no session cookie")
	}
}

func TestClaimDrivenAdmin(t *testing.T) {
	h := newHarness(t, func(cfg *webui.OIDCConfig) {
		cfg.AdminClaim = "groups"
		cfg.AdminValues = []string{"endmin-admins"}
	})
	h.op.mutate = func(claims map[string]any) { claims["groups"] = []any{"endmin-admins"} }
	cookies := h.login(t, "")
	req := h.sessionRequest(t, cookies, http.MethodGet, "/")
	user, ok := h.auth.Authenticate(httptest.NewRecorder(), req)
	if !ok || !user.Admin {
		t.Fatalf("user = %+v, ok = %v", user, ok)
	}
	h.op.mutate = func(claims map[string]any) { claims["groups"] = []any{"endmin-users"} }
	cookies = h.login(t, "")
	req = h.sessionRequest(t, cookies, http.MethodGet, "/")
	user, ok = h.auth.Authenticate(httptest.NewRecorder(), req)
	if !ok || user.Admin {
		t.Fatalf("claim-driven demotion failed: %+v", user)
	}
}

func TestCallbackRequiresFreshAuthTimeForMaxAge(t *testing.T) {
	h := newHarness(t, func(cfg *webui.OIDCConfig) { cfg.MaxAge = time.Minute })
	h.op.mutate = func(claims map[string]any) { claims["auth_time"] = time.Now().Add(-time.Hour).Unix() }
	_, callbackReq := h.authorize(t, "")
	if err := h.auth.CallbackHandler(httptest.NewRecorder(), callbackReq); err == nil {
		t.Fatal("CallbackHandler accepted a stale authentication")
	}
	h = newHarness(t, func(cfg *webui.OIDCConfig) { cfg.MaxAge = time.Minute })
	h.op.mutate = func(claims map[string]any) { delete(claims, "auth_time") }
	_, callbackReq = h.authorize(t, "")
	if err := h.auth.CallbackHandler(httptest.NewRecorder(), callbackReq); err == nil {
		t.Fatal("CallbackHandler accepted a token without auth_time")
	}
}

func TestRefreshFlow(t *testing.T) {
	h := newHarness(t, nil)
	cookies := h.login(t, "")
	cookie := sessionCookie(t, cookies)
	_, data, err := h.store.Session(cookie.Value)
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	data.AccessExpiry = time.Now().Add(-time.Minute)
	if err := h.store.UpdateSession(cookie.Value, data); err != nil {
		t.Fatalf("UpdateSession: %v", err)
	}
	req := h.sessionRequest(t, cookies, http.MethodGet, "/")
	if _, ok := h.auth.Authenticate(httptest.NewRecorder(), req); !ok {
		t.Fatal("Authenticate failed after a refresh")
	}
	_, refreshed, err := h.store.Session(cookie.Value)
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if refreshed.RefreshToken != "refresh-2" || !refreshed.AccessExpiry.After(time.Now()) {
		t.Fatalf("refreshed session = %+v", refreshed)
	}
}

func TestRefreshInvalidGrantEndsTheSession(t *testing.T) {
	h := newHarness(t, nil)
	cookies := h.login(t, "")
	cookie := sessionCookie(t, cookies)
	_, data, err := h.store.Session(cookie.Value)
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	data.AccessExpiry = time.Now().Add(-time.Minute)
	if err := h.store.UpdateSession(cookie.Value, data); err != nil {
		t.Fatalf("UpdateSession: %v", err)
	}
	h.op.invalid = true
	req := h.sessionRequest(t, cookies, http.MethodGet, "/")
	if _, ok := h.auth.Authenticate(httptest.NewRecorder(), req); ok {
		t.Fatal("Authenticate accepted a revoked refresh token")
	}
	if _, _, err := h.store.Session(cookie.Value); err == nil {
		t.Fatal("the session survived invalid_grant")
	}
	if len(h.evict.list()) == 0 {
		t.Fatal("the tenant was not evicted")
	}
}

func TestLogoutRedirectsToEndSession(t *testing.T) {
	h := newHarness(t, nil)
	cookies := h.login(t, "")
	req := h.sessionRequest(t, cookies, http.MethodPost, "/logout")
	rec := httptest.NewRecorder()
	h.auth.Logout(rec, req)
	resp := rec.Result()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	location, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatalf("parse location: %v", err)
	}
	if location.Scheme != "http" || !strings.HasPrefix(location.Path, "/logout") {
		t.Fatalf("location = %q", location)
	}
	if location.Query().Get("id_token_hint") == "" || location.Query().Get("client_id") != testClientID {
		t.Fatalf("logout params = %v", location.Query())
	}
	cookie := sessionCookie(t, resp.Cookies())
	if cookie.Value != "" || cookie.MaxAge != -1 {
		t.Fatalf("session cookie was not cleared: %+v", cookie)
	}
	if _, _, err := h.store.Session(sessionCookie(t, cookies).Value); err == nil {
		t.Fatal("the local session survived the logout")
	}
	if len(h.evict.list()) == 0 {
		t.Fatal("the tenant was not evicted")
	}
}

func TestLogoutWithoutEndSessionGoesToSignedOut(t *testing.T) {
	h := newHarness(t, nil)
	rec := httptest.NewRecorder()
	h.auth.Logout(rec, httptest.NewRequest(http.MethodPost, "/logout", nil))
	if location := rec.Result().Header.Get("Location"); location != webui.OIDCDefaultSignedOutPath {
		t.Fatalf("location = %q", location)
	}
}

func TestBackChannelLogoutBySIDAndReplay(t *testing.T) {
	h := newHarness(t, nil)
	cookies := h.login(t, "")
	token := sessionCookie(t, cookies)
	raw := h.op.logoutToken(map[string]any{"sid": "sid-1"})
	form := url.Values{"logout_token": {raw}}
	req := httptest.NewRequest(http.MethodPost, "/auth/backchannel-logout", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.auth.BackChannelLogout(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q", rec.Header().Get("Cache-Control"))
	}
	if _, _, err := h.store.Session(token.Value); err == nil {
		t.Fatal("the session survived the back-channel logout")
	}
	if len(h.evict.list()) == 0 {
		t.Fatal("the tenant was not evicted")
	}
	replay := httptest.NewRecorder()
	h.auth.BackChannelLogout(replay, req)
	if replay.Code != http.StatusBadRequest {
		t.Fatalf("replay status = %d, want 400", replay.Code)
	}
}

func TestBackChannelLogoutBySubject(t *testing.T) {
	h := newHarness(t, nil)
	cookies := h.login(t, "")
	token := sessionCookie(t, cookies)
	raw := h.op.logoutToken(map[string]any{"sub": testSubject})
	form := url.Values{"logout_token": {raw}}
	req := httptest.NewRequest(http.MethodPost, "/auth/backchannel-logout", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.auth.BackChannelLogout(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if _, _, err := h.store.Session(token.Value); err == nil {
		t.Fatal("the session survived the subject logout")
	}
}

func TestBackChannelLogoutRejectsInvalidTokens(t *testing.T) {
	h := newHarness(t, nil)
	h.login(t, "")
	cases := map[string]string{
		"nonce":        h.op.logoutToken(map[string]any{"sid": "sid-1", "nonce": "n"}),
		"no-events":    h.op.sign(map[string]any{"iss": h.op.server.URL, "aud": testClientID, "iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix(), "jti": "j", "sid": "sid-1"}),
		"no-subject":   h.op.logoutToken(map[string]any{}),
		"stale":        h.op.logoutToken(map[string]any{"sid": "sid-1", "iat": time.Now().Add(-time.Hour).Unix()}),
		"wrong-issuer": h.op.logoutToken(map[string]any{"sid": "sid-1", "iss": "https://other.example.test"}),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			form := url.Values{"logout_token": {raw}}
			req := httptest.NewRequest(http.MethodPost, "/auth/backchannel-logout", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			rec := httptest.NewRecorder()
			h.auth.BackChannelLogout(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", rec.Code)
			}
		})
	}
}

func TestFrontChannelLogout(t *testing.T) {
	h := newHarness(t, nil)
	cookies := h.login(t, "")
	token := sessionCookie(t, cookies)
	req := httptest.NewRequest(http.MethodGet, "/auth/frontchannel-logout?iss="+url.QueryEscape(h.op.server.URL)+"&sid=sid-1", nil)
	rec := httptest.NewRecorder()
	h.auth.FrontChannelLogout(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if _, _, err := h.store.Session(token.Value); err == nil {
		t.Fatal("the session survived the front-channel logout")
	}
	if rec.Header().Get("X-Frame-Options") != "" {
		t.Fatal("the front-channel route still denies framing")
	}
	if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "frame-ancestors") {
		t.Fatalf("CSP = %q", rec.Header().Get("Content-Security-Policy"))
	}
	foreign := httptest.NewRecorder()
	h.auth.FrontChannelLogout(foreign, httptest.NewRequest(http.MethodGet, "/auth/frontchannel-logout?iss=https://other.example.test&sid=sid-1", nil))
	if foreign.Code != http.StatusOK {
		t.Fatalf("status = %d", foreign.Code)
	}
}

func TestAuthenticateRejectsUnknownAndDisabled(t *testing.T) {
	h := newHarness(t, nil)
	if _, ok := h.auth.Authenticate(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil)); ok {
		t.Fatal("Authenticate accepted a request without a cookie")
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: webui.OIDCDefaultSessionCookie, Value: "bogus"})
	if _, ok := h.auth.Authenticate(httptest.NewRecorder(), req); ok {
		t.Fatal("Authenticate accepted an unknown token")
	}
	cookies := h.login(t, "")
	req = h.sessionRequest(t, cookies, http.MethodGet, "/")
	user, ok := h.auth.Authenticate(httptest.NewRecorder(), req)
	if !ok {
		t.Fatal("Authenticate failed")
	}
	second, err := h.store.UpsertIdentity(webui.Identity{Issuer: h.op.server.URL, Subject: "subject-2"})
	if err != nil {
		t.Fatalf("UpsertIdentity: %v", err)
	}
	if err := h.store.SetAdmin(second.ID, true); err != nil {
		t.Fatalf("SetAdmin: %v", err)
	}
	if err := h.store.SetDisabled(user.ID, true); err != nil {
		t.Fatalf("SetDisabled: %v", err)
	}
	if _, ok := h.auth.Authenticate(httptest.NewRecorder(), req); ok {
		t.Fatal("Authenticate accepted a disabled user")
	}
}

func TestLogoutKeepsTheTenantWhileSessionsRemain(t *testing.T) {
	h := newHarness(t, nil)
	first := h.login(t, "")
	second := h.login(t, "")
	user, _, err := h.store.Session(sessionCookie(t, second).Value)
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	rec := httptest.NewRecorder()
	h.auth.Logout(rec, h.sessionRequest(t, first, http.MethodPost, "/logout"))
	if ids := h.evict.list(); len(ids) != 0 {
		t.Fatalf("the logout evicted a user with a live session: %v", ids)
	}
	rec = httptest.NewRecorder()
	h.auth.Logout(rec, h.sessionRequest(t, second, http.MethodPost, "/logout"))
	ids := h.evict.list()
	if len(ids) != 1 || ids[0] != user.ID {
		t.Fatalf("evicted = %v, want [%s]", ids, user.ID)
	}
}

func TestBackChannelLogoutKeepsTheTenantWhenAnotherSessionRemains(t *testing.T) {
	h := newHarness(t, nil)
	cookies := h.login(t, "")
	user, _, err := h.store.Session(sessionCookie(t, cookies).Value)
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if _, err := h.store.CreateSession(webui.AccountSessionData{UserID: user.ID, SID: "sid-other", Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	raw := h.op.logoutToken(map[string]any{"sid": "sid-1"})
	form := url.Values{"logout_token": {raw}}
	req := httptest.NewRequest(http.MethodPost, "/auth/backchannel-logout", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.auth.BackChannelLogout(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if ids := h.evict.list(); len(ids) != 0 {
		t.Fatalf("the back-channel logout evicted a user with a live session: %v", ids)
	}
}

type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

func (c *clock) Advance(d time.Duration) { c.now = c.now.Add(d) }

func openStore(t *testing.T) (*webui.AccountStore, *clock) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "accounts.db")
	store, err := webui.OpenAccountStore(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o600 {
		t.Fatalf("permissions = %o, want 600", perm)
	}
	c := &clock{now: time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)}
	store.SetClock(c.Now)
	return store, c
}

func identity(issuer, subject string) webui.Identity {
	return webui.Identity{Issuer: issuer, Subject: subject, Username: "user-" + subject, Email: subject + "@example.test"}
}

func upsert(t *testing.T, store *webui.AccountStore, id webui.Identity) webui.User {
	t.Helper()
	user, err := store.UpsertIdentity(id)
	if err != nil {
		t.Fatalf("UpsertIdentity: %v", err)
	}
	return user
}

func TestIdentityIDIsStableAndPathSafe(t *testing.T) {
	first := webui.IdentityID("https://id.example.test", "subject-1")
	second := webui.IdentityID("https://id.example.test", "subject-1")
	other := webui.IdentityID("https://id.example.test", "subject-2")
	if first != second {
		t.Fatalf("IdentityID is not stable: %q != %q", first, second)
	}
	if first == other {
		t.Fatal("IdentityID collides across subjects")
	}
	if len(first) != 32 {
		t.Fatalf("IdentityID length = %d, want 32", len(first))
	}
	for _, r := range first {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			t.Fatalf("IdentityID %q is not lowercase hex", first)
		}
	}
	separated := webui.IdentityID("https://id.example.test", "x")
	if separated == webui.IdentityID("https://id.example.testx", "") {
		t.Fatal("IdentityID does not separate issuer and subject")
	}
}

func TestFirstUserBecomesAdmin(t *testing.T) {
	store, _ := openStore(t)
	first := upsert(t, store, identity("https://id.example.test", "first"))
	if !first.Admin {
		t.Fatal("the first user is not an admin")
	}
	second := upsert(t, store, identity("https://id.example.test", "second"))
	if second.Admin {
		t.Fatal("the second user became an admin")
	}
	count, err := store.Count()
	if err != nil {
		t.Fatalf("Count: %v", err)
	}
	if count != 2 {
		t.Fatalf("Count = %d, want 2", count)
	}
}

func TestUpsertUpdatesProfileAndKeepsAdmin(t *testing.T) {
	store, clk := openStore(t)
	first := upsert(t, store, identity("https://id.example.test", "one"))
	clk.Advance(time.Minute)
	updated := upsert(t, store, webui.Identity{
		Issuer:   "https://id.example.test",
		Subject:  "one",
		Username: "renamed",
		Email:    "renamed@example.test",
		Name:     "Renamed Person",
	})
	if updated.ID != first.ID {
		t.Fatalf("ID = %q, want %q", updated.ID, first.ID)
	}
	if updated.Username != "renamed" || updated.Email != "renamed@example.test" || updated.Name != "Renamed Person" {
		t.Fatalf("profile = %+v", updated)
	}
	if !updated.Admin {
		t.Fatal("a claim-less update dropped the stored admin flag")
	}
	if !updated.LastLogin.After(first.LastLogin) {
		t.Fatalf("LastLogin = %v, want after %v", updated.LastLogin, first.LastLogin)
	}
	if !updated.Created.Equal(first.Created) {
		t.Fatalf("Created = %v, want %v", updated.Created, first.Created)
	}
}

func TestUpsertOverwritesAdminFromClaims(t *testing.T) {
	store, _ := openStore(t)
	admin := true
	upsert(t, store, webui.Identity{Issuer: "https://id.example.test", Subject: "one", Admin: &admin})
	claim := upsert(t, store, webui.Identity{Issuer: "https://id.example.test", Subject: "two", Admin: &admin})
	if !claim.Admin {
		t.Fatal("a claim-driven admin was not applied")
	}
	notAdmin := false
	demoted := upsert(t, store, webui.Identity{Issuer: "https://id.example.test", Subject: "two", Admin: &notAdmin})
	if demoted.Admin {
		t.Fatal("a claim-driven demotion did not apply")
	}
}

func TestUsernameFallsBackToEmailThenSubject(t *testing.T) {
	store, _ := openStore(t)
	byEmail := upsert(t, store, webui.Identity{Issuer: "https://id.example.test", Subject: "subject-a", Email: "a@example.test"})
	if byEmail.Username != "a@example.test" {
		t.Fatalf("Username = %q, want the email", byEmail.Username)
	}
	bySubject := upsert(t, store, webui.Identity{Issuer: "https://id.example.test", Subject: "subject-b"})
	if bySubject.Username != "subject-b" {
		t.Fatalf("Username = %q, want the subject", bySubject.Username)
	}
}

func TestUpsertRejectsIncompleteIdentity(t *testing.T) {
	store, _ := openStore(t)
	if _, err := store.UpsertIdentity(webui.Identity{Subject: "one"}); !errors.Is(err, webui.ErrInvalidIdentity) {
		t.Fatalf("err = %v, want ErrInvalidIdentity", err)
	}
	if _, err := store.UpsertIdentity(webui.Identity{Issuer: "https://id.example.test"}); !errors.Is(err, webui.ErrInvalidIdentity) {
		t.Fatalf("err = %v, want ErrInvalidIdentity", err)
	}
}

func TestSetAdminKeepsTheLastAdmin(t *testing.T) {
	store, _ := openStore(t)
	admin := upsert(t, store, identity("https://id.example.test", "admin"))
	user := upsert(t, store, identity("https://id.example.test", "plain"))
	if err := store.SetAdmin(admin.ID, false); !errors.Is(err, webui.ErrLastAdmin) {
		t.Fatalf("err = %v, want ErrLastAdmin", err)
	}
	if err := store.SetAdmin(user.ID, true); err != nil {
		t.Fatalf("SetAdmin: %v", err)
	}
	if err := store.SetAdmin(admin.ID, false); err != nil {
		t.Fatalf("SetAdmin: %v", err)
	}
	stored, err := store.User(user.ID)
	if err != nil {
		t.Fatalf("User: %v", err)
	}
	if !stored.Admin {
		t.Fatal("the promoted user is not an admin")
	}
}

func TestSetDisabledKeepsTheLastAdminAndDropsSessions(t *testing.T) {
	store, clk := openStore(t)
	admin := upsert(t, store, identity("https://id.example.test", "admin"))
	user := upsert(t, store, identity("https://id.example.test", "plain"))
	if err := store.SetDisabled(admin.ID, true); !errors.Is(err, webui.ErrLastAdmin) {
		t.Fatalf("err = %v, want ErrLastAdmin", err)
	}
	token, err := store.CreateSession(webui.AccountSessionData{UserID: user.ID, Expires: clk.Now().Add(time.Hour)})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := store.SetDisabled(user.ID, true); err != nil {
		t.Fatalf("SetDisabled: %v", err)
	}
	if _, _, err := store.Session(token); !errors.Is(err, webui.ErrAccountNotFound) {
		t.Fatalf("Session err = %v, want ErrNotFound", err)
	}
	if _, err := store.CreateSession(webui.AccountSessionData{UserID: user.ID, Expires: clk.Now().Add(time.Hour)}); !errors.Is(err, webui.ErrAccountNotFound) {
		t.Fatalf("CreateSession err = %v, want ErrNotFound", err)
	}
	if err := store.SetDisabled(user.ID, false); err != nil {
		t.Fatalf("SetDisabled: %v", err)
	}
	if err := store.SetDisabled(admin.ID, true); !errors.Is(err, webui.ErrLastAdmin) {
		t.Fatalf("err = %v, want ErrLastAdmin", err)
	}
}

func TestUsersIsSortedByUsername(t *testing.T) {
	store, _ := openStore(t)
	upsert(t, store, webui.Identity{Issuer: "https://id.example.test", Subject: "c", Username: "zeta"})
	upsert(t, store, webui.Identity{Issuer: "https://id.example.test", Subject: "a", Username: "alpha"})
	users, err := store.Users()
	if err != nil {
		t.Fatalf("Users: %v", err)
	}
	if len(users) != 2 || users[0].Username != "alpha" || users[1].Username != "zeta" {
		t.Fatalf("Users = %+v", users)
	}
}

func TestCreateAndReadSession(t *testing.T) {
	store, clk := openStore(t)
	user := upsert(t, store, identity("https://id.example.test", "one"))
	data := webui.AccountSessionData{
		UserID:       user.ID,
		IDToken:      "id-token",
		RefreshToken: "refresh-token",
		SID:          "sid-1",
		Expires:      clk.Now().Add(time.Hour),
		AccessExpiry: clk.Now().Add(time.Minute),
	}
	token, err := store.CreateSession(data)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if token == "" {
		t.Fatal("CreateSession returned an empty token")
	}
	got, stored, err := store.Session(token)
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if got.ID != user.ID {
		t.Fatalf("user = %q, want %q", got.ID, user.ID)
	}
	if stored.IDToken != data.IDToken || stored.RefreshToken != data.RefreshToken || stored.SID != data.SID {
		t.Fatalf("session data = %+v", stored)
	}
	if _, _, err := store.Session("unknown"); !errors.Is(err, webui.ErrAccountNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestSessionTokenIsNotStoredVerbatim(t *testing.T) {
	store, clk := openStore(t)
	user := upsert(t, store, identity("https://id.example.test", "one"))
	token, err := store.CreateSession(webui.AccountSessionData{UserID: user.ID, Expires: clk.Now().Add(time.Hour)})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sum := sha256.Sum256([]byte(token))
	key := hex.EncodeToString(sum[:])
	if key == token {
		t.Fatal("the session token is stored verbatim")
	}
	store.SetClock(func() time.Time { return clk.Now().Add(2 * time.Hour) })
	if _, _, err := store.Session(token); !errors.Is(err, webui.ErrAccountNotFound) {
		t.Fatalf("expired session err = %v, want ErrNotFound", err)
	}
}

func TestCreateSessionPrunesExpiredSessions(t *testing.T) {
	store, clk := openStore(t)
	user := upsert(t, store, identity("https://id.example.test", "one"))
	first, err := store.CreateSession(webui.AccountSessionData{UserID: user.ID, Expires: clk.Now().Add(time.Minute)})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	clk.Advance(2 * time.Minute)
	if _, err := store.CreateSession(webui.AccountSessionData{UserID: user.ID, Expires: clk.Now().Add(time.Hour)}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, _, err := store.Session(first); !errors.Is(err, webui.ErrAccountNotFound) {
		t.Fatalf("err = %v, want the expired session pruned", err)
	}
}

func TestCreateSessionRejectsInvalidData(t *testing.T) {
	store, clk := openStore(t)
	user := upsert(t, store, identity("https://id.example.test", "one"))
	if _, err := store.CreateSession(webui.AccountSessionData{Expires: clk.Now().Add(time.Hour)}); !errors.Is(err, webui.ErrInvalidSession) {
		t.Fatalf("err = %v, want ErrInvalidSession", err)
	}
	if _, err := store.CreateSession(webui.AccountSessionData{UserID: user.ID}); !errors.Is(err, webui.ErrInvalidSession) {
		t.Fatalf("err = %v, want ErrInvalidSession", err)
	}
	if _, err := store.CreateSession(webui.AccountSessionData{UserID: "missing", Expires: clk.Now().Add(time.Hour)}); !errors.Is(err, webui.ErrAccountNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if _, err := store.CreateSession(webui.AccountSessionData{UserID: user.ID, Expires: clk.Now()}); !errors.Is(err, webui.ErrInvalidSession) {
		t.Fatalf("err = %v, want ErrInvalidSession", err)
	}
}

func TestUpdateAndDeleteSession(t *testing.T) {
	store, clk := openStore(t)
	user := upsert(t, store, identity("https://id.example.test", "one"))
	token, err := store.CreateSession(webui.AccountSessionData{UserID: user.ID, AccessExpiry: clk.Now().Add(time.Minute), Expires: clk.Now().Add(time.Hour)})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	refreshed := webui.AccountSessionData{UserID: user.ID, RefreshToken: "refresh", AccessExpiry: clk.Now().Add(2 * time.Minute), Expires: clk.Now().Add(time.Hour)}
	if err := store.UpdateSession(token, refreshed); err != nil {
		t.Fatalf("UpdateSession: %v", err)
	}
	_, stored, err := store.Session(token)
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if stored.RefreshToken != "refresh" {
		t.Fatalf("session data = %+v", stored)
	}
	if err := store.UpdateSession("unknown", refreshed); !errors.Is(err, webui.ErrAccountNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if err := store.DeleteSession(token); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if _, _, err := store.Session(token); !errors.Is(err, webui.ErrAccountNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if err := store.DeleteSession(""); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
}

func TestRevokeSessions(t *testing.T) {
	store, clk := openStore(t)
	one := upsert(t, store, identity("https://id.example.test", "one"))
	two := upsert(t, store, identity("https://id.example.test", "two"))
	first, err := store.CreateSession(webui.AccountSessionData{UserID: one.ID, Expires: clk.Now().Add(time.Hour)})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	second, err := store.CreateSession(webui.AccountSessionData{UserID: one.ID, Expires: clk.Now().Add(time.Hour)})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	other, err := store.CreateSession(webui.AccountSessionData{UserID: two.ID, Expires: clk.Now().Add(time.Hour)})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := store.RevokeSessions(one.ID); err != nil {
		t.Fatalf("RevokeSessions: %v", err)
	}
	if _, _, err := store.Session(first); !errors.Is(err, webui.ErrAccountNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if _, _, err := store.Session(second); !errors.Is(err, webui.ErrAccountNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if _, _, err := store.Session(other); err != nil {
		t.Fatalf("Session: %v", err)
	}
}

func TestRevokeBySIDRequiresTheIssuer(t *testing.T) {
	store, clk := openStore(t)
	one := upsert(t, store, identity("https://id.example.test", "one"))
	two := upsert(t, store, identity("https://other.example.test", "two"))
	matching, err := store.CreateSession(webui.AccountSessionData{UserID: one.ID, SID: "sid-1", Expires: clk.Now().Add(time.Hour)})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	foreign, err := store.CreateSession(webui.AccountSessionData{UserID: two.ID, SID: "sid-1", Expires: clk.Now().Add(time.Hour)})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	revoked, err := store.RevokeBySID("https://id.example.test", "sid-1")
	if err != nil {
		t.Fatalf("RevokeBySID: %v", err)
	}
	if len(revoked) != 1 || revoked[0] != one.ID {
		t.Fatalf("revoked = %v, want [%s]", revoked, one.ID)
	}
	if _, _, err := store.Session(matching); !errors.Is(err, webui.ErrAccountNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if _, _, err := store.Session(foreign); err != nil {
		t.Fatalf("Session: %v", err)
	}
	if revoked, err := store.RevokeBySID("", "sid-1"); err != nil || revoked != nil {
		t.Fatalf("RevokeBySID = %v, %v", revoked, err)
	}
}

func TestRevokeBySubject(t *testing.T) {
	store, clk := openStore(t)
	one := upsert(t, store, identity("https://id.example.test", "one"))
	two := upsert(t, store, identity("https://id.example.test", "two"))
	matching, err := store.CreateSession(webui.AccountSessionData{UserID: one.ID, Expires: clk.Now().Add(time.Hour)})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	other, err := store.CreateSession(webui.AccountSessionData{UserID: two.ID, Expires: clk.Now().Add(time.Hour)})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := store.RevokeBySubject("https://id.example.test", "one"); err != nil {
		t.Fatalf("RevokeBySubject: %v", err)
	}
	if _, _, err := store.Session(matching); !errors.Is(err, webui.ErrAccountNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if _, _, err := store.Session(other); err != nil {
		t.Fatalf("Session: %v", err)
	}
	if _, err := store.RevokeBySubject("https://other.example.test", "one"); err != nil {
		t.Fatalf("RevokeBySubject: %v", err)
	}
}

func TestHasSessions(t *testing.T) {
	store, clk := openStore(t)
	user := upsert(t, store, identity("https://id.example.test", "sessions"))
	has, err := store.HasSessions(user.ID)
	if err != nil {
		t.Fatalf("HasSessions: %v", err)
	}
	if has {
		t.Fatal("HasSessions reported a session for an unknown user")
	}
	token, err := store.CreateSession(webui.AccountSessionData{UserID: user.ID, Expires: clk.Now().Add(time.Hour)})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	has, err = store.HasSessions(user.ID)
	if err != nil {
		t.Fatalf("HasSessions: %v", err)
	}
	if !has {
		t.Fatal("HasSessions missed the live session")
	}
	store.SetClock(func() time.Time { return clk.Now().Add(2 * time.Hour) })
	has, err = store.HasSessions(user.ID)
	if err != nil {
		t.Fatalf("HasSessions: %v", err)
	}
	if has {
		t.Fatal("HasSessions counted an expired session")
	}
	if err := store.DeleteSession(token); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
}
