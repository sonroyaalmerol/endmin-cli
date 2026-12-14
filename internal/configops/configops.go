package configops

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/agyoauth"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/backend"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

type Service struct {
	Store    *settings.Store
	AgentDir string
	Home     string
	OAuth    *agyoauth.Source
	Doer     agyoauth.Doer
	Now      func() time.Time
	Getenv   func(string) string
	// LookPath resolves a provider command for providers that run as local
	// subprocesses. It defaults to exec.LookPath and is injectable in tests.
	LookPath func(string) (string, error)
	// Policy decides which backends and providers are visible here. It is the
	// same policy the run itself enforces, so a disabled backend cannot appear
	// in a catalog the rest of the system would refuse to use.
	Policy backend.Policy
	// AgyCatalog replaces Antigravity model discovery. It is an optional test
	// hook; when nil the agy catalog is used.
	AgyCatalog func(context.Context) ([]ports.Model, error)

	mu       sync.Mutex
	pending  *agyoauth.Pending
	exchange func(ctx context.Context, doer agyoauth.Doer, creds agyoauth.Credentials, code, verifier string) (agyoauth.TokenFile, error)
}

func New(store *settings.Store, agentDir, home string, oauth *agyoauth.Source) *Service {
	s := &Service{Store: store, AgentDir: agentDir, Home: home, OAuth: oauth}
	s.defaults()
	return s
}

func (s *Service) defaults() {
	if s.Now == nil {
		s.Now = time.Now
	}
	if s.Doer == nil {
		s.Doer = &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	if s.Getenv == nil {
		s.Getenv = os.Getenv
	}
	if s.LookPath == nil {
		s.LookPath = exec.LookPath
	}
	if s.exchange == nil {
		s.exchange = agyoauth.Exchange
	}
}

func (s *Service) Settings() ([]settings.Entry, error) {
	if s.Store == nil {
		return nil, fmt.Errorf("configops: the settings store is required")
	}
	return s.Store.Entries()
}

func (s *Service) Set(key, value string) (bool, error) {
	if settings.Deprecated(key) {
		return false, nil
	}
	def, ok := settings.Lookup(key)
	if !ok {
		return false, fmt.Errorf("configops: unknown setting %q", key)
	}
	if s.Store == nil {
		return false, fmt.Errorf("configops: the settings store is required")
	}
	if err := s.Store.Set(key, value); err != nil {
		return def.Apply == settings.ApplyRestart, err
	}
	return def.Apply == settings.ApplyRestart, nil
}

func (s *Service) Unset(key string) (bool, error) {
	if settings.Deprecated(key) {
		if s.Store == nil {
			return false, fmt.Errorf("configops: the settings store is required")
		}
		return false, s.Store.Unset(key)
	}
	def, ok := settings.Lookup(key)
	if !ok {
		return false, fmt.Errorf("configops: unknown setting %q", key)
	}
	if s.Store == nil {
		return false, fmt.Errorf("configops: the settings store is required")
	}
	if err := s.Store.Unset(key); err != nil {
		return def.Apply == settings.ApplyRestart, err
	}
	return def.Apply == settings.ApplyRestart, nil
}
