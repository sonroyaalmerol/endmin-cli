package core

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/snry-agy/agent"
	"github.com/sonroyaalmerol/snry-agy/internal/pubsub"
	"github.com/sonroyaalmerol/snry-agy/workflow"
)

const (
	DeliverAsSteer    = "steer"
	DeliverAsFollowUp = "followUp"
)

const (
	StatusRunning = "running"
	StatusIdle    = "idle"
	StatusClosed  = "closed"
	StatusFailed  = "failed"
)

type Task struct {
	Text    string   `json:"text"`
	Cwd     string   `json:"cwd,omitempty"`
	AddDirs []string `json:"addDirs,omitempty"`
	Model   string   `json:"model,omitempty"`
	Effort  string   `json:"effort,omitempty"`
}

type Model struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

type State struct {
	RunID    string         `json:"runId"`
	Status   string         `json:"status"`
	Workflow workflow.State `json:"workflow"`
}

type Core struct {
	opts options

	mu     sync.Mutex
	runs   map[string]*Run
	order  []string
	closed bool
}

type Run struct {
	id     string
	core   *Core
	host   *workflow.Host
	rt     *agent.Runtime
	bus    *pubsub.Bus[Event]
	sub    *Subscription
	agent  *agent.Subscription
	stop   context.CancelFunc
	model  string
	effort string

	mu     sync.Mutex
	closed bool
	failed bool
}

func New(opts ...Option) (*Core, error) {
	cfg := options{
		permissionTimeout: agent.DefaultPermissionTimeout,
		cancelGrace:       agent.DefaultCancelGrace,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if cfg.logger == nil {
		cfg.logger = slog.New(slog.DiscardHandler)
	}
	if cfg.agentDir == "" {
		dir, err := defaultAgentDir()
		if err != nil {
			return nil, err
		}
		cfg.agentDir = dir
	}
	agentDir, err := filepath.Abs(cfg.agentDir)
	if err != nil {
		return nil, err
	}
	cfg.agentDir = agentDir
	if err := os.MkdirAll(agentDir, 0o755); err != nil {
		return nil, err
	}
	for _, ext := range cfg.extensions {
		if ext == nil {
			return nil, ErrInvalidExtension
		}
		if strings.TrimSpace(ext.Name()) == "" {
			return nil, fmt.Errorf("%w: empty name", ErrInvalidExtension)
		}
	}
	return &Core{
		opts: cfg,
		runs: make(map[string]*Run),
	}, nil
}

func defaultAgentDir() (string, error) {
	if dir := strings.TrimSpace(os.Getenv("SNRY_AGY_DIR")); dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".snry-agy"), nil
}

func (c *Core) StartRun(ctx context.Context, task Task) (*Run, error) {
	if strings.TrimSpace(task.Text) == "" {
		return nil, workflow.ErrEmptyTask
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrClosed
	}
	c.mu.Unlock()
	cwd := task.Cwd
	if cwd == "" {
		dir, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		cwd = dir
	}
	cwd, err := filepath.Abs(cwd)
	if err != nil {
		return nil, err
	}
	addDirs := mergeDirs(c.opts.addDirs, task.AddDirs)
	runCtx, runCancel := context.WithCancel(context.WithoutCancel(ctx))
	run, err := c.newRun(runCtx, cwd, addDirs, task)
	if err != nil {
		runCancel()
		return nil, err
	}
	run.stop = runCancel
	host, err := workflow.New(runCtx, run.rt, workflow.Options{
		AgentDir:      c.opts.agentDir,
		Cwd:           cwd,
		AddDirs:       addDirs,
		Model:         run.model,
		Effort:        run.effort,
		BridgeCommand: c.opts.bridge,
		Logger:        c.opts.logger,
		Events:        run.workflowEvent,
		Policies:      c.policies(),
		Runner:        c.opts.runner,
		Doer:          c.opts.doer,
	})
	if err != nil {
		run.Close(context.Background())
		return nil, err
	}
	run.host = host
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		run.Close(context.Background())
		return nil, ErrClosed
	}
	c.runs[run.id] = run
	c.order = append(c.order, run.id)
	c.mu.Unlock()
	if err := host.Start(task.Text); err != nil {
		run.Close(context.Background())
		return nil, err
	}
	return run, nil
}

