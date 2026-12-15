package webui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	basepkg "github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	specpkg "github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const (
	SaaSAntigravityOwn    = "own"
	SaaSAntigravityShared = "shared"
	SaaSAntigravityOff    = "off"
)

var (
	ErrSaaSManagerClosed  = errors.New("saas: the manager is closed")
	ErrNilContext         = errors.New("webui: the context is nil")
	ErrSaaSInvalidDataDir = errors.New("saas: the data directory is required")
	ErrSaaSInvalidUserID  = errors.New("saas: the user identifier is invalid")
	ErrSaaSInvalidMode    = errors.New("saas: the antigravity mode is invalid")
	ErrSaaSTenantBuild    = errors.New("saas: the tenant could not be built")
)

var userIDPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)

type SaaSOptions struct {
	DataDir          string
	Accounts         *AccountStore
	Logger           *slog.Logger
	AntigravityMode  string
	AgyPath          string
	AntigravityOAuth *settings.AgySource
	MaxRuns          int
	FileSystem       bool
	Egress           *basepkg.NetPolicy
	Build            func(SaaSTenantSpec) (*SaaSTenant, error)
}

type SaaSTenantSpec struct {
	UserID           string
	Username         string
	Admin            bool
	Dir              string
	AgentDir         string
	Workspace        string
	Home             string
	Antigravity      string
	AgyPath          string
	AntigravityOAuth *settings.AgySource
	MaxRuns          int
	FileSystem       bool
	Egress           *basepkg.NetPolicy
	Env              []string
	Logger           *slog.Logger
	Restart          func() error
	ProviderModels   *llm.ProviderLister
}

type SaaSTenant struct {
	Spec    SaaSTenantSpec
	Dir     string
	Core    *core.Core
	Web     *Server
	Handler http.Handler
	Store   *settings.Store
}

func (t *SaaSTenant) Close(ctx context.Context) error {
	if t == nil {
		return nil
	}
	if ctx == nil {
		return ErrNilContext
	}
	var err error
	if t.Web != nil {
		t.Web.Shutdown()
		t.Web.Close()
	}
	if t.Core != nil {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		err = errors.Join(err, t.Core.Close(closeCtx))
		cancel()
	}
	if t.Store != nil {
		err = errors.Join(err, t.Store.Close())
	}
	return err
}

type SaaSManager struct {
	opts SaaSOptions
	log  *slog.Logger
	ctx  context.Context

	providerModels *llm.ProviderLister

	mu      sync.Mutex
	tenants map[string]*entry
	pending []*entry
	closed  bool
	wg      sync.WaitGroup
}

type entry struct {
	ready    chan struct{}
	tenant   *SaaSTenant
	err      error
	closed   bool
	closing  bool
	done     bool
	inflight atomic.Int64
}

func OpenSaaS(ctx context.Context, opts SaaSOptions) (*SaaSManager, error) {
	if ctx == nil {
		return nil, ErrNilContext
	}
	dir := strings.TrimSpace(opts.DataDir)
	if dir == "" {
		return nil, ErrSaaSInvalidDataDir
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, fmt.Errorf("saas: create %s: %w", abs, err)
	}
	if err := os.Chmod(abs, 0o700); err != nil {
		return nil, fmt.Errorf("saas: restrict %s: %w", abs, err)
	}
	opts.DataDir = abs
	if opts.AntigravityMode == "" {
		opts.AntigravityMode = SaaSAntigravityOwn
	}
	switch opts.AntigravityMode {
	case SaaSAntigravityOwn, SaaSAntigravityShared, SaaSAntigravityOff:
	default:
		return nil, ErrSaaSInvalidMode
	}
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if opts.Egress == nil {
		opts.Egress = &basepkg.NetPolicy{}
	}
	if opts.AntigravityMode == SaaSAntigravityShared {
		log.Warn("saas: shared antigravity mode: admins use the operator's account; other users use their own")
	}
	return &SaaSManager{
		opts:           opts,
		log:            log,
		ctx:            ctx,
		providerModels: llm.NewProviderLister(),
		tenants:        make(map[string]*entry),
	}, nil
}

