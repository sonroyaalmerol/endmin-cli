package saas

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
	"github.com/sonroyaalmerol/endmin-cli/internal/accounts"
	"github.com/sonroyaalmerol/endmin-cli/internal/agyoauth"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/inventory"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/netguard"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui"
)

const (
	AntigravityOwn    = "own"
	AntigravityShared = "shared"
	AntigravityOff    = "off"

	DriverAgy = "agy"
	DriverAPI = "api"
)

var (
	ErrManagerClosed  = errors.New("saas: the manager is closed")
	ErrNilContext     = errors.New("saas: the context is nil")
	ErrInvalidDataDir = errors.New("saas: the data directory is required")
	ErrInvalidUserID  = errors.New("saas: the user identifier is invalid")
	ErrInvalidMode    = errors.New("saas: the antigravity mode is invalid")
	ErrInvalidDriver  = errors.New("saas: the driver is invalid")
	ErrTenantBuild    = errors.New("saas: the tenant could not be built")
)

var userIDPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)

type Options struct {
	DataDir          string
	Accounts         *accounts.Store
	Logger           *slog.Logger
	AntigravityMode  string
	DefaultDriver    string
	AgyPath          string
	AntigravityOAuth *agyoauth.Source
	MaxRuns          int
	FileSystem       bool
	Egress           *netguard.Policy
	Build            func(TenantSpec) (*Tenant, error)
}

type TenantSpec struct {
	UserID           string
	Username         string
	Admin            bool
	Dir              string
	AgentDir         string
	Workspace        string
	Home             string
	Antigravity      string
	Driver           string
	AgyPath          string
	AntigravityOAuth *agyoauth.Source
	MaxRuns          int
	FileSystem       bool
	Egress           *netguard.Policy
	Env              []string
	Logger           *slog.Logger
	Restart          func() error
	ProviderModels   *inventory.ProviderLister
}

type Tenant struct {
	Spec    TenantSpec
	Dir     string
	Core    *core.Core
	Web     *webui.Server
	Handler http.Handler
	Store   *settings.Store
}

