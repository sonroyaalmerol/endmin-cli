package webui

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	specpkg "github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const envSentinel = "ENDMIN_SAAS_ENV_SENTINEL"

func testManager(t *testing.T, opts SaaSOptions) *SaaSManager {
	t.Helper()
	if opts.DataDir == "" {
		opts.DataDir = t.TempDir()
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	m, err := OpenSaaS(t.Context(), opts)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return m
}

func testAccounts(t *testing.T) *AccountStore {
	t.Helper()
	store, err := OpenAccountStore(filepath.Join(t.TempDir(), "accounts.db"))
	if err != nil {
		t.Fatalf("accounts.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func testUser(t *testing.T, store *AccountStore, subject string, admin *bool) User {
	t.Helper()
	user, err := store.UpsertIdentity(Identity{
		Issuer:   "https://id.example.test",
		Subject:  subject,
		Username: subject,
		Email:    subject + "@example.test",
		Admin:    admin,
	})
	if err != nil {
		t.Fatalf("UpsertIdentity: %v", err)
	}
	return user
}

func requireDir(t *testing.T, dir string) {
	t.Helper()
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("Stat %s: %v", dir, err)
	}
	if !info.IsDir() {
		t.Fatalf("%s is not a directory", dir)
	}
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o700 {
		t.Fatalf("%s permissions = %o, want 700", dir, perm)
	}
}

func TestTenantsAreIsolated(t *testing.T) {
	m := testManager(t, SaaSOptions{AntigravityMode: SaaSAntigravityOwn})
	first := testUser(t, testAccounts(t), "first", nil)
	second := testUser(t, testAccounts(t), "second", nil)
	entryOne, err := m.acquire(t.Context(), first)
	entryOne.inflight.Add(-1)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	entryTwo, err := m.acquire(t.Context(), second)
	entryTwo.inflight.Add(-1)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	t.Cleanup(func() {
		m.Evict(first.ID)
		m.Evict(second.ID)
	})
	one, two := entryOne.tenant, entryTwo.tenant
	if one.Spec.AgentDir == two.Spec.AgentDir || one.Spec.Workspace == two.Spec.Workspace || one.Spec.Home == two.Spec.Home {
		t.Fatalf("tenants share directories: %+v %+v", one.Spec, two.Spec)
	}
	for _, dir := range []string{one.Dir, one.Spec.AgentDir, one.Spec.Workspace, one.Spec.Home} {
		requireDir(t, dir)
	}
	if !strings.Contains(one.Spec.AgentDir, first.ID) || !strings.Contains(two.Spec.AgentDir, second.ID) {
		t.Fatalf("the directories do not derive from the user id: %q %q", one.Spec.AgentDir, two.Spec.AgentDir)
	}
	secretName := settings.ProviderSecretName("openai")
	if err := one.Store.SetSecret(secretName, "first-secret"); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	value, ok, err := one.Store.Secret(secretName)
	if err != nil || !ok || value != "first-secret" {
		t.Fatalf("Secret = %q, %v, %v", value, ok, err)
	}
	if _, ok, err := two.Store.Secret(secretName); err != nil || ok {
		t.Fatalf("the second tenant sees the first secret: %v, %v", ok, err)
	}
	if one.Web.Handler() == nil || two.Handler == nil {
		t.Fatal("a tenant has no handler")
	}
}

func TestTenantEnvIsScrubbed(t *testing.T) {
	t.Setenv(envSentinel, "operator-secret")
	var captured SaaSTenantSpec
	m := testManager(t, SaaSOptions{
		AntigravityMode: SaaSAntigravityOwn,
		Build: func(spec SaaSTenantSpec) (*SaaSTenant, error) {
			captured = spec
			return &SaaSTenant{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}, nil
		},
	})
	user := testUser(t, testAccounts(t), "env", nil)
	handler, err := m.Handler(t.Context(), user)
	if err != nil {
		t.Fatalf("Handler: %v", err)
	}
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if captured.Env == nil {
		t.Fatal("the tenant spec has no environment")
	}
	for _, entry := range captured.Env {
		if strings.HasPrefix(entry, envSentinel+"=") {
			t.Fatalf("the tenant environment leaked the operator env: %v", captured.Env)
		}
	}
	found := false
	for _, entry := range captured.Env {
		if strings.HasPrefix(entry, "PATH=") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the tenant environment has no PATH: %v", captured.Env)
	}
}

func TestTenantEnvSharedKeepsOperatorHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no user home directory")
	}
	m := testManager(t, SaaSOptions{AntigravityMode: SaaSAntigravityShared})
	admin := true
	user := testUser(t, testAccounts(t), "shared", &admin)
	entry, err := m.acquire(t.Context(), user)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	entry.inflight.Add(-1)
	defer m.Evict(user.ID)
	found := false
	for _, value := range entry.tenant.Spec.Env {
		if value == "HOME="+home {
			found = true
		}
	}
	if !found {
		t.Fatalf("the shared mode environment has no operator HOME: %v", entry.tenant.Spec.Env)
	}
	if entry.tenant.Spec.Home != filepath.Join(m.opts.DataDir, "users", user.ID, "home") {
		t.Fatalf("shared mode home = %q", entry.tenant.Spec.Home)
	}
	if entry.tenant.Spec.Antigravity != SaaSAntigravityShared {
		t.Fatalf("mode = %q", entry.tenant.Spec.Antigravity)
	}
}