func (c *Core) newRun(ctx context.Context, cwd string, addDirs []string, task Task) (*Run, error) {
	id, err := randomID()
	if err != nil {
		return nil, err
	}
	model := task.Model
	if model == "" {
		model = c.opts.model
	}
	effort := task.Effort
	if effort == "" {
		effort = c.opts.effort
	}
	rt, err := c.newRuntime(cwd, addDirs)
	if err != nil {
		return nil, err
	}
	run := &Run{
		id:     id,
		core:   c,
		rt:     rt,
		bus:    pubsub.New[Event](pubsub.DefaultBuffer),
		model:  model,
		effort: effort,
	}
	run.sub = run.bus.Subscribe()
	run.agent = rt.Subscribe()
	go run.forward(ctx)
	return run, nil
}

func (c *Core) newRuntime(cwd string, addDirs []string) (*agent.Runtime, error) {
	return agent.New(agent.Options{
		Path:              c.opts.agyPath,
		Dir:               cwd,
		AddDirs:           addDirs,
		Starter:           c.opts.starter,
		FileSystem:        c.opts.fileSystem,
		CancelGrace:       c.opts.cancelGrace,
		PermissionTimeout: c.opts.permissionTimeout,
		Logger:            c.opts.logger,
	})
}

func (c *Core) policies() []agent.PermissionPolicy {
	var out []agent.PermissionPolicy
	for _, ext := range c.opts.extensions {
		holder, ok := ext.(PolicyExtension)
		if !ok {
			continue
		}
		if policy := holder.PermissionPolicy(); policy != nil {
			out = append(out, policy)
		}
	}
	if c.opts.policy != nil {
		out = append(out, c.opts.policy)
	}
	return out
}

func (c *Core) Run(id string) (*Run, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	run := c.runs[id]
	if run == nil {
		return nil, fmt.Errorf("%w: run %s", ErrNotFound, id)
	}
	return run, nil
}

func (c *Core) Runs() []*Run {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]*Run, 0, len(c.order))
	for _, id := range c.order {
		if run := c.runs[id]; run != nil {
			out = append(out, run)
		}
	}
	return out
}

func (c *Core) Models(ctx context.Context) ([]Model, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	c.mu.Lock()
	runs := make([]*Run, 0, len(c.order))
	for i := len(c.order) - 1; i >= 0; i-- {
		if run := c.runs[c.order[i]]; run != nil {
			runs = append(runs, run)
		}
	}
	c.mu.Unlock()
	for _, run := range runs {
		available, err := run.host.AvailableModels(ctx)
		if err != nil || len(available) == 0 {
			continue
		}
		return convertModels(available), nil
	}
	return c.probeModels(ctx)
}

func (c *Core) probeModels(ctx context.Context) ([]Model, error) {
	dir, err := os.MkdirTemp("", "snry-agy-models-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	rt, err := c.newRuntime(dir, nil)
	if err != nil {
		return nil, err
	}
	defer rt.Close()
	session, err := rt.NewSession(ctx, agent.SessionOptions{Cwd: dir})
	if err != nil {
		return nil, err
	}
	return sessionModels(session), nil
}

func sessionModels(session *agent.Session) []Model {
	models := session.Models()
	if models == nil {
		return nil
	}
	out := make([]Model, 0, len(models.AvailableModels))
	for _, model := range models.AvailableModels {
		out = append(out, Model{ID: model.ModelID, Name: model.Name, Description: model.Description})
	}
	return out
}

func (c *Core) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	runs := make([]*Run, 0, len(c.runs))
	for _, run := range c.runs {
		runs = append(runs, run)
	}
	c.runs = make(map[string]*Run)
	c.order = nil
	c.mu.Unlock()
	for _, run := range runs {
		_ = run.Close(context.Background())
	}
	return nil
}

func (c *Core) remove(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.runs, id)
	for i, existing := range c.order {
		if existing == id {
			c.order = append(c.order[:i], c.order[i+1:]...)
			break
		}
	}
}