func (t *Tenant) Close(ctx context.Context) error {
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

type Manager struct {
	opts Options
	log  *slog.Logger
	ctx  context.Context

	providerModels *inventory.ProviderLister

	mu      sync.Mutex
	tenants map[string]*entry
	pending []*entry
	closed  bool
	wg      sync.WaitGroup
}

type entry struct {
	ready    chan struct{}
	tenant   *Tenant
	err      error
	closed   bool
	closing  bool
	done     bool
	inflight atomic.Int64
}

func Open(ctx context.Context, opts Options) (*Manager, error) {
	if ctx == nil {
		return nil, ErrNilContext
	}
	dir := strings.TrimSpace(opts.DataDir)
	if dir == "" {
		return nil, ErrInvalidDataDir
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
		opts.AntigravityMode = AntigravityOwn
	}
	switch opts.AntigravityMode {
	case AntigravityOwn, AntigravityShared, AntigravityOff:
	default:
		return nil, ErrInvalidMode
	}
	if opts.DefaultDriver == "" {
		opts.DefaultDriver = DriverAgy
	}
	if opts.AntigravityMode == AntigravityOff {
		opts.DefaultDriver = DriverAPI
	}
	switch opts.DefaultDriver {
	case DriverAgy, DriverAPI:
	default:
		return nil, ErrInvalidDriver
	}
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if opts.Egress == nil {
		opts.Egress = &netguard.Policy{}
	}
	if opts.AntigravityMode == AntigravityShared {
		log.Warn("saas: shared antigravity mode: admins use the operator's account; other users use their own")
	}
	return &Manager{
		opts:           opts,
		log:            log,
		ctx:            ctx,
		providerModels: inventory.NewProviderLister(),
		tenants:        make(map[string]*entry),
	}, nil
}

func (m *Manager) Handler(ctx context.Context, user accounts.User) (http.Handler, error) {
	if !userIDPattern.MatchString(user.ID) {
		return nil, ErrInvalidUserID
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

func (m *Manager) acquire(ctx context.Context, user accounts.User) (*entry, error) {
	if ctx == nil {
		return nil, ErrNilContext
	}
	m.reap()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrManagerClosed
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
		return nil, ErrManagerClosed
	}
	e.inflight.Add(1)
	m.mu.Unlock()
	return e, nil
}

func (m *Manager) release(e *entry) {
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

func (m *Manager) build(user accounts.User) (*Tenant, error) {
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
		return nil, fmt.Errorf("%w: %w", ErrTenantBuild, err)
	}
	if tenant == nil {
		return nil, fmt.Errorf("%w: no tenant", ErrTenantBuild)
	}
	tenant.Spec = spec
	if tenant.Handler == nil && tenant.Web != nil {
		tenant.Handler = tenant.Web.Handler()
	}
	return tenant, nil
}

func (m *Manager) spec(user accounts.User) (TenantSpec, error) {
	base := filepath.Join(m.opts.DataDir, "users", user.ID)
	dirs := map[string]string{
		"":          base,
		"agent":     filepath.Join(base, "agent"),
		"workspace": filepath.Join(base, "workspace"),
		"home":      filepath.Join(base, "home"),
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return TenantSpec{}, fmt.Errorf("saas: create %s: %w", dir, err)
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			return TenantSpec{}, fmt.Errorf("saas: restrict %s: %w", dir, err)
		}
	}
	mode := m.opts.AntigravityMode
	if mode == AntigravityShared && !user.Admin {
		mode = AntigravityOwn
	}
	env := core.MinimalEnv()
	if mode == AntigravityShared {
		home, err := os.UserHomeDir()
		if err != nil {
			return TenantSpec{}, err
		}
		env = append(env, "HOME="+home)
	}
	spec := TenantSpec{
		UserID:      user.ID,
		Username:    user.Username,
		Admin:       user.Admin,
		Dir:         base,
		AgentDir:    dirs["agent"],
		Workspace:   dirs["workspace"],
		Home:        dirs["home"],
		Antigravity: mode,
		Driver:      m.opts.DefaultDriver,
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
	if mode == AntigravityOwn {
		spec.AntigravityOAuth = m.opts.AntigravityOAuth
	}
	return spec, nil
}

func buildTenant(spec TenantSpec) (*Tenant, error) {
	store, err := settings.Open(spec.AgentDir)
	if err != nil {
		return nil, err
	}
	driver, err := tenantDriver(store, spec)
	if err != nil {
		return nil, errors.Join(err, store.Close())
	}
	options := []core.Option{
		core.WithLogger(tenantLogger(spec)),
		core.WithSettings(store),
		core.WithAgentDir(spec.AgentDir),
		core.WithDriver(driver),
		core.WithEnv(spec.Env),
	}
	companion := tenantCompanion(driver, store, spec)
	if companion != nil {
		options = append(options, core.WithCompanionDriver(companion))
	}
	if spec.Antigravity == AntigravityOwn || spec.Antigravity == AntigravityOff {
		options = append(options, core.WithHome(spec.Home))
	}
	if spec.Antigravity == AntigravityOff {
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
	tenant := &Tenant{Dir: spec.Dir, Core: c, Store: store}
	restart := spec.Restart
	if restart == nil {
		restart = func() error { return nil }
	}
	webServer := webui.New(c, webui.Options{
		Logger:           tenantLogger(spec),
		AgentDir:         spec.AgentDir,
		MaxRuns:          spec.MaxRuns,
		Settings:         store,
		AntigravityOAuth: spec.AntigravityOAuth,
		ProviderModels:   spec.ProviderModels,
		AgyModels:        tenantAgyModels(c, spec, companion != nil || driver.Name() != DriverAPI),
		Tenant: &webui.Tenant{
			Root:            spec.Workspace,
			Username:        spec.Username,
			Admin:           spec.Admin,
			AntigravityOff:  spec.Antigravity == AntigravityOff,
			AntigravityHome: antigravityHome(spec),
			Egress:          spec.Egress,
		},
		Restart: restart,
	})
	tenant.Web = webServer
	tenant.Handler = webServer.Handler()
	return tenant, nil
}

func tenantLogger(spec TenantSpec) *slog.Logger {
	if spec.Logger != nil {
		return spec.Logger
	}
	return slog.New(slog.DiscardHandler)
}

func antigravityHome(spec TenantSpec) string {
	if spec.Antigravity != AntigravityOwn {
		return ""
	}
	return spec.Home
}

func tenantAgyModels(c *core.Core, spec TenantSpec, available bool) interface {
	Models(context.Context) ([]ports.Model, error)
} {
	if spec.Antigravity == AntigravityOff || c == nil || !available {
		return nil
	}
	return c.AgyCatalog()
}

func tenantDriver(store *settings.Store, spec TenantSpec) (core.Driver, error) {
	name := spec.Driver
	if models, err := store.ModelConfig(); err == nil {
		if value := strings.TrimSpace(models.Driver); value == DriverAgy || value == DriverAPI {
			name = value
		}
	}
	if spec.Antigravity == AntigravityOff && name != DriverAPI {
		name = DriverAPI
	}
	switch name {
	case DriverAgy:
		return core.AgyDriver(tenantAgyPath(store, spec)), nil
	case DriverAPI:
		return core.APIDriver(core.APIOptions{}), nil
	}
	return nil, ErrInvalidDriver
}

func tenantAgyPath(store *settings.Store, spec TenantSpec) string {
	if spec.AgyPath != "" {
		return spec.AgyPath
	}
	if value, err := store.String("agy.path"); err == nil {
		return value
	}
	return ""
}

func tenantCompanion(driver core.Driver, store *settings.Store, spec TenantSpec) core.Driver {
	if driver == nil {
		return nil
	}
	agyPath := tenantAgyPath(store, spec)
	available := false
	if driver.Name() == DriverAPI {
		_, err := exec.LookPath(cmp.Or(strings.TrimSpace(agyPath), "agy"))
		available = err == nil
	}
	return core.CompanionFor(driver.Name(), agyPath, spec.Antigravity == AntigravityOff, available)
}

func (m *Manager) Evict(userID string) {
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

func (m *Manager) reap() {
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

func (m *Manager) scheduleClose(e *entry) bool {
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

func (m *Manager) Shutdown() {
	m.mu.Lock()
	tenants := make([]*Tenant, 0, len(m.tenants)+len(m.pending))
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

func (m *Manager) Close() error {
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

func ParseAntigravity(value string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", AntigravityOwn:
		return AntigravityOwn, nil
	case AntigravityShared:
		return AntigravityShared, nil
	case AntigravityOff:
		return AntigravityOff, nil
	}
	return "", ErrInvalidMode
}

func ParseDriver(value string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", DriverAgy:
		return DriverAgy, nil
	case DriverAPI:
		return DriverAPI, nil
	}
	return "", ErrInvalidDriver
}