func TestTenantSharedNonAdminUsesOwn(t *testing.T) {
	m := testManager(t, SaaSOptions{AntigravityMode: SaaSAntigravityShared})
	notAdmin := false
	user := testUser(t, testAccounts(t), "shared-non-admin", &notAdmin)
	if user.Admin {
		t.Fatal("the test user is an administrator")
	}
	entry, err := m.acquire(t.Context(), user)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	entry.inflight.Add(-1)
	defer m.Evict(user.ID)
	if entry.tenant.Spec.Antigravity != SaaSAntigravityOwn {
		t.Fatalf("mode = %q", entry.tenant.Spec.Antigravity)
	}
	for _, value := range entry.tenant.Spec.Env {
		if strings.HasPrefix(value, "HOME=") {
			t.Fatalf("the non-admin tenant environment has an operator HOME: %v", entry.tenant.Spec.Env)
		}
	}
	want := filepath.Join(m.opts.DataDir, "users", user.ID, "home")
	if entry.tenant.Spec.Home != want {
		t.Fatalf("home = %q, want %q", entry.tenant.Spec.Home, want)
	}
	if entry.tenant.Core.Home() != want {
		t.Fatalf("core home = %q, want %q", entry.tenant.Core.Home(), want)
	}
}

func TestTenantEgressDefaultsGuarded(t *testing.T) {
	m := testManager(t, SaaSOptions{AntigravityMode: SaaSAntigravityOwn})
	user := testUser(t, testAccounts(t), "egress", nil)
	entry, err := m.acquire(t.Context(), user)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	entry.inflight.Add(-1)
	defer m.Evict(user.ID)
	if entry.tenant.Spec.Egress == nil {
		t.Fatal("the tenant has no egress policy")
	}
}

func TestTenantAntigravityOAuthOnlyForOwnMode(t *testing.T) {
	source := settings.NewAgyStaticSource(settings.AgyCredentials{ClientID: "client-id", Secrets: []string{"secret"}})
	own := testManager(t, SaaSOptions{AntigravityMode: SaaSAntigravityOwn, AntigravityOAuth: source})
	ownUser := testUser(t, testAccounts(t), "oauth-own", nil)
	ownEntry, err := own.acquire(t.Context(), ownUser)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	ownEntry.inflight.Add(-1)
	defer own.Evict(ownUser.ID)
	if ownEntry.tenant.Spec.AntigravityOAuth != source {
		t.Fatal("the own-mode tenant has no antigravity oauth source")
	}
	shared := testManager(t, SaaSOptions{AntigravityMode: SaaSAntigravityShared, AntigravityOAuth: source})
	admin := true
	sharedUser := testUser(t, testAccounts(t), "oauth-shared", &admin)
	sharedEntry, err := shared.acquire(t.Context(), sharedUser)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	sharedEntry.inflight.Add(-1)
	defer shared.Evict(sharedUser.ID)
	if sharedEntry.tenant.Spec.AntigravityOAuth != nil {
		t.Fatal("the shared-mode tenant has an antigravity oauth source")
	}
	notAdmin := false
	downgraded := testUser(t, testAccounts(t), "oauth-downgraded", &notAdmin)
	downgradedEntry, err := shared.acquire(t.Context(), downgraded)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	downgradedEntry.inflight.Add(-1)
	defer shared.Evict(downgraded.ID)
	if downgradedEntry.tenant.Spec.AntigravityOAuth != source {
		t.Fatal("the downgraded tenant has no antigravity oauth source")
	}
}

