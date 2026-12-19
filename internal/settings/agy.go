package settings

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings/agy"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// AgyLoginAvailable reports whether a Google sign-in can start: agy is there
// to read the credentials from, or it is missing and may be installed for it.
func (s *ConfigService) AgyLoginAvailable() bool {
	if s.OAuth == nil {
		return false
	}
	if _, err := s.OAuth.Credentials(); err == nil {
		return true
	}
	return s.agyInstallable()
}

// agyInstallable reports whether agy is missing and the user lets a sign-in
// install it.
func (s *ConfigService) agyInstallable() bool {
	if s.Store == nil {
		return false
	}
	set, err := s.Store.String("agy.path")
	if err != nil || agy.Find(set) != "" {
		return false
	}
	install, err := s.Store.Bool("agy.auto_install")
	return err == nil && install
}

// agyCredentials reads the sign-in credentials from agy, installing agy first
// when it is missing and agy.auto_install allows it.
func (s *ConfigService) agyCredentials(ctx context.Context) (agy.Credentials, error) {
	if s.OAuth == nil {
		return agy.Credentials{}, agy.ErrSignInUnavailable
	}
	creds, err := s.OAuth.Credentials()
	if err == nil || !s.agyInstallable() {
		return creds, err
	}
	base, err := s.Store.String("agy.install_base_url")
	if err != nil {
		return agy.Credentials{}, err
	}
	install := s.installAgy
	if install == nil {
		install = agy.NewInstallManager().Ensure
	}
	result := install(ctx, agy.InstallConfig{AgentDir: s.AgentDir, AutoInstall: true, InstallBaseURL: base})
	if result.Path == "" {
		if ctx.Err() != nil {
			return agy.Credentials{}, ctx.Err()
		}
		return agy.Credentials{}, agy.ErrInstallFailed
	}
	return s.OAuth.Credentials()
}

func (s *ConfigService) AgyStart(ctx context.Context) (string, error) {
	s.defaults()
	creds, err := s.agyCredentials(ctx)
	if err != nil && !errors.Is(err, agy.ErrInstallFailed) && ctx.Err() == nil {
		err = agy.ErrSignInUnavailable
	}
	if err != nil {
		return "", err
	}
	pending, err := agy.NewPending(s.Now(), agy.LoginTTL)
	if err != nil {
		return "", fmt.Errorf("configops: start the antigravity sign-in: %w", err)
	}
	s.mu.Lock()
	s.pending = &pending
	s.mu.Unlock()
	return agy.AuthCodeURL(creds, pending), nil
}

func (s *ConfigService) AgyComplete(ctx context.Context, code, account string) (string, error) {
	s.defaults()
	if s.OAuth == nil {
		return "", agy.ErrSignInUnavailable
	}
	creds, err := s.OAuth.Credentials()
	if err != nil {
		return "", agy.ErrSignInUnavailable
	}
	pending, ok := s.agyPending()
	if !ok {
		return "", fmt.Errorf("configops: start the antigravity sign-in first")
	}
	normalized, err := agy.NormalizeCode(code, pending.State)
	if err != nil {
		s.clearAgyPending(pending.State, err)
		return "", err
	}
	exchange := s.exchange
	if exchange == nil {
		exchange = agy.Exchange
	}
	exchangeCtx, cancel := context.WithTimeout(ctx, agy.ExchangeWait)
	defer cancel()
	token, err := exchange(exchangeCtx, s.Doer, creds, normalized, pending.Verifier)
	if err != nil {
		s.clearAgyPending(pending.State, err)
		return "", agy.WrapExchange(err)
	}
	data, err := token.Marshal()
	if err != nil {
		return "", fmt.Errorf("configops: encode the antigravity token: %w", err)
	}
	slug, err := s.agyAccount(account)
	if err != nil {
		return "", err
	}
	path := agent.AgyAccountTokenPath(s.AgentDir, slug)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", fmt.Errorf("configops: prepare the token folder: %w", err)
	}
	if err := fileio.WriteAtomic(path, data, 0o600); err != nil {
		return "", fmt.Errorf("configops: save the token: %w", err)
	}
	email := agy.Email(token.IDToken)
	if err := s.saveAgyAccount(slug, email); err != nil {
		return "", err
	}
	if s.AgySignedIn != nil {
		s.AgySignedIn()
	}
	s.clearAgyPending(pending.State, nil)
	return email, nil
}

