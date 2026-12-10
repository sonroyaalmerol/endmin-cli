package agyhost

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/availability"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
)

const (
	defaultModel = "gemini"

	logPrefix = "endmin: %s: %s\n"
)

var (
	ErrNilContext        = errors.New("agyhost: nil context")
	ErrUnsupported       = errors.New("model completion and API keys are not available on the agy host; the agy CLI runs the model")
	ErrNoWorkerInventory = errors.New("the agy host has no worker model inventory; configure providers in workflow-models.json and set <PROVIDER>_API_KEY or agentDir/keys/<provider>")
)

type Options struct {
	StateDir  string
	Cwd       string
	Home      string
	Getenv    func(string) string
	Runner    worker.Runner
	Doer      availability.Doer
	Endpoints availability.Endpoints
	Log       io.Writer
	Now       func() time.Time
	NewID     func() string
}

type Notice struct {
	Level   string
	Message string
}

type Status struct {
	Key  string
	Text string
}

type Host struct {
	Engine *engine.Engine

	stateDir string
	models   modelconfig.Config
	sess     *session
	opts     Options

	mu       sync.Mutex
	notices  []Notice
	statuses []Status
	current  ports.Current
}

var (
	_ ports.Host    = (*Host)(nil)
	_ ports.Session = (*session)(nil)
)

func NewEngine(ctx context.Context, opts Options) (*Host, error) {
	opts = opts.withDefaults()
	root, err := RepoRoot(ctx, opts.Cwd, opts.Runner)
	if err != nil && root == "" {
		return nil, err
	}
	return newEngine(opts, root)
}

func newEngine(opts Options, root string) (*Host, error) {
	if strings.TrimSpace(opts.StateDir) == "" {
		return nil, ErrNoStateDir
	}
	models, err := modelconfig.Load(opts.StateDir, nil)
	if err != nil {
		return nil, err
	}
	path := sessionPath(opts.StateDir, root)
	st, found, err := loadSessionFile(path)
	if err != nil {
		return nil, fmt.Errorf("agy session file %s: %w", path, err)
	}
	if st.Cwd == "" {
		st.Cwd = root
	}
	host := &Host{
		stateDir: opts.StateDir,
		models:   models,
		opts:     opts,
		current:  primaryModel(models, opts.Getenv),
	}
	host.sess = newSession(path, st, found, opts.NewID, host.persistError)
	host.Engine = engine.New(host, opts.Runner, opts.Doer, engine.Config{
		AgentDir:  opts.StateDir,
		Endpoints: opts.Endpoints,
		Models:    models,
	})
	return host, nil
}

func (o Options) withDefaults() Options {
	if o.Getenv == nil {
		o.Getenv = os.Getenv
	}
	if o.Cwd == "" {
		if cwd, err := os.Getwd(); err == nil {
			o.Cwd = cwd
		}
	}
	if o.Home == "" {
		if home, err := os.UserHomeDir(); err == nil {
			o.Home = home
		}
	}
	if o.Runner == nil {
		o.Runner = worker.ExecRunner{}
	}
	if o.Doer == nil {
		o.Doer = availability.DefaultDoer()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.NewID == nil {
		o.NewID = randomID
	}
	return o
}

func (h *Host) StateDir() string {
	return h.stateDir
}

func (h *Host) SessionPath() string {
	return h.sess.Path()
}

func (h *Host) persistError(err error) {
	h.Notify(ports.LevelError, "agy session file: "+err.Error())
}

func primaryModel(cfg modelconfig.Config, getenv func(string) string) ports.Current {
	id := ""
	if getenv != nil {
		id = strings.TrimSpace(getenv(ModelEnv))
	}
	if id == "" && len(cfg.Antigravity) > 0 {
		id = cfg.Antigravity[0]
	}
	id = stripProvider(id)
	if id == "" {
		id = defaultModel
	}
	return ports.Current{Provider: modelconfig.DriverProvider, ID: id}
}

func stripProvider(id string) string {
	if _, rest, ok := strings.Cut(id, "/"); ok && rest != "" {
		return rest
	}
	return id
}

func randomID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	return hex.EncodeToString(b[:])
}

