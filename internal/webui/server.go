package webui

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/agyoauth"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/inventory"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
)

const maxRequestBody = 1 << 20

type Options struct {
	Logger            *slog.Logger
	AgentDir          string
	DefaultModel      string
	DefaultEffort     string
	DefaultCwd        string
	AddDirs           []string
	PermissionTimeout time.Duration
	CancelGrace       time.Duration
	MaxRuns           int
	Settings          *settings.Store
	Restart           func() error
	Tenant            *Tenant
	AntigravityOAuth  *agyoauth.Source
	ProviderModels    *inventory.ProviderLister
	AgyModels         interface {
		Models(context.Context) ([]ports.Model, error)
	}
}

type Server struct {
	core    *core.Core
	opts    Options
	log     *slog.Logger
	store   *store
	assets  *assets
	mux     *http.ServeMux
	handler http.Handler

	tenantRoot string

	agyMu          sync.Mutex
	agyPending     *agyoauth.Pending
	providerTestMu sync.Mutex

	modelsMu     sync.Mutex
	models       []core.Model
	modelsLoaded bool
	modelsAt     time.Time
	now          func() time.Time
	wg           sync.WaitGroup
	doneOnce     sync.Once
	done         chan struct{}

	restartSnapshot map[string]string
}

func New(c *core.Core, o Options) *Server {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.MaxRuns <= 0 {
		o.MaxRuns = defaultMaxRuns
	}
	if o.Tenant != nil {
		tenant := *o.Tenant
		root, err := tenantRootDir(tenant.Root)
		if err != nil {
			panic(err)
		}
		tenant.Root = root
		o.Tenant = &tenant
		o.DefaultCwd = root
	}
	if o.DefaultCwd == "" {
		if cwd, err := os.Getwd(); err == nil {
			o.DefaultCwd = cwd
		}
	}
	a, err := newAssets()
	if err != nil {
		panic(err)
	}
	s := &Server{
		core:            c,
		opts:            o,
		log:             o.Logger,
		store:           newStore(o.MaxRuns),
		assets:          a,
		mux:             http.NewServeMux(),
		now:             time.Now,
		done:            make(chan struct{}),
		restartSnapshot: snapshotRestart(o.Settings, o.Logger, o.Tenant != nil),
	}
	if o.Tenant != nil {
		s.tenantRoot = o.Tenant.Root
	}
	s.routes()
	var h http.Handler = s.mux
	h = http.NewCrossOriginProtection().Handler(h)
	h = s.withSecurity(h)
	h = s.withBodyLimit(h)
	h = s.withLogging(h)
	s.handler = h
	return s
}

func (s *Server) Handler() http.Handler {
	return s.handler
}

func (s *Server) Shutdown() {
	s.doneOnce.Do(func() { close(s.done) })
}