func (s *ConfigService) AgySaveToken(raw, account string) error {
	value := strings.TrimSpace(raw)
	switch {
	case value == "":
		return fmt.Errorf("configops: paste the antigravity token first")
	case len(value) > agy.MaxToken:
		return fmt.Errorf("configops: the token exceeds the 64 KiB limit")
	}
	slug, err := s.agyAccount(account)
	if err != nil {
		return err
	}
	path := agent.AgyAccountTokenPath(s.AgentDir, slug)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("configops: prepare the token folder: %w", err)
	}
	if err := fileio.WriteAtomic(path, []byte(value), 0o600); err != nil {
		return fmt.Errorf("configops: save the token: %w", err)
	}
	return s.saveAgyAccount(slug, agy.TokenEmail([]byte(value)))
}

func (s *ConfigService) saveAgyAccount(slug, name string) error {
	if s.Store == nil {
		return nil
	}
	if err := s.Store.UpdateAccount(spec.ProviderAntigravity, slug, name, AccountKindGrant, ""); err != nil {
		return fmt.Errorf("configops: save the antigravity account: %w", err)
	}
	return nil
}

func (s *ConfigService) AgyConnected(account string) bool {
	path, err := s.agyPath(account)
	if err != nil {
		return false
	}
	_, err = os.Stat(path)
	return err == nil
}

func (s *ConfigService) AgyIdentity(account string) string {
	path, err := s.agyPath(account)
	if err != nil {
		return ""
	}
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(file, agy.MaxToken))
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		return ""
	}
	return agy.TokenEmail(data)
}

func (s *ConfigService) AgyLogout(account string) error {
	path, err := s.agyPath(account)
	if errors.Is(err, agy.ErrSignInUnavailable) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("configops: remove the antigravity token: %w", err)
	}
	return nil
}

func (s *ConfigService) agyPath(account string) (string, error) {
	slug, err := s.agyAccount(account)
	if err != nil {
		return "", err
	}
	return agent.AgyAccountTokenPath(s.AgentDir, slug), nil
}

func (s *ConfigService) agyAccount(account string) (string, error) {
	if strings.TrimSpace(s.AgentDir) == "" {
		return "", agy.ErrSignInUnavailable
	}
	if account != "" {
		return account, nil
	}
	if s.Store != nil {
		rec, ok, err := s.Store.Account(spec.ProviderAntigravity, "")
		if err != nil {
			return "", err
		}
		if ok && rec.Slug != "" {
			return rec.Slug, nil
		}
	}
	return DefaultAccount, nil
}

func (s *ConfigService) agyPending() (agy.Pending, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending == nil {
		return agy.Pending{}, false
	}
	if s.pending.Expired(s.Now()) {
		s.pending = nil
		return agy.Pending{}, false
	}
	return *s.pending, true
}

func (s *ConfigService) clearAgyPending(state string, err error) {
	if err != nil && !errors.Is(err, agy.ErrCodeRejected) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending != nil && s.pending.State == state {
		s.pending = nil
	}
}

// AgyUpdateNow installs or updates the agy this configuration uses.
func (s *ConfigService) AgyUpdateNow(ctx context.Context) (agy.Update, error) {
	path, err := s.Store.String("agy.path")
	if err != nil {
		return agy.Update{}, err
	}
	base, err := s.Store.String("agy.install_base_url")
	if err != nil {
		return agy.Update{}, err
	}
	return agy.NewInstallManager().UpdateNow(ctx, agy.InstallConfig{AgentDir: s.AgentDir, Path: path, InstallBaseURL: base})
}

// UpdateAgy looks after agy for a serving process: it updates agy when the
// interval elapsed. It never installs a missing agy: only a Google sign-in does.
// It returns the resolved binary path, or an empty string when nothing was
// resolved, so the caller can still start with the host default.
func UpdateAgy(ctx context.Context, agentDir string, store *Store, logger *slog.Logger) (string, error) {
	agyPath, err := store.String("agy.path")
	if err != nil {
		return "", err
	}
	autoUpdate, err := store.Bool("agy.auto_update")
	if err != nil {
		return "", err
	}
	updateInterval, err := store.Duration("agy.update_interval")
	if err != nil {
		return "", err
	}
	retryInterval, err := store.Duration("agy.retry_interval")
	if err != nil {
		return "", err
	}
	installBaseURL, err := store.String("agy.install_base_url")
	if err != nil {
		return "", err
	}
	result := agy.NewInstallManager().Ensure(ctx, agy.InstallConfig{
		AgentDir:       agentDir,
		Path:           agyPath,
		AutoUpdate:     autoUpdate,
		UpdateInterval: updateInterval,
		RetryInterval:  retryInterval,
		InstallBaseURL: installBaseURL,
		Logger:         logger,
	})
	return result.Path, nil
}
