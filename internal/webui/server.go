package webui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	corepkg "github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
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
	AntigravityOAuth  *settings.AgySource
	ProviderModels    *llm.ProviderLister
	AgyModels         interface {
		Models(context.Context) ([]spec.Model, error)
	}
}

type Server struct {
	core    *corepkg.Core
	opts    Options
	log     *slog.Logger
	store   *store
	assets  *assets
	mux     *http.ServeMux
	handler http.Handler

	tenantRoot string

	agyMu          sync.Mutex
	agyPending     *settings.AgyPending
	providerTestMu sync.Mutex

	modelsMu     sync.Mutex
	models       []corepkg.Model
	modelsLoaded bool
	modelsAt     time.Time
	now          func() time.Time
	wg           sync.WaitGroup
	doneOnce     sync.Once
	done         chan struct{}

	restartSnapshot map[string]string
}

func New(c *corepkg.Core, o Options) *Server {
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
	h = withSecurity(h)
	h = withBodyLimit(h, maxRequestBody)
	h = withLogging(h, s.log)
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

func (s *Server) cachedModels(ctx context.Context) []corepkg.Model {
	s.modelsMu.Lock()
	defer s.modelsMu.Unlock()
	if s.modelsLoaded && s.now().Sub(s.modelsAt) < time.Minute {
		return append([]corepkg.Model(nil), s.models...)
	}
	models, err := s.core.Models(ctx)
	if err != nil {
		s.log.Warn("models unavailable", "error", err)
		models = nil
	}
	s.models = models
	s.modelsLoaded = true
	s.modelsAt = s.now()
	return append([]corepkg.Model(nil), models...)
}

// withSecurity sets the headers every page served by the console carries.
func withSecurity(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; connect-src 'self'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

// withBodyLimit caps every request body at limit bytes.
func withBodyLimit(next http.Handler, limit int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
		next.ServeHTTP(w, r)
	})
}

// withLogging logs one line per request with its status, size and duration.
func withLogging(next http.Handler, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		recorder := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(recorder, r)
		log.Info("request",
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

type identityKey struct{}

type requestIdentity struct {
	username string
	admin    bool
}

func WithIdentity(ctx context.Context, username string, admin bool) context.Context {
	return context.WithValue(ctx, identityKey{}, requestIdentity{username: username, admin: admin})
}

func identityFrom(ctx context.Context) (requestIdentity, bool) {
	if ctx == nil {
		return requestIdentity{}, false
	}
	value, ok := ctx.Value(identityKey{}).(requestIdentity)
	return value, ok
}

//go:embed static
var embeddedStatic embed.FS

const fontURLPrefix = "/static/fonts/"

var fontURLPattern = regexp.MustCompile(`url\((\s*)(?:"(` + regexp.QuoteMeta(fontURLPrefix) + `[^"]*)"|'(` + regexp.QuoteMeta(fontURLPrefix) + `[^']*)'|(` + regexp.QuoteMeta(fontURLPrefix) + `[^"')\s]*))(\s*)\)`)

type assetFile struct {
	data []byte
	etag string
	typ  string
}

type assets struct {
	version string
	files   map[string]*assetFile
}

func newAssets() (*assets, error) {
	sub, err := fs.Sub(embeddedStatic, "static")
	if err != nil {
		return nil, err
	}
	return buildAssets(sub)
}

func buildAssets(source fs.FS) (*assets, error) {
	names := make([]string, 0, 16)
	contents := map[string][]byte{}
	err := fs.WalkDir(source, ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		data, readErr := fs.ReadFile(source, name)
		if readErr != nil {
			return readErr
		}
		names = append(names, name)
		contents[name] = data
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	hasher := sha256.New()
	for _, name := range names {
		if _, err := hasher.Write([]byte(name)); err != nil {
			return nil, err
		}
		if _, err := hasher.Write([]byte{0}); err != nil {
			return nil, err
		}
		if _, err := hasher.Write(contents[name]); err != nil {
			return nil, err
		}
	}
	version := hex.EncodeToString(hasher.Sum(nil))[:12]
	a := &assets{version: version, files: make(map[string]*assetFile, len(names))}
	for _, name := range names {
		data := contents[name]
		if name == "app.css" {
			data = versionFontURLs(data, version)
		}
		sum := sha256.Sum256(data)
		a.files[name] = &assetFile{
			data: data,
			etag: `"` + hex.EncodeToString(sum[:])[:16] + `"`,
			typ:  contentType(name),
		}
	}
	return a, nil
}

func versionFontURLs(data []byte, version string) []byte {
	return fontURLPattern.ReplaceAllFunc(data, func(match []byte) []byte {
		parts := fontURLPattern.FindSubmatch(match)
		if len(parts) != 6 {
			return match
		}
		target := ""
		quote := ""
		switch {
		case len(parts[2]) > 0:
			target, quote = string(parts[2]), `"`
		case len(parts[3]) > 0:
			target, quote = string(parts[3]), `'`
		default:
			target = string(parts[4])
		}
		if target == "" || strings.Contains(target, "?") {
			return match
		}
		return []byte("url(" + string(parts[1]) + quote + target + "?v=" + version + quote + string(parts[5]) + ")")
	})
}

func contentType(name string) string {
	if typ := mime.TypeByExtension(path.Ext(name)); typ != "" {
		return typ
	}
	switch path.Ext(name) {
	case ".woff2":
		return "font/woff2"
	case ".css":
		return "text/css; charset=utf-8"
	case ".js":
		return "text/javascript; charset=utf-8"
	}
	return "application/octet-stream"
}

func (a *assets) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "" || strings.HasSuffix(name, "/") {
			http.NotFound(w, r)
			return
		}
		file, ok := a.files[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("v") == a.version {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		w.Header().Set("ETag", file.etag)
		w.Header().Set("Content-Type", file.typ)
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(file.data))
	})
}

var defaultAssets = sync.OnceValues(newAssets)

func StaticHandler() http.Handler {
	a, err := defaultAssets()
	if err != nil {
		panic(err)
	}
	return http.StripPrefix("/static/", a.handler())
}

func AssetVersion() string {
	a, err := defaultAssets()
	if err != nil {
		panic(err)
	}
	return a.version
}