func (m *SaaSManager) Handler(ctx context.Context, user User) (http.Handler, error) {
	if !userIDPattern.MatchString(user.ID) {
		return nil, ErrSaaSInvalidUserID
	}
	e, err := m.acquire(ctx, user)
	if err != nil {
		return nil, err
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer m.release(e)
		if e.tenant == nil || e.tenant.Handler == nil {
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
		e.tenant.Handler.ServeHTTP(w, r)
	}), nil
}

func (m *SaaSManager) acquire(ctx context.Context, user User) (*entry, error) {
	if ctx == nil {
		return nil, ErrNilContext
	}
	m.reap()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrSaaSManagerClosed
	}
	e := m.tenants[user.ID]
	if e == nil {
		e = &entry{ready: make(chan struct{})}
		m.tenants[user.ID] = e
		m.mu.Unlock()
		tenant, err := m.build(user)
		m.mu.Lock()
		e.tenant, e.err = tenant, err
		if err != nil {
			delete(m.tenants, user.ID)
		}
		m.mu.Unlock()
		close(e.ready)
	} else {
		m.mu.Unlock()
		select {
		case <-e.ready:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if e.err != nil {
		return nil, e.err
	}
	m.mu.Lock()
	if m.closed || e.closed {
		evicted := e.closed
		m.mu.Unlock()
		if evicted {
			m.reap()
		}
		return nil, ErrSaaSManagerClosed
	}
	e.inflight.Add(1)
	m.mu.Unlock()
	return e, nil
}

func (m *SaaSManager) release(e *entry) {
	if e == nil {
		return
	}
	if e.inflight.Add(-1) != 0 {
		return
	}
	m.mu.Lock()
	closed := e.closed
	m.mu.Unlock()
	if closed {
		m.scheduleClose(e)
	}
}

func (m *SaaSManager) build(user User) (*SaaSTenant, error) {
	spec, err := m.spec(user)
	if err != nil {
		return nil, err
	}
	build := m.opts.Build
	if build == nil {
		build = buildTenant
	}
	tenant, err := build(spec)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSaaSTenantBuild, err)
	}
	if tenant == nil {
		return nil, fmt.Errorf("%w: no tenant", ErrSaaSTenantBuild)
	}
	tenant.Spec = spec
	if tenant.Handler == nil && tenant.Web != nil {
		tenant.Handler = tenant.Web.Handler()
	}
	return tenant, nil
}

func tenantEnv(base []string, mode string) ([]string, error) {
	out := make([]string, 0, len(base)+1)
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		if strings.EqualFold(key, "HOME") || hasXDGPrefix(key) {
			continue
		}
		out = append(out, entry)
	}
	if mode != SaaSAntigravityShared {
		return out, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	if home == "" {
		return out, nil
	}
	return append(out, "HOME="+home), nil
}

func hasXDGPrefix(key string) bool {
	return strings.HasPrefix(strings.ToUpper(key), "XDG_")
}

func (m *SaaSManager) spec(user User) (SaaSTenantSpec, error) {
	base := filepath.Join(m.opts.DataDir, "users", user.ID)
	dirs := map[string]string{
		"":          base,
		"agent":     filepath.Join(base, "agent"),
		"workspace": filepath.Join(base, "workspace"),
		"home":      filepath.Join(base, "home"),
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return SaaSTenantSpec{}, fmt.Errorf("saas: create %s: %w", dir, err)
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			return SaaSTenantSpec{}, fmt.Errorf("saas: restrict %s: %w", dir, err)
		}
	}
	mode := m.opts.AntigravityMode
	if mode == SaaSAntigravityShared && !user.Admin {
		mode = SaaSAntigravityOwn
	}
	env, err := tenantEnv(core.MinimalEnv(), mode)
	if err != nil {
		return SaaSTenantSpec{}, err
	}
	spec := SaaSTenantSpec{
		UserID:      user.ID,
		Username:    user.Username,
		Admin:       user.Admin,
		Dir:         base,
		AgentDir:    dirs["agent"],
		Workspace:   dirs["workspace"],
		Home:        dirs["home"],
		Antigravity: mode,
		AgyPath:     m.opts.AgyPath,
		MaxRuns:     m.opts.MaxRuns,
		FileSystem:  m.opts.FileSystem,
		Egress:      m.opts.Egress,
		Env:         env,
		Logger:      m.log,
		Restart: func() error {
			m.Evict(user.ID)
			return nil
		},
		ProviderModels: m.providerModels,
	}
	if mode == SaaSAntigravityOwn {
		spec.AntigravityOAuth = m.opts.AntigravityOAuth
	}
	return spec, nil
}