func (r *Run) ID() string {
	return r.id
}

func (r *Run) Events() <-chan Event {
	return r.sub.Events()
}

func (r *Run) Subscribe() *Subscription {
	return r.bus.Subscribe()
}

func (r *Run) Steer(text string) error {
	return r.host.Input(text, DeliverAsSteer)
}

func (r *Run) FollowUp(text string) error {
	return r.host.Input(text, DeliverAsFollowUp)
}

func (r *Run) Abort(ctx context.Context) error {
	return r.host.Abort(ctx)
}

func (r *Run) RespondPermission(requestID, optionID string) error {
	return r.rt.RespondPermission(requestID, optionID)
}

func (r *Run) RespondUI(id, value string, ok bool) error {
	return r.host.RespondUI(id, value, ok)
}

func (r *Run) SetModel(ctx context.Context, model string) error {
	if strings.TrimSpace(model) == "" {
		return fmt.Errorf("%w: empty model", ErrInvalidOption)
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if !r.host.SetModelID(model) {
		return fmt.Errorf("%w: model %s", ErrInvalidOption, model)
	}
	return nil
}

func (r *Run) SetEffort(ctx context.Context, effort string) error {
	if strings.TrimSpace(effort) == "" {
		return fmt.Errorf("%w: empty effort", ErrInvalidOption)
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	r.host.SetEffortLevel(effort)
	return nil
}

func (r *Run) State() State {
	workflowState := r.host.State()
	r.mu.Lock()
	closed, failed := r.closed, r.failed
	r.mu.Unlock()
	status := StatusRunning
	switch {
	case closed:
		status = StatusClosed
	case failed:
		status = StatusFailed
	case workflowState.Idle:
		status = StatusIdle
	}
	return State{RunID: r.id, Status: status, Workflow: workflowState}
}

func (r *Run) Close(ctx context.Context) error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	r.mu.Unlock()
	if r.stop != nil {
		r.stop()
	}
	if r.host != nil {
		_ = r.host.Close()
	}
	if r.rt != nil {
		_ = r.rt.Close()
	}
	r.bus.Close()
	if r.core != nil {
		r.core.remove(r.id)
	}
	return nil
}

func (r *Run) workflowEvent(event workflow.Event) {
	r.publish(Event{Type: event.Type, SessionID: event.SessionID, Time: event.Time, Data: event.Data})
}

func (r *Run) forward(ctx context.Context) {
	for {
		select {
		case event, ok := <-r.agent.Events():
			if !ok {
				return
			}
			r.publish(Event{Type: string(event.Type), SessionID: event.SessionID, Time: event.Time, Data: event.Data})
		case <-ctx.Done():
			return
		}
	}
}

func (r *Run) publish(event Event) {
	if event.Time.IsZero() {
		event.Time = time.Now()
	}
	event.RunID = r.id
	if event.Type == string(agent.EventError) {
		if _, ok := event.Data.(agent.ErrorData); ok {
			r.markFailed()
		}
	}
	for _, ext := range r.core.opts.extensions {
		ext.OnEvent(event)
	}
	r.bus.Publish(event)
}

func (r *Run) markFailed() {
	r.mu.Lock()
	r.failed = true
	r.mu.Unlock()
}

func convertModels(models []workflow.Model) []Model {
	out := make([]Model, 0, len(models))
	for _, model := range models {
		out = append(out, Model{ID: model.ID, Name: model.Name})
	}
	return out
}

func mergeDirs(base, extra []string) []string {
	seen := make(map[string]bool, len(base)+len(extra))
	out := make([]string, 0, len(base)+len(extra))
	for _, group := range [][]string{base, extra} {
		for _, dir := range group {
			trimmed := strings.TrimSpace(dir)
			if trimmed == "" {
				continue
			}
			abs, err := filepath.Abs(trimmed)
			if err != nil {
				continue
			}
			if seen[abs] {
				continue
			}
			seen[abs] = true
			out = append(out, abs)
		}
	}
	return out
}

func randomID() (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}
