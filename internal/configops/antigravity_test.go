package configops

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agyoauth"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

func newAgyService(t *testing.T) *Service {
	t.Helper()
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open settings: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close settings: %v", err)
		}
	})
	s := New(store, t.TempDir(), t.TempDir(), agyoauth.NewStaticSource(agyoauth.Credentials{ClientID: "client", Secrets: []string{"secret"}}))
	s.Now = func() time.Time { return time.Unix(1700000000, 0) }
	return s
}

func identityToken(t *testing.T, email string) string {
	t.Helper()
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"email":"` + email + `"}`))
	return "eyJhbGciOiJub25lIn0." + payload + ".sig"
}

func TestAgyCompleteWritesToken(t *testing.T) {
	s := newAgyService(t)
	email := "operator@example.test"
	stubAgyExchange(t, s, identityToken(t, email))
	if !s.AgyLoginAvailable() {
		t.Fatal("AgyLoginAvailable = false")
	}
	url, err := s.AgyStart()
	if err != nil {
		t.Fatalf("AgyStart: %v", err)
	}
	if !strings.HasPrefix(url, agyoauth.AuthURL+"?") {
		t.Fatalf("authorize url = %q", url)
	}
	got, err := s.AgyComplete(context.Background(), "code")
	if err != nil {
		t.Fatalf("AgyComplete: %v", err)
	}
	if got != email {
		t.Fatalf("email = %q, want %q", got, email)
	}
	path := AgyTokenPath(s.Home)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat token: %v", err)
	}
	if info.Mode().Perm() != 0o600 && runtime.GOOS != "windows" {
		t.Fatalf("token mode = %04o, want 0600", info.Mode().Perm())
	}
	if identity := s.AgyIdentity(); identity != email {
		t.Fatalf("identity = %q, want %q", identity, email)
	}
	if _, err := s.AgyComplete(context.Background(), "code"); err == nil {
		t.Fatal("AgyComplete accepted a second completion")
	}
}

func TestAgyCompleteWithoutPending(t *testing.T) {
	s := newAgyService(t)
	if _, err := s.AgyComplete(context.Background(), "code"); err == nil {
		t.Fatal("AgyComplete succeeded without a pending sign-in")
	}
}

func TestAgyCompleteRejectsARejectedCode(t *testing.T) {
	s := newAgyService(t)
	if _, err := s.AgyStart(); err != nil {
		t.Fatalf("AgyStart: %v", err)
	}
	s.exchange = func(context.Context, agyoauth.Doer, agyoauth.Credentials, string, string) (agyoauth.TokenFile, error) {
		return agyoauth.TokenFile{}, agyoauth.ErrCodeRejected
	}
	if _, err := s.AgyComplete(context.Background(), "code"); !errors.Is(err, agyoauth.ErrCodeRejected) {
		t.Fatalf("AgyComplete error = %v", err)
	}
	if s.AgyLoginAvailable() && s.pending != nil {
		t.Fatal("a rejected code kept the pending sign-in")
	}
}

func TestAgyLogoutRemovesTheToken(t *testing.T) {
	s := newAgyService(t)
	stubAgyExchange(t, s, identityToken(t, "operator@example.test"))
	if _, err := s.AgyStart(); err != nil {
		t.Fatalf("AgyStart: %v", err)
	}
	if _, err := s.AgyComplete(context.Background(), "code"); err != nil {
		t.Fatalf("AgyComplete: %v", err)
	}
	if err := s.AgyLogout(); err != nil {
		t.Fatalf("AgyLogout: %v", err)
	}
	if _, err := os.Stat(AgyTokenPath(s.Home)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("token still exists: %v", err)
	}
	if err := s.AgyLogout(); err != nil {
		t.Fatalf("second AgyLogout: %v", err)
	}
	if identity := s.AgyIdentity(); identity != "" {
		t.Fatalf("identity after logout = %q", identity)
	}
}

func TestAgySaveToken(t *testing.T) {
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open settings: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close settings: %v", err)
		}
	})
	s := New(store, t.TempDir(), t.TempDir(), nil)
	if s.AgyLoginAvailable() {
		t.Fatal("AgyLoginAvailable = true without a source")
	}
	if err := s.AgySaveToken("   "); err == nil {
		t.Fatal("AgySaveToken accepted an empty token")
	}
	if err := s.AgySaveToken(strings.Repeat("x", maxAgyToken+1)); err == nil {
		t.Fatal("AgySaveToken accepted an oversized token")
	}
	if err := s.AgySaveToken("  pasted-token  "); err != nil {
		t.Fatalf("AgySaveToken: %v", err)
	}
	data, err := os.ReadFile(AgyTokenPath(s.Home))
	if err != nil {
		t.Fatalf("read token: %v", err)
	}
	if string(data) != "pasted-token" {
		t.Fatalf("token = %q", data)
	}
	info, err := os.Stat(AgyTokenPath(s.Home))
	if err != nil {
		t.Fatalf("stat token: %v", err)
	}
	if info.Mode().Perm() != 0o600 && runtime.GOOS != "windows" {
		t.Fatalf("token mode = %04o, want 0600", info.Mode().Perm())
	}
	if err := s.AgyLogout(); err != nil {
		t.Fatalf("AgyLogout: %v", err)
	}
}

func TestAgyIdentityNeedsAToken(t *testing.T) {
	s := newAgyService(t)
	if identity := s.AgyIdentity(); identity != "" {
		t.Fatalf("identity = %q, want empty", identity)
	}
}

func TestAgyCompleteWrapsExchangeErrors(t *testing.T) {
	s := newAgyService(t)
	if _, err := s.AgyStart(); err != nil {
		t.Fatalf("AgyStart: %v", err)
	}
	s.exchange = func(context.Context, agyoauth.Doer, agyoauth.Credentials, string, string) (agyoauth.TokenFile, error) {
		return agyoauth.TokenFile{}, errors.New("dial tcp: timeout")
	}
	_, err := s.AgyComplete(context.Background(), "code")
	if !errors.Is(err, errAgyNetwork) {
		t.Fatalf("error = %v, want the network sentinel", err)
	}
	if got := AgyErrorMessage(err); got != "Could not reach Google" {
		t.Fatalf("message = %q", got)
	}
}

func TestAgyConnected(t *testing.T) {
	s := newAgyService(t)
	if s.AgyConnected() {
		t.Fatal("AgyConnected = true without a token")
	}
	if err := s.AgySaveToken("pasted-token"); err != nil {
		t.Fatalf("AgySaveToken: %v", err)
	}
	if !s.AgyConnected() {
		t.Fatal("AgyConnected = false after pasting a token")
	}
	if identity := s.AgyIdentity(); identity != "" {
		t.Fatalf("identity = %q, want empty for a pasted token", identity)
	}
	if err := s.AgyLogout(); err != nil {
		t.Fatalf("AgyLogout: %v", err)
	}
	if s.AgyConnected() {
		t.Fatal("AgyConnected = true after logout")
	}
}

func TestAgyErrorMessage(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{agyoauth.ErrStateMismatch, "This code belongs to a different sign-in attempt"},
		{agyoauth.ErrCodeRejected, "Google rejected the code (expired or already used)"},
		{agyoauth.ErrUnavailable, "Google sign-in is not configured; set ENDMIN_ANTIGRAVITY_CLIENT_SECRET"},
		{agyoauth.ErrNoRefreshToken, "Google did not return a refresh token; sign in again"},
		{errAgyUnavailable, "antigravity sign-in is not available"},
		{fmt.Errorf("%w: %w", errAgyNetwork, errors.New("dial")), "Could not reach Google"},
		{errors.New("configops: paste the antigravity token first"), "paste the antigravity token first"},
		{errors.New("other"), "other"},
	}
	for _, tc := range cases {
		if got := AgyErrorMessage(tc.err); got != tc.want {
			t.Fatalf("AgyErrorMessage(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

func stubAgyExchange(t *testing.T, s *Service, idToken string) {
	t.Helper()
	s.exchange = func(context.Context, agyoauth.Doer, agyoauth.Credentials, string, string) (agyoauth.TokenFile, error) {
		return agyoauth.TokenFile{
			Token: agyoauth.Token{
				AccessToken:  "access",
				TokenType:    "Bearer",
				RefreshToken: "refresh",
				Expiry:       time.Unix(1800000000, 0),
			},
			AuthMethod: agyoauth.AuthMethod,
			IDToken:    idToken,
		}, nil
	}
}