func buildTenant(spec SaaSTenantSpec) (*SaaSTenant, error) {
	store, err := settings.Open(spec.AgentDir)
	if err != nil {
		return nil, err
	}
	options := []core.Option{
		core.WithLogger(tenantLogger(spec)),
		core.WithSettings(store),
		core.WithAgentDir(spec.AgentDir),
		core.WithAgyPath(tenantAgyPath(store, spec)),
		core.WithEnv(spec.Env),
		// Tenants never spawn arbitrary agent subprocesses, so acp providers are
		// refused for catalogs, runtimes and workers alike.
		core.WithoutACP(),
	}
	if spec.Antigravity == SaaSAntigravityOwn || spec.Antigravity == SaaSAntigravityOff {
		options = append(options, core.WithHome(spec.Home))
	}
	if spec.Antigravity == SaaSAntigravityOff {
		options = append(options, core.WithoutAntigravity())
	}
	if spec.FileSystem {
		options = append(options, core.WithFileSystem(true))
	}
	if spec.Egress != nil {
		options = append(options, core.WithDoer(spec.Egress.Client()))
	}
	c, err := core.New(options...)
	if err != nil {
		return nil, errors.Join(err, store.Close())
	}
	tenant := &SaaSTenant{Dir: spec.Dir, Core: c, Store: store}
	restart := spec.Restart
	if restart == nil {
		restart = func() error { return nil }
	}
	webServer := New(c, Options{
		Logger:           tenantLogger(spec),
		AgentDir:         spec.AgentDir,
		MaxRuns:          spec.MaxRuns,
		Settings:         store,
		AntigravityOAuth: spec.AntigravityOAuth,
		ProviderModels:   spec.ProviderModels,
		AgyModels:        tenantAgyModels(c, spec, tenantAgyAvailable(store, spec)),
		Tenant: &Tenant{
			Root:            spec.Workspace,
			Username:        spec.Username,
			Admin:           spec.Admin,
			AntigravityOff:  spec.Antigravity == SaaSAntigravityOff,
			AntigravityHome: antigravityHome(spec),
			Egress:          spec.Egress,
		},
		Restart: restart,
	})
	tenant.Web = webServer
	tenant.Handler = webServer.Handler()
	return tenant, nil
}

func tenantLogger(spec SaaSTenantSpec) *slog.Logger {
	if spec.Logger != nil {
		return spec.Logger
	}
	return slog.New(slog.DiscardHandler)
}

func antigravityHome(spec SaaSTenantSpec) string {
	if spec.Antigravity != SaaSAntigravityOwn {
		return ""
	}
	return spec.Home
}

func tenantAgyModels(c *core.Core, spec SaaSTenantSpec, available bool) interface {
	Models(context.Context) ([]specpkg.Model, error)
} {
	if spec.Antigravity == SaaSAntigravityOff || c == nil || !available {
		return nil
	}
	return c.AgyCatalog()
}

func tenantAgyPath(store *settings.Store, spec SaaSTenantSpec) string {
	if spec.AgyPath != "" {
		return spec.AgyPath
	}
	if value, err := store.String("agy.path"); err == nil {
		return value
	}
	return ""
}

