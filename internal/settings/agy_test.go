package settings

import (
	"context"
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings/agy"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func TestAgyCompleteRejectsARejectedCode(t *testing.T) {
	s := newAgyService(t)
	if _, err := s.AgyStart(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	s.exchange = func(context.Context, spec.Doer, agy.Credentials, string, string) (agy.TokenFile, error) {
		return agy.TokenFile{}, agy.ErrCodeRejected
	}
	if _, err := s.AgyComplete(context.Background(), "code", ""); !errors.Is(err, agy.ErrCodeRejected) {
		t.Fatalf("Complete error = %v", err)
	}
	if s.AgyLoginAvailable() && s.pending != nil {
		t.Fatal("a rejected code kept the pending sign-in")
	}
}

func TestAgyCompleteWrapsExchangeErrors(t *testing.T) {
	s := newAgyService(t)
	if _, err := s.AgyStart(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	s.exchange = func(context.Context, spec.Doer, agy.Credentials, string, string) (agy.TokenFile, error) {
		return agy.TokenFile{}, errors.New("dial tcp: timeout")
	}
	_, err := s.AgyComplete(context.Background(), "code", "")
	if !errors.Is(err, agy.ErrNetwork) {
		t.Fatalf("error = %v, want the network sentinel", err)
	}
	if got := agy.ErrorMessage(err); got != "Could not reach Google" {
		t.Fatalf("message = %q", got)
	}
}

func TestAgyCompleteWritesToken(t *testing.T) {
	s := newAgyService(t)
	email := "operator@example.test"
	stubAgyExchange(t, s, testkit.IDToken(email))
	if !s.AgyLoginAvailable() {
		t.Fatal("LoginAvailable = false")
	}
	url, err := s.AgyStart()
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !strings.HasPrefix(url, agy.AuthURL+"?") {
		t.Fatalf("authorize url = %q", url)
	}
	got, err := s.AgyComplete(context.Background(), "code", "")
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if got != email {
		t.Fatalf("email = %q, want %q", got, email)
	}
	path := agent.AgyAccountTokenPath(s.AgentDir, DefaultAccount)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat token: %v", err)
	}
	if info.Mode().Perm() != 0o600 && runtime.GOOS != "windows" {
		t.Fatalf("token mode = %04o, want 0600", info.Mode().Perm())
	}
	if identity := s.AgyIdentity(""); identity != email {
		t.Fatalf("identity = %q, want %q", identity, email)
	}
	if _, err := s.AgyComplete(context.Background(), "code", ""); err == nil {
		t.Fatal("Complete accepted a second completion")
	}
}

func TestAgyConnected(t *testing.T) {
	s := newAgyService(t)
	if s.AgyConnected("") {
		t.Fatal("Connected = true without a token")
	}
	if err := s.AgySaveToken("pasted-token", ""); err != nil {
		t.Fatalf("SaveToken: %v", err)
	}
	if !s.AgyConnected("") {
		t.Fatal("Connected = false after pasting a token")
	}
	if identity := s.AgyIdentity(""); identity != "" {
		t.Fatalf("identity = %q, want empty for a pasted token", identity)
	}
	if err := s.AgyLogout(""); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if s.AgyConnected("") {
		t.Fatal("Connected = true after logout")
	}
}

func TestAgyIdentityNeedsAToken(t *testing.T) {
	s := newAgyService(t)
	if identity := s.AgyIdentity(""); identity != "" {
		t.Fatalf("identity = %q, want empty", identity)
	}
}

func TestAgyLogoutRemovesTheToken(t *testing.T) {
	s := newAgyService(t)
	stubAgyExchange(t, s, testkit.IDToken("operator@example.test"))
	if _, err := s.AgyStart(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := s.AgyComplete(context.Background(), "code", ""); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if err := s.AgyLogout(""); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if _, err := os.Stat(agent.AgyAccountTokenPath(s.AgentDir, DefaultAccount)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("token still exists: %v", err)
	}
	if err := s.AgyLogout(""); err != nil {
		t.Fatalf("second Logout: %v", err)
	}
	if identity := s.AgyIdentity(""); identity != "" {
		t.Fatalf("identity after logout = %q", identity)
	}
}

func TestAgySaveToken(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open settings: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close settings: %v", err)
		}
	})
	s := NewConfigService(store, t.TempDir(), t.TempDir(), nil)
	if s.AgyLoginAvailable() {
		t.Fatal("LoginAvailable = true without a source")
	}
	if err := s.AgySaveToken("   ", ""); err == nil {
		t.Fatal("SaveToken accepted an empty token")
	}
	if err := s.AgySaveToken(strings.Repeat("x", agy.MaxToken+1), ""); err == nil {
		t.Fatal("SaveToken accepted an oversized token")
	}
	if err := s.AgySaveToken("  pasted-token  ", ""); err != nil {
		t.Fatalf("SaveToken: %v", err)
	}
	data, err := os.ReadFile(agent.AgyAccountTokenPath(s.AgentDir, DefaultAccount))
	if err != nil {
		t.Fatalf("read token: %v", err)
	}
	if string(data) != "pasted-token" {
		t.Fatalf("token = %q", data)
	}
	info, err := os.Stat(agent.AgyAccountTokenPath(s.AgentDir, DefaultAccount))
	if err != nil {
		t.Fatalf("stat token: %v", err)
	}
	if info.Mode().Perm() != 0o600 && runtime.GOOS != "windows" {
		t.Fatalf("token mode = %04o, want 0600", info.Mode().Perm())
	}
	if err := s.AgyLogout(""); err != nil {
		t.Fatalf("Logout: %v", err)
	}
}

func TestAgySignInBindsToAnAccount(t *testing.T) {
	s := newAgyService(t)
	email := "work@example.test"
	stubAgyExchange(t, s, testkit.IDToken(email))
	login := agyLogin{s: s}.For("work")
	if _, err := login.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := login.Complete(context.Background(), "code"); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if _, err := os.Stat(agent.AgyAccountTokenPath(s.AgentDir, "work")); err != nil {
		t.Fatalf("stat work token: %v", err)
	}
	if got := s.AgyIdentity("work"); got != email {
		t.Fatalf("work identity = %q, want %q", got, email)
	}
	if s.AgyConnected(DefaultAccount) {
		t.Fatal("Connected(default) = true after signing in only work")
	}
	account, ok, err := s.Store.Account(spec.ProviderAntigravity, "work")
	if err != nil || !ok || account.Name != email || account.Kind != AccountKindGrant {
		t.Fatalf("work account = %+v, %v, %v, want grant named %q", account, ok, err, email)
	}
}

func newAgyService(t *testing.T) *ConfigService {
	t.Helper()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open settings: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close settings: %v", err)
		}
	})
	s := NewConfigService(store, t.TempDir(), t.TempDir(), agy.NewStaticSource(agy.Credentials{ClientID: "client", Secrets: []string{"secret"}}))
	s.Now = func() time.Time { return time.Unix(1700000000, 0) }
	return s
}

func stubAgyExchange(t *testing.T, s *ConfigService, idToken string) {
	t.Helper()
	s.exchange = func(context.Context, spec.Doer, agy.Credentials, string, string) (agy.TokenFile, error) {
		return agy.TokenFile{
			Token: agy.Token{
				AccessToken:  "access",
				TokenType:    "Bearer",
				RefreshToken: "refresh",
				Expiry:       time.Unix(1800000000, 0),
			},
			AuthMethod: agy.AuthMethod,
			IDToken:    idToken,
		}, nil
	}
}
