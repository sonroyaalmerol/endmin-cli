package agyhost

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/mcp"
)

const (
	RootsTimeout = 10 * time.Second

	lazyLogFmt          = "endmin: workspace: %s\n"
	ModelsFallbackFmt   = "%v; listing tools without model preferences"
	NoRootsFmt          = "client reported no roots; using %s"
	RootsUnavailableFmt = "%v; using %s"
)

type RootsSource interface {
	Roots(ctx context.Context) ([]string, error)
}

type LazyHandler struct {
	opts    Options
	roots   RootsSource
	timeout time.Duration
	log     io.Writer
	tools   []mcp.Tool

	buildMu sync.Mutex
	mu      sync.Mutex
	handler *Handler
	root    string
	changed uint64
	synced  uint64
}

var (
	_ mcp.Handler             = (*LazyHandler)(nil)
	_ mcp.RootsChangedHandler = (*LazyHandler)(nil)
)

func NewLazyHandler(opts Options, roots RootsSource) *LazyHandler {
	opts = opts.withDefaults()
	models, err := modelconfig.Load(opts.StateDir, nil)
	if err != nil {
		models = modelconfig.Config{}
		logLine(opts.Log, fmt.Sprintf(ModelsFallbackFmt, err))
	}
	return &LazyHandler{opts: opts, roots: roots, timeout: RootsTimeout, log: opts.Log, tools: exposedToolList(engine.Describe(models))}
}

func logLine(w io.Writer, msg string) {
	if w != nil {
		if _, err := fmt.Fprintf(w, lazyLogFmt, msg); err != nil {
			return
		}
	}
}

func (l *LazyHandler) Tools() []mcp.Tool {
	return slices.Clone(l.tools)
}

func (l *LazyHandler) Host() *Host {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.handler == nil {
		return nil
	}
	return l.handler.host
}

func (l *LazyHandler) Workspace() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.root
}

func (l *LazyHandler) RootsChanged() {
	l.mu.Lock()
	l.changed++
	l.mu.Unlock()
}

func (l *LazyHandler) Call(ctx context.Context, name string, args json.RawMessage, progress func(string)) (mcp.Result, error) {
	if ctx == nil {
		return mcp.Result{}, ErrNilContext
	}
	h, err := l.current(ctx)
	if err != nil {
		return mcp.Result{}, err
	}
	return h.Call(ctx, name, args, progress)
}

func (l *LazyHandler) current(ctx context.Context) (*Handler, error) {
	l.mu.Lock()
	h, stale := l.handler, l.changed != l.synced
	l.mu.Unlock()
	if h != nil && !stale {
		return h, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	l.buildMu.Lock()
	defer l.buildMu.Unlock()
	l.mu.Lock()
	h, stale = l.handler, l.changed != l.synced
	l.mu.Unlock()
	if h != nil && !stale {
		return h, nil
	}
	l.mu.Lock()
	generation, previous := l.changed, l.root
	l.mu.Unlock()
	workspace, err := l.workspace(ctx)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root, err := RepoRoot(ctx, workspace, l.opts.Runner)
	if err != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		logLine(l.log, fmt.Sprintf(RepoRootUnavailableFmt, err, workspace))
		if root == "" {
			root = workspace
		}
	}
	if h != nil && root == previous {
		l.mu.Lock()
		l.synced = generation
		l.mu.Unlock()
		return h, nil
	}
	opts := l.opts
	opts.Cwd = workspace
	host, err := NewEngine(ctx, opts)
	if err != nil {
		return nil, err
	}
	host.Engine.OnSessionStart(ctx)
	l.mu.Lock()
	l.handler = NewHandler(host, host.Engine)
	l.root = root
	l.synced = generation
	l.mu.Unlock()
	return l.handler, nil
}

func (l *LazyHandler) workspace(ctx context.Context) (string, error) {
	if dir := strings.TrimSpace(l.opts.Getenv(WorkspaceEnv)); dir != "" {
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(l.opts.Cwd, dir)
		}
		return filepath.Clean(dir), nil
	}
	source := l.roots
	if source == nil {
		if client := mcp.ClientFromContext(ctx); client != nil {
			source = client
		}
	}
	if source != nil {
		rctx, cancel := context.WithTimeout(ctx, l.timeout)
		defer cancel()
		paths, err := source.Roots(rctx)
		switch {
		case err != nil:
			logLine(l.log, fmt.Sprintf(RootsUnavailableFmt, err, l.opts.Cwd))
		case len(paths) == 0:
			logLine(l.log, fmt.Sprintf(NoRootsFmt, l.opts.Cwd))
		default:
			return paths[0], nil
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return l.opts.Cwd, nil
}