func TestAntigravityOffDisablesTheBackend(t *testing.T) {
	m := testManager(t, SaaSOptions{AntigravityMode: SaaSAntigravityOff})
	user := testUser(t, testAccounts(t), "off", nil)
	entry, err := m.acquire(t.Context(), user)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	entry.inflight.Add(-1)
	defer m.Evict(user.ID)
	policy := entry.tenant.Core.Registry(specpkg.ModelConfig{}).Policy()
	if !policy.DisableAntigravity {
		t.Fatal("antigravity is not disabled for an off-mode tenant")
	}
	if !policy.DisableACP {
		t.Fatal("acp is not disabled for an off-mode tenant")
	}
	if entry.tenant.Spec.Antigravity != SaaSAntigravityOff {
		t.Fatalf("mode = %q", entry.tenant.Spec.Antigravity)
	}
	if _, _, err := entry.tenant.Core.Registry(specpkg.ModelConfig{}).Resolve("antigravity/some-model"); err == nil {
		t.Fatal("an off-mode tenant still resolves antigravity models")
	}
}

func TestEveryTenantDisablesACP(t *testing.T) {
	for _, mode := range []string{SaaSAntigravityOwn, SaaSAntigravityShared, SaaSAntigravityOff} {
		t.Run(mode, func(t *testing.T) {
			m := testManager(t, SaaSOptions{AntigravityMode: mode})
			admin := true
			user := testUser(t, testAccounts(t), "acp-"+mode, &admin)
			entry, err := m.acquire(t.Context(), user)
			if err != nil {
				t.Fatalf("acquire: %v", err)
			}
			entry.inflight.Add(-1)
			defer m.Evict(user.ID)
			cfg := specpkg.ModelConfig{Providers: map[string]specpkg.Provider{
				"tenant-agent": {Kind: specpkg.ProviderKindACP, Command: "/bin/sh"},
			}}
			registry := entry.tenant.Core.Registry(cfg)
			if !registry.Policy().DisableACP {
				t.Fatal("the tenant does not disable acp")
			}
			if _, _, err := registry.Resolve("tenant-agent/some-model"); err == nil {
				t.Fatal("the tenant resolved an acp model despite the policy")
			}
			if ok, reason := registry.Runnable(t.Context())("tenant-agent/some-model"); ok || !strings.Contains(reason, "acp") {
				t.Fatalf("runnable = %v, %q; want the acp policy to refuse the model", ok, reason)
			}
			if mode != SaaSAntigravityOff && registry.Policy().DisableAntigravity {
				t.Fatal("antigravity is disabled outside off mode")
			}
		})
	}
}