func (h *Host) Notify(level, msg string) {
	h.mu.Lock()
	h.notices = append(h.notices, Notice{Level: level, Message: msg})
	log := h.opts.Log
	h.mu.Unlock()
	if log != nil {
		if _, err := fmt.Fprintf(log, logPrefix, level, msg); err != nil {
			return
		}
	}
}

func (h *Host) TakeNotices() []Notice {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.notices
	h.notices = nil
	return out
}

func (h *Host) Notices() []Notice {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.notices)
}

func (h *Host) SetStatus(key, text string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.statuses = append(h.statuses, Status{Key: key, Text: text})
}

func (h *Host) Statuses() []Status {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.statuses)
}

func (h *Host) SetWidget(string, []string) {}

func (h *Host) Select(context.Context, string, []string) (string, bool) {
	return "", false
}

func (h *Host) Editor(context.Context, string, string) {}

func (h *Host) HasUI() bool {
	return false
}

func (h *Host) Current() *ports.Current {
	h.mu.Lock()
	defer h.mu.Unlock()
	cur := h.current
	return &cur
}

func (h *Host) Find(provider, id string) (ports.ModelRef, bool) {
	if id == "" || provider != modelconfig.DriverProvider {
		return ports.ModelRef{}, false
	}
	return ports.ModelRef{Provider: provider, ID: id}, true
}

func (h *Host) SetModel(model ports.ModelRef) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if model.ID == "" || model.Provider != modelconfig.DriverProvider {
		return false
	}
	h.current = ports.Current{Provider: model.Provider, ID: model.ID, Thinking: h.current.Thinking}
	return true
}

func (h *Host) SetThinking(string) {}

func (h *Host) APIKey(context.Context, string) (string, error) {
	return "", ErrUnsupported
}

func (h *Host) Available(ctx context.Context) ([]ports.Model, error) {
	models, err := worker.WorkerModels(ctx, h.models, h.stateDir)
	if err != nil {
		return nil, ErrNoWorkerInventory
	}
	return models, nil
}

func (h *Host) Complete(context.Context, ports.CompleteRequest) (ports.CompleteResponse, error) {
	return ports.CompleteResponse{}, ErrUnsupported
}

func (h *Host) All() []string {
	return slices.Clone(canonicalTools)
}

func (h *Host) Active() []string {
	return h.sess.Active()
}

func (h *Host) SetActive(names []string) {
	if err := h.sess.SetActive(names); err != nil {
		h.Notify(ports.LevelError, "agy session file: "+err.Error())
	}
}

func (h *Host) SessionID() string {
	return h.sess.SessionID()
}

func (h *Host) Cwd() string {
	return h.sess.Cwd()
}

func (h *Host) IsIdle() bool {
	return h.sess.IsIdle()
}

func (h *Host) WaitForIdle(ctx context.Context) error {
	return h.sess.WaitForIdle(ctx)
}

func (h *Host) LastAssistantStop() string {
	return h.sess.LastAssistantStop()
}

func (h *Host) CustomEntries(customType string) []json.RawMessage {
	return h.sess.CustomEntries(customType)
}

func (h *Host) AppendEntry(customType string, data any) {
	h.sess.AppendEntry(customType, data)
}

func (h *Host) SendUserMessage(text string, opts ports.SendOpts) {
	h.sess.SendUserMessage(text, opts)
}

func (h *Host) NewSession(ctx context.Context, spec ports.NewSessionSpec) (bool, error) {
	return h.sess.NewSession(ctx, spec)
}

func (h *Host) Nudges(sessionID string) int {
	return h.sess.Nudges(sessionID)
}

func (h *Host) BumpNudge(sessionID string) (int, error) {
	return h.sess.BumpNudge(sessionID)
}

func (h *Host) AgentDir() string {
	return h.stateDir
}

func (h *Host) Now() time.Time {
	return h.opts.Now()
}

func (h *Host) NewID() string {
	return h.opts.NewID()
}
