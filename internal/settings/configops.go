package settings

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

type ConfigService struct {
	Store    *Store
	AgentDir string
	Home     string
	OAuth    *AgySource
	Doer     AgyDoer
	Now      func() time.Time
	Getenv   func(string) string
	// LookPath resolves a provider command for providers that run as local
	// subprocesses. It defaults to exec.LookPath and is injectable in tests.
	LookPath func(string) (string, error)
	// Policy decides which backends and providers are visible here. It is the
	// same policy the run itself enforces, so a disabled backend cannot appear
	// in a catalog the rest of the system would refuse to use.
	Policy agent.BackendPolicy
	// AgyCatalog replaces Antigravity model discovery. It is an optional test
	// hook; when nil the agy catalog is used.
	AgyCatalog func(context.Context) ([]spec.Model, error)

	mu       sync.Mutex
	pending  *AgyPending
	exchange func(ctx context.Context, doer AgyDoer, creds AgyCredentials, code, verifier string) (AgyTokenFile, error)
}

func NewConfigService(store *Store, agentDir, home string, oauth *AgySource) *ConfigService {
	s := &ConfigService{Store: store, AgentDir: agentDir, Home: home, OAuth: oauth}
	s.defaults()
	return s
}

func (s *ConfigService) defaults() {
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
		s.exchange = AgyExchange
	}
}

func (s *ConfigService) Settings() ([]Entry, error) {
	if s.Store == nil {
		return nil, fmt.Errorf("configops: the settings store is required")
	}
	return s.Store.Entries()
}

func (s *ConfigService) Set(key, value string) (bool, error) {
	if Deprecated(key) {
		return false, nil
	}
	def, ok := Lookup(key)
	if !ok {
		return false, fmt.Errorf("configops: unknown setting %q", key)
	}
	if s.Store == nil {
		return false, fmt.Errorf("configops: the settings store is required")
	}
	if err := s.Store.Set(key, value); err != nil {
		return def.Apply == ApplyRestart, err
	}
	return def.Apply == ApplyRestart, nil
}

func (s *ConfigService) Unset(key string) (bool, error) {
	if Deprecated(key) {
		if s.Store == nil {
			return false, fmt.Errorf("configops: the settings store is required")
		}
		return false, s.Store.Unset(key)
	}
	def, ok := Lookup(key)
	if !ok {
		return false, fmt.Errorf("configops: unknown setting %q", key)
	}
	if s.Store == nil {
		return false, fmt.Errorf("configops: the settings store is required")
	}
	if err := s.Store.Unset(key); err != nil {
		return def.Apply == ApplyRestart, err
	}
	return def.Apply == ApplyRestart, nil
}