// tenantAgyAvailable reports whether the agy executable a tenant would use
// actually exists, so the web UI only advertises an antigravity catalog when the
// binary is there to answer.
func tenantAgyAvailable(store *settings.Store, spec SaaSTenantSpec) bool {
	_, err := exec.LookPath(cmp.Or(strings.TrimSpace(tenantAgyPath(store, spec)), "agy"))
	return err == nil
}

func (m *SaaSManager) Evict(userID string) {
	if userID == "" {
		return
	}
	m.mu.Lock()
	e := m.tenants[userID]
	if e == nil {
		m.mu.Unlock()
		return
	}
	delete(m.tenants, userID)
	e.closed = true
	m.pending = append(m.pending, e)
	m.mu.Unlock()
	select {
	case <-e.ready:
		if e.tenant != nil && e.tenant.Web != nil {
			e.tenant.Web.Shutdown()
		}
	default:
	}
	m.reap()
}

func (m *SaaSManager) reap() {
	m.mu.Lock()
	pending := m.pending
	m.pending = nil
	m.mu.Unlock()
	var retain []*entry
	for _, e := range pending {
		select {
		case <-e.ready:
		default:
			retain = append(retain, e)
			continue
		}
		if e.tenant == nil {
			continue
		}
		if e.inflight.Load() != 0 {
			retain = append(retain, e)
			continue
		}
		m.scheduleClose(e)
	}
	if len(retain) > 0 {
		m.mu.Lock()
		m.pending = append(retain, m.pending...)
		m.mu.Unlock()
	}
}

func (m *SaaSManager) scheduleClose(e *entry) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || e.closing || e.done {
		return false
	}
	if e.tenant == nil {
		e.done = true
		return false
	}
	e.closing = true
	m.wg.Go(func() {
		if err := e.tenant.Close(m.ctx); err != nil {
			m.log.Warn("saas: close the tenant", "error", err)
		}
		m.mu.Lock()
		e.closing = false
		e.done = true
		m.mu.Unlock()
	})
	return true
}

func (m *SaaSManager) Shutdown() {
	m.mu.Lock()
	tenants := make([]*SaaSTenant, 0, len(m.tenants)+len(m.pending))
	for _, e := range m.tenants {
		select {
		case <-e.ready:
			if e.tenant != nil && e.tenant.Web != nil {
				tenants = append(tenants, e.tenant)
			}
		default:
		}
	}
	for _, e := range m.pending {
		select {
		case <-e.ready:
			if e.tenant != nil && e.tenant.Web != nil {
				tenants = append(tenants, e.tenant)
			}
		default:
		}
	}
	m.mu.Unlock()
	for _, tenant := range tenants {
		tenant.Web.Shutdown()
	}
}

func (m *SaaSManager) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	pending := append([]*entry(nil), m.pending...)
	for id, e := range m.tenants {
		e.closed = true
		pending = append(pending, e)
		delete(m.tenants, id)
	}
	m.pending = nil
	m.mu.Unlock()
	var err error
	for _, e := range pending {
		select {
		case <-e.ready:
		default:
			continue
		}
		if e.tenant == nil {
			continue
		}
		m.mu.Lock()
		if e.closing || e.done {
			m.mu.Unlock()
			continue
		}
		e.closing = true
		m.mu.Unlock()
		if e.tenant.Web != nil {
			e.tenant.Web.Shutdown()
		}
		err = errors.Join(err, e.tenant.Close(m.ctx))
		m.mu.Lock()
		e.closing = false
		e.done = true
		m.mu.Unlock()
	}
	m.wg.Wait()
	return err
}

func SaaSParseAntigravity(value string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", SaaSAntigravityOwn:
		return SaaSAntigravityOwn, nil
	case SaaSAntigravityShared:
		return SaaSAntigravityShared, nil
	case SaaSAntigravityOff:
		return SaaSAntigravityOff, nil
	}
	return "", ErrSaaSInvalidMode
}