func TestManagerValidation(t *testing.T) {
	if _, err := OpenSaaS(t.Context(), SaaSOptions{}); !errors.Is(err, ErrSaaSInvalidDataDir) {
		t.Fatalf("err = %v, want ErrInvalidDataDir", err)
	}
	dir := t.TempDir()
	if _, err := OpenSaaS(t.Context(), SaaSOptions{DataDir: dir, AntigravityMode: "bogus"}); !errors.Is(err, ErrSaaSInvalidMode) {
		t.Fatalf("err = %v, want ErrInvalidMode", err)
	}
	if _, err := OpenSaaS(t.Context(), SaaSOptions{DataDir: dir, AntigravityMode: SaaSAntigravityOff}); err != nil {
		t.Fatalf("Open: %v", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm&0o077 != 0 {
		t.Fatalf("data directory permissions = %o", perm)
	}
}

func TestManagerRejectsInvalidUserID(t *testing.T) {
	m := testManager(t, SaaSOptions{})
	if _, err := m.Handler(t.Context(), User{ID: "../escape"}); !errors.Is(err, ErrSaaSInvalidUserID) {
		t.Fatalf("err = %v, want ErrInvalidUserID", err)
	}
	if _, err := m.Handler(t.Context(), User{}); !errors.Is(err, ErrSaaSInvalidUserID) {
		t.Fatalf("err = %v, want ErrInvalidUserID", err)
	}
}

func TestConcurrentFirstRequestsBuildOneTenant(t *testing.T) {
	var builds atomic.Int32
	release := make(chan struct{})
	m := testManager(t, SaaSOptions{
		Build: func(spec SaaSTenantSpec) (*SaaSTenant, error) {
			builds.Add(1)
			<-release
			return &SaaSTenant{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if _, err := w.Write([]byte(spec.UserID)); err != nil {
					return
				}
			})}, nil
		},
	})
	user := testUser(t, testAccounts(t), "concurrent", nil)
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for range 16 {
		wg.Go(func() {
			handler, err := m.Handler(t.Context(), user)
			if err != nil {
				errs <- err
				return
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
			if rec.Body.String() != user.ID {
				errs <- errors.New("wrong tenant handler")
			}
		})
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("request: %v", err)
	}
	if got := builds.Load(); got != 1 {
		t.Fatalf("builds = %d, want 1", got)
	}
}

func TestRestartEvictsOnlyThatUser(t *testing.T) {
	var mu sync.Mutex
	builds := map[string]int{}
	restarts := map[string]func() error{}
	m := testManager(t, SaaSOptions{
		Build: func(spec SaaSTenantSpec) (*SaaSTenant, error) {
			mu.Lock()
			builds[spec.UserID]++
			restarts[spec.UserID] = spec.Restart
			mu.Unlock()
			return &SaaSTenant{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if _, err := w.Write([]byte(spec.UserID)); err != nil {
					return
				}
			})}, nil
		},
	})
	store := testAccounts(t)
	first := testUser(t, store, "restart-one", nil)
	second := testUser(t, store, "restart-two", nil)
	for _, user := range []User{first, second} {
		handler, err := m.Handler(t.Context(), user)
		if err != nil {
			t.Fatalf("Handler: %v", err)
		}
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}
	mu.Lock()
	restart := restarts[first.ID]
	mu.Unlock()
	if restart == nil {
		t.Fatal("the tenant spec has no restart hook")
	}
	if err := restart(); err != nil {
		t.Fatalf("restart: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		m.mu.Lock()
		_, present := m.tenants[first.ID]
		m.mu.Unlock()
		if !present {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the restart did not evict the tenant")
		}
		time.Sleep(10 * time.Millisecond)
	}
	rebuilt, err := m.Handler(t.Context(), first)
	if err != nil {
		t.Fatalf("Handler: %v", err)
	}
	rebuilt.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	mu.Lock()
	firstBuilds, secondBuilds := builds[first.ID], builds[second.ID]
	mu.Unlock()
	if firstBuilds != 2 {
		t.Fatalf("the tenant was not rebuilt: %d", firstBuilds)
	}
	if secondBuilds != 1 {
		t.Fatalf("the restart evicted an unrelated tenant: %d", secondBuilds)
	}
	other, err := m.Handler(t.Context(), second)
	if err != nil {
		t.Fatalf("Handler: %v", err)
	}
	other.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
}

func TestEvictRemovesTheTenant(t *testing.T) {
	m := testManager(t, SaaSOptions{
		Build: func(SaaSTenantSpec) (*SaaSTenant, error) {
			return &SaaSTenant{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}, nil
		},
	})
	user := testUser(t, testAccounts(t), "evict", nil)
	handler, err := m.Handler(t.Context(), user)
	if err != nil {
		t.Fatalf("Handler: %v", err)
	}
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	m.Evict(user.ID)
	m.mu.Lock()
	_, present := m.tenants[user.ID]
	m.mu.Unlock()
	if present {
		t.Fatal("the tenant is still registered after eviction")
	}
	if err := m.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

type stubAuth struct {
	store       *AccountStore
	name        string
	callbackErr error
}

func (s *stubAuth) Authenticate(_ http.ResponseWriter, r *http.Request) (User, bool) {
	cookie, err := r.Cookie(OIDCDefaultSessionCookie)
	if err != nil {
		return User{}, false
	}
	user, _, err := s.store.Session(cookie.Value)
	if err != nil {
		return User{}, false
	}
	return user, true
}

func (s *stubAuth) LoginHandler(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/signed-out", http.StatusFound)
}

func (s *stubAuth) CallbackHandler(http.ResponseWriter, *http.Request) error { return s.callbackErr }

func (s *stubAuth) Logout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(OIDCDefaultSessionCookie); err == nil {
		if err := s.store.DeleteSession(cookie.Value); err != nil {
			_ = err
		}
	}
	http.SetCookie(w, &http.Cookie{Name: OIDCDefaultSessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true})
	http.Redirect(w, r, "/signed-out", http.StatusSeeOther)
}

func (s *stubAuth) BackChannelLogout(http.ResponseWriter, *http.Request) {}

func (s *stubAuth) FrontChannelLogout(http.ResponseWriter, *http.Request) {}

func (s *stubAuth) Name() string { return s.name }

func (s *stubAuth) SignedOutPath() string { return OIDCDefaultSignedOutPath }