func (s *Server) Close() {
	s.Shutdown()
	s.wg.Wait()
	s.store.close()
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/workspace", http.StatusFound)
	})
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if _, err := w.Write([]byte("ok\n")); err != nil {
			s.log.Warn("healthz write failed", "error", err)
		}
	})
	s.mux.Handle("GET /static/", http.StripPrefix("/static/", s.assets.handler()))
	s.mux.HandleFunc("GET /workspace", s.handleWorkspace)
	s.mux.HandleFunc("GET /workspace/conversations", s.handleConversations)
	s.mux.HandleFunc("GET /workspace/{id}", s.handleWorkspaceRun)
	s.mux.HandleFunc("GET /history", s.handleHistory)
	s.mux.HandleFunc("GET /history/{id}", s.handleHistoryRun)
	s.mux.HandleFunc("GET /flows", s.handleFlowList)
	s.mux.HandleFunc("GET /flows/{id}", s.handleFlowPage)
	s.mux.HandleFunc("GET /workflow", s.handleWorkflow)
	s.mux.HandleFunc("GET /workflow/file", s.handleWorkflowFile)
	s.mux.HandleFunc("GET /workflow/runs/{id}", s.handleWorkflowRun)
	s.mux.HandleFunc("GET /workflow/runs/{id}/export", s.handleWorkflowExport)
	s.mux.HandleFunc("GET /fs/dirs", s.handleDirs)
	s.mux.HandleFunc("POST /fs/mkdir", s.handleMkdir)
	s.mux.HandleFunc("GET /config", s.handleConfig)
	s.mux.HandleFunc("POST /config/abort-all", s.handleAbortAll)
	s.mux.HandleFunc("POST /config/restart", s.handleConfigRestart)
	s.mux.HandleFunc("POST /config/settings/{key}", s.handleConfigSetting)
	s.mux.HandleFunc("POST /config/settings/{key}/reset", s.handleConfigReset)
	s.mux.HandleFunc("POST /config/models", s.handleConfigModels)
	s.mux.HandleFunc("POST /config/models/assignments", s.handleConfigAssignments)
	s.mux.HandleFunc("POST /config/models/assignments/edit", s.handleConfigAssignmentsEdit)
	s.mux.HandleFunc("GET /config/models/assignments/options", s.handleConfigAssignmentOptions)
	s.mux.HandleFunc("GET /config/providers/quick", s.handleProviderQuickFields)
	s.mux.HandleFunc("POST /config/providers/quick", s.handleProviderQuickSave)
	s.mux.HandleFunc("POST /config/providers/test", s.handleProviderTest)
	s.mux.HandleFunc("POST /config/secrets/{name...}", s.handleConfigSecret)
	s.mux.HandleFunc("GET /config/antigravity/login", s.handleAntigravityLogin)
	s.mux.HandleFunc("POST /config/antigravity/login/complete", s.handleAntigravityLoginComplete)
	s.mux.HandleFunc("POST /config/antigravity/token", s.handleAntigravityToken)
	s.mux.HandleFunc("POST /config/antigravity/token/delete", s.handleAntigravityTokenDelete)
	s.mux.HandleFunc("POST /config/close-finished", s.handleCloseFinished)
	s.mux.HandleFunc("GET /runs/{id}/stream", s.handleStream)
	s.mux.HandleFunc("GET /runs/{id}/flow", s.handleFlowJSON)
	s.mux.HandleFunc("GET /runs/{id}/flow/stream", s.handleFlowStream)
	s.mux.HandleFunc("GET /runs/{id}/tools/{tool}", s.handleTool)
	s.mux.HandleFunc("POST /runs", s.handleStartRun)
	s.mux.HandleFunc("POST /runs/{id}/input", s.handleInput)
	s.mux.HandleFunc("POST /runs/{id}/abort", s.handleAbort)
	s.mux.HandleFunc("POST /runs/{id}/queue/clear", s.handleClearQueue)
	s.mux.HandleFunc("POST /runs/{id}/close", s.handleClose)
	s.mux.HandleFunc("POST /runs/{id}/model", s.handleModel)
	s.mux.HandleFunc("POST /runs/{id}/effort", s.handleEffort)
	s.mux.HandleFunc("POST /runs/{id}/permissions/{req}", s.handlePermission)
	s.mux.HandleFunc("POST /runs/{id}/ui/{req}", s.handleUI)
}

func (s *Server) withSecurity(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; connect-src 'self'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withBodyLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		recorder := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(recorder, r)
		s.log.Info("request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", recorder.statusCode(),
			"bytes", recorder.bytes,
			"duration", time.Since(start),
		)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (w *statusRecorder) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusRecorder) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(data)
	w.bytes += n
	return n, err
}

func (w *statusRecorder) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *statusRecorder) statusCode() int {
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}

func (s *Server) renderToast(w http.ResponseWriter, r *http.Request, message, level string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := views.Toast(message, level).Render(r.Context(), w); err != nil {
		s.log.Error("render toast failed", "error", err)
	}
}

func (s *Server) invalidateProviderModels() {
	if s.opts.ProviderModels != nil {
		s.opts.ProviderModels.Invalidate()
	}
}

func (s *Server) cachedModels(ctx context.Context) []core.Model {
	s.modelsMu.Lock()
	defer s.modelsMu.Unlock()
	if s.modelsLoaded && s.now().Sub(s.modelsAt) < time.Minute {
		return append([]core.Model(nil), s.models...)
	}
	models, err := s.core.Models(ctx)
	if err != nil {
		s.log.Warn("models unavailable", "error", err)
		models = nil
	}
	s.models = models
	s.modelsLoaded = true
	s.modelsAt = s.now()
	return append([]core.Model(nil), models...)
}