func newTestFront(t *testing.T, store *AccountStore, m *SaaSManager, claimAdmin bool) (*SaaSFront, *stubAuth) {
	t.Helper()
	auth := &stubAuth{store: store, name: "Test IdP"}
	front := NewSaaSFront(SaaSFrontOptions{
		Accounts:   store,
		Auth:       auth,
		Manager:    m,
		Logger:     slog.New(slog.DiscardHandler),
		ClaimAdmin: claimAdmin,
		Static:     http.NotFoundHandler(),
	})
	return front, auth
}

func sessionFor(t *testing.T, store *AccountStore, user User) *http.Cookie {
	t.Helper()
	token, err := store.CreateSession(AccountSessionData{UserID: user.ID, Expires: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	return &http.Cookie{Name: OIDCDefaultSessionCookie, Value: token}
}

func serve(front *SaaSFront, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	front.Handler().ServeHTTP(rec, req)
	return rec
}

func TestFrontRequiresAuthentication(t *testing.T) {
	store := testAccounts(t)
	user := testUser(t, store, "front", nil)
	m := testManager(t, SaaSOptions{
		Build: func(SaaSTenantSpec) (*SaaSTenant, error) {
			return &SaaSTenant{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if _, err := w.Write([]byte("tenant")); err != nil {
					return
				}
			})}, nil
		},
	})
	front, _ := newTestFront(t, store, m, false)
	rec := serve(front, httptest.NewRequest(http.MethodGet, "http://example.com/workspace", nil))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	if location := rec.Header().Get("Location"); !strings.HasPrefix(location, "/login?next=") {
		t.Fatalf("location = %q", location)
	}
	req := httptest.NewRequest(http.MethodGet, "http://example.com/workspace", nil)
	req.Header.Set("HX-Request", "true")
	rec = serve(front, req)
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("HX-Redirect") == "" {
		t.Fatalf("htmx status = %d, redirect = %q", rec.Code, rec.Header().Get("HX-Redirect"))
	}
	req = httptest.NewRequest(http.MethodGet, "http://example.com/workspace", nil)
	req.AddCookie(sessionFor(t, store, user))
	rec = serve(front, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "tenant" {
		t.Fatalf("status = %d, body = %q", rec.Code, rec.Body.String())
	}
}

func TestFrontLoginPage(t *testing.T) {
	store := testAccounts(t)
	m := testManager(t, SaaSOptions{})
	front, _ := newTestFront(t, store, m, false)
	rec := serve(front, httptest.NewRequest(http.MethodGet, "http://example.com/login?next=%2Fhistory", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Sign in with Test IdP") {
		t.Fatalf("body = %s", body)
	}
	if strings.Contains(body, "//evil") {
		t.Fatal("the login page rendered an unsafe next target")
	}
	rec = serve(front, httptest.NewRequest(http.MethodGet, "http://example.com/healthz", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "ok\n" {
		t.Fatalf("healthz = %d %q", rec.Code, rec.Body.String())
	}
}

func TestAdminDisablesUserAndEvicts(t *testing.T) {
	store := testAccounts(t)
	admin := testUser(t, store, "admin-user", nil)
	target := testUser(t, store, "target-user", nil)
	m := testManager(t, SaaSOptions{
		Build: func(SaaSTenantSpec) (*SaaSTenant, error) {
			return &SaaSTenant{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}, nil
		},
	})
	front, _ := newTestFront(t, store, m, false)
	adminCookie := sessionFor(t, store, admin)
	targetCookie := sessionFor(t, store, target)
	req := httptest.NewRequest(http.MethodGet, "http://example.com/workspace", nil)
	req.AddCookie(targetCookie)
	serve(front, req)
	req = httptest.NewRequest(http.MethodPost, "http://example.com/admin/users/"+target.ID+"/disable", nil)
	req.Header.Set("Origin", "http://example.com")
	req.AddCookie(adminCookie)
	rec := serve(front, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	stored, err := store.User(target.ID)
	if err != nil {
		t.Fatalf("User: %v", err)
	}
	if !stored.Disabled {
		t.Fatal("the user was not disabled")
	}
	req = httptest.NewRequest(http.MethodGet, "http://example.com/workspace", nil)
	req.AddCookie(targetCookie)
	rec = serve(front, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("disabled user status = %d, want a login redirect", rec.Code)
	}
	m.mu.Lock()
	_, present := m.tenants[target.ID]
	m.mu.Unlock()
	if present {
		t.Fatal("the disabled tenant was not evicted")
	}
}

func TestAdminRequiresAdmin(t *testing.T) {
	store := testAccounts(t)
	testUser(t, store, "real-admin", nil)
	user := testUser(t, store, "plain-user", nil)
	m := testManager(t, SaaSOptions{})
	front, _ := newTestFront(t, store, m, false)
	req := httptest.NewRequest(http.MethodGet, "http://example.com/admin/users", nil)
	req.AddCookie(sessionFor(t, store, user))
	rec := serve(front, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestAdminLastAdminIsReported(t *testing.T) {
	store := testAccounts(t)
	admin := testUser(t, store, "solo-admin", nil)
	m := testManager(t, SaaSOptions{})
	front, _ := newTestFront(t, store, m, false)
	req := httptest.NewRequest(http.MethodPost, "http://example.com/admin/users/"+admin.ID+"/admin", strings.NewReader("admin=false"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://example.com")
	req.AddCookie(sessionFor(t, store, admin))
	rec := serve(front, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), ErrLastAdmin.Error()) {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestAdminToggleIsDisabledWithClaimAdmin(t *testing.T) {
	store := testAccounts(t)
	admin := testUser(t, store, "claim-admin", nil)
	target := testUser(t, store, "claim-target", nil)
	m := testManager(t, SaaSOptions{})
	front, _ := newTestFront(t, store, m, true)
	req := httptest.NewRequest(http.MethodPost, "http://example.com/admin/users/"+target.ID+"/admin", strings.NewReader("admin=true"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://example.com")
	req.AddCookie(sessionFor(t, store, admin))
	rec := serve(front, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "managed by the identity provider claim") {
		t.Fatalf("body lacks the explanation: %s", rec.Body.String())
	}
	stored, err := store.User(target.ID)
	if err != nil {
		t.Fatalf("User: %v", err)
	}
	if stored.Admin {
		t.Fatal("the admin flag changed despite the claim-driven mode")
	}
}

func TestAdminUsersPage(t *testing.T) {
	store := testAccounts(t)
	admin := testUser(t, store, "listing-admin", nil)
	m := testManager(t, SaaSOptions{})
	front, _ := newTestFront(t, store, m, false)
	req := httptest.NewRequest(http.MethodGet, "http://example.com/admin/users", nil)
	req.AddCookie(sessionFor(t, store, admin))
	rec := serve(front, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"listing-admin", "https://id.example.test", "ACTIVE"} {
		if !strings.Contains(body, want) {
			t.Fatalf("body lacks %q", want)
		}
	}
}

func TestCrossOriginProtectionBlocksAdminPosts(t *testing.T) {
	store := testAccounts(t)
	admin := testUser(t, store, "csrf-admin", nil)
	m := testManager(t, SaaSOptions{})
	front, _ := newTestFront(t, store, m, false)
	req := httptest.NewRequest(http.MethodPost, "http://example.com/admin/users/"+admin.ID+"/disable", nil)
	req.Header.Set("Origin", "http://evil.example")
	req.AddCookie(sessionFor(t, store, admin))
	rec := serve(front, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestCloseShutsDownTenants(t *testing.T) {
	m := testManager(t, SaaSOptions{
		Build: func(SaaSTenantSpec) (*SaaSTenant, error) {
			return &SaaSTenant{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}, nil
		},
	})
	user := testUser(t, testAccounts(t), "close", nil)
	handler, err := m.Handler(t.Context(), user)
	if err != nil {
		t.Fatalf("Handler: %v", err)
	}
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	m.Shutdown()
	if err := m.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := m.Handler(t.Context(), user); !errors.Is(err, ErrSaaSManagerClosed) {
		t.Fatalf("err = %v, want ErrManagerClosed", err)
	}
}

func TestSettingsStoreIsPerTenant(t *testing.T) {
	dir := t.TempDir()
	first, err := settings.Open(filepath.Join(dir, "one"))
	if err != nil {
		t.Fatalf("settings.Open: %v", err)
	}
	defer func() { _ = first.Close() }()
	second, err := settings.Open(filepath.Join(dir, "two"))
	if err != nil {
		t.Fatalf("settings.Open: %v", err)
	}
	defer func() { _ = second.Close() }()
	if err := first.Set("default.model", "one/model"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	value, err := second.String("default.model")
	if err != nil {
		t.Fatalf("String: %v", err)
	}
	if value == "one/model" {
		t.Fatal("settings stores are not isolated")
	}
}

func TestRestartHookDoesNotDeadlock(t *testing.T) {
	m := testManager(t, SaaSOptions{})
	store := testAccounts(t)
	user := testUser(t, store, "restart-deadlock", nil)
	front, _ := newTestFront(t, store, m, false)
	cookie := sessionFor(t, store, user)
	req := httptest.NewRequest(http.MethodGet, "http://example.com/workspace", nil)
	req.AddCookie(cookie)
	if rec := serve(front, req); rec.Code != http.StatusOK {
		t.Fatalf("workspace status = %d: %s", rec.Code, rec.Body.String())
	}
	m.mu.Lock()
	entry := m.tenants[user.ID]
	m.mu.Unlock()
	if entry == nil {
		t.Fatal("the tenant was not registered")
	}
	req = httptest.NewRequest(http.MethodPost, "http://example.com/config/restart", nil)
	req.Header.Set("Origin", "http://example.com")
	req.AddCookie(cookie)
	if rec := serve(front, req); rec.Code != http.StatusAccepted {
		t.Fatalf("restart status = %d: %s", rec.Code, rec.Body.String())
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		m.mu.Lock()
		done := entry.done
		m.mu.Unlock()
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the restarted tenant was never closed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	req = httptest.NewRequest(http.MethodGet, "http://example.com/workspace", nil)
	req.AddCookie(cookie)
	if rec := serve(front, req); rec.Code != http.StatusOK {
		t.Fatalf("rebuilt status = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestEvictedTenantClosesAfterInflightRequest(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	m := testManager(t, SaaSOptions{
		Build: func(SaaSTenantSpec) (*SaaSTenant, error) {
			return &SaaSTenant{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				close(started)
				<-release
			})}, nil
		},
	})
	user := testUser(t, testAccounts(t), "inflight", nil)
	entry, err := m.acquire(t.Context(), user)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	go func() {
		entry.tenant.Handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
		m.release(entry)
	}()
	<-started
	m.Evict(user.ID)
	m.mu.Lock()
	done := entry.done
	m.mu.Unlock()
	if done {
		t.Fatal("the tenant closed while a request was in flight")
	}
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		m.mu.Lock()
		done = entry.done
		m.mu.Unlock()
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the evicted tenant was never closed")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAdminToggleUpdatesHeaderWithoutRebuild(t *testing.T) {
	store := testAccounts(t)
	admin := testUser(t, store, "toggle-admin", nil)
	target := testUser(t, store, "toggle-target", nil)
	m := testManager(t, SaaSOptions{})
	front, _ := newTestFront(t, store, m, false)
	targetCookie := sessionFor(t, store, target)
	req := httptest.NewRequest(http.MethodGet, "http://example.com/workspace", nil)
	req.AddCookie(targetCookie)
	if rec := serve(front, req); rec.Code != http.StatusOK {
		t.Fatalf("workspace status = %d: %s", rec.Code, rec.Body.String())
	}
	m.mu.Lock()
	before := m.tenants[target.ID]
	m.mu.Unlock()
	if before == nil {
		t.Fatal("the tenant was not registered")
	}
	req = httptest.NewRequest(http.MethodPost, "http://example.com/admin/users/"+target.ID+"/admin", strings.NewReader("admin=true"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://example.com")
	req.AddCookie(sessionFor(t, store, admin))
	if rec := serve(front, req); rec.Code != http.StatusSeeOther {
		t.Fatalf("toggle status = %d: %s", rec.Code, rec.Body.String())
	}
	stored, err := store.User(target.ID)
	if err != nil {
		t.Fatalf("User: %v", err)
	}
	if !stored.Admin {
		t.Fatal("the admin flag did not change")
	}
	req = httptest.NewRequest(http.MethodGet, "http://example.com/workspace", nil)
	req.AddCookie(targetCookie)
	rec := serve(front, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("workspace status = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "toggle-target") {
		t.Fatalf("the header does not show the username: %s", body)
	}
	if !strings.Contains(body, `href="/admin/users"`) {
		t.Fatalf("the header hides the admin link from a new administrator: %s", body)
	}
	m.mu.Lock()
	after := m.tenants[target.ID]
	m.mu.Unlock()
	if after != before {
		t.Fatal("the admin toggle rebuilt the tenant")
	}
}

func TestTenantBuildErrorIsNotDisclosed(t *testing.T) {
	store := testAccounts(t)
	user := testUser(t, store, "build-failure", nil)
	dir := t.TempDir()
	m := testManager(t, SaaSOptions{
		DataDir: dir,
		Build: func(spec SaaSTenantSpec) (*SaaSTenant, error) {
			return nil, fmt.Errorf("cannot prepare %s", spec.Dir)
		},
	})
	front, _ := newTestFront(t, store, m, false)
	req := httptest.NewRequest(http.MethodGet, "http://example.com/workspace", nil)
	req.AddCookie(sessionFor(t, store, user))
	rec := serve(front, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, m.opts.DataDir) || strings.Contains(body, "cannot prepare") {
		t.Fatalf("the response disclosed the build failure: %s", body)
	}
	if !strings.Contains(body, "Internal Server Error") {
		t.Fatalf("the response lacks the generic message: %s", body)
	}
}

func TestCallbackErrorsAreCategorized(t *testing.T) {
	store := testAccounts(t)
	m := testManager(t, SaaSOptions{})
	front, auth := newTestFront(t, store, m, false)
	cases := []struct {
		err     error
		status  int
		message string
	}{
		{fmt.Errorf("%w: detail", ErrOIDCDenied), http.StatusBadRequest, "denied by the identity provider"},
		{fmt.Errorf("%w: detail", ErrOIDCInvalidState), http.StatusBadRequest, "sign-in expired"},
		{fmt.Errorf("%w: detail", ErrOIDCDisallowed), http.StatusForbidden, "not allowed"},
		{fmt.Errorf("%w: detail", ErrOIDCDisabled), http.StatusForbidden, "disabled"},
	}
	for _, tc := range cases {
		auth.callbackErr = tc.err
		rec := serve(front, httptest.NewRequest(http.MethodGet, "http://example.com/auth/callback", nil))
		if rec.Code != tc.status {
			t.Fatalf("%v status = %d, want %d", tc.err, rec.Code, tc.status)
		}
		body := rec.Body.String()
		if !strings.Contains(body, tc.message) {
			t.Fatalf("%v body lacks %q: %s", tc.err, tc.message, body)
		}
		if strings.Contains(body, "detail") {
			t.Fatalf("%v body leaked the error detail: %s", tc.err, body)
		}
	}
}

func TestAntigravityHomeModes(t *testing.T) {
	for _, mode := range []string{SaaSAntigravityOwn, SaaSAntigravityOff} {
		t.Run(mode, func(t *testing.T) {
			m := testManager(t, SaaSOptions{AntigravityMode: mode})
			user := testUser(t, testAccounts(t), "home-"+mode, nil)
			entry, err := m.acquire(t.Context(), user)
			if err != nil {
				t.Fatalf("acquire: %v", err)
			}
			entry.inflight.Add(-1)
			defer m.Evict(user.ID)
			if entry.tenant.Spec.Home == "" {
				t.Fatal("the tenant spec has no home")
			}
			if got := entry.tenant.Core.Home(); got != entry.tenant.Spec.Home {
				t.Fatalf("core home = %q, want %q", got, entry.tenant.Spec.Home)
			}
		})
	}
}

func TestTenantRegistryTreatsEveryKindAsAModel(t *testing.T) {
	m := testManager(t, SaaSOptions{AntigravityMode: SaaSAntigravityOwn})
	user := testUser(t, testAccounts(t), "registry-kinds", nil)
	entry, err := m.acquire(t.Context(), user)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	entry.inflight.Add(-1)
	defer m.Evict(user.ID)
	cfg := specpkg.ModelConfig{Providers: map[string]specpkg.Provider{
		"local-api": {BaseURL: "https://api.example.test/v1", APIKeyEnv: "LOCAL_API_KEY"},
	}}
	registry := entry.tenant.Core.Registry(cfg)
	apiBackend, ref, err := registry.Resolve("local-api/some-model")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if apiBackend.Kind() != specpkg.ProviderKindAPI {
		t.Fatalf("kind = %q, want api", apiBackend.Kind())
	}
	if ref.Provider != "local-api" || ref.ID != "some-model" {
		t.Fatalf("ref = %+v", ref)
	}
	antigravityBackend, ref, err := registry.Resolve("antigravity/some-model")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if antigravityBackend.Kind() != specpkg.ProviderKindAntigravity {
		t.Fatalf("kind = %q, want antigravity", antigravityBackend.Kind())
	}
	if ref.Provider != specpkg.ProviderAntigravity || ref.ID != "some-model" {
		t.Fatalf("ref = %+v", ref)
	}
	if _, ref, err := registry.Resolve("some-model"); err != nil {
		t.Fatalf("Resolve bare id: %v", err)
	} else if ref.Provider != specpkg.ProviderAntigravity {
		t.Fatalf("bare id provider = %q, want antigravity", ref.Provider)
	}
}
