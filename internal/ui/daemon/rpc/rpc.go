// Package rpc is the JSON-RPC stdio server over a core.Core.
package rpc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

func (s *Server) configStore(cmd command) (Settings, bool) {
	if s.settings == nil {
		s.respondError(cmd, ErrNoSettings)
		return nil, false
	}
	return s.settings, true
}

func (s *Server) getConfig(cmd command) {
	store, ok := s.configStore(cmd)
	if !ok {
		return
	}
	entries, err := store.Entries()
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	statuses, err := store.SecretStatuses()
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	list := make([]configEntryData, 0, len(entries))
	for _, entry := range entries {
		list = append(list, configEntryData{
			Key:    entry.Key,
			Value:  entry.Value,
			Source: entry.Source.String(),
		})
	}
	s.respondOK(cmd, configData{Entries: list, Secrets: statuses})
}

func (s *Server) setConfig(cmd command) {
	store, ok := s.configStore(cmd)
	if !ok {
		return
	}
	key, err := requireKey(cmd)
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	if err := store.Set(key, cmd.Value); err != nil {
		s.respondError(cmd, err)
		return
	}
	s.respondEntry(cmd, store, key)
}

func (s *Server) unsetConfig(cmd command) {
	store, ok := s.configStore(cmd)
	if !ok {
		return
	}
	key, err := requireKey(cmd)
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	if err := store.Unset(key); err != nil {
		s.respondError(cmd, err)
		return
	}
	s.respondEntry(cmd, store, key)
}

func (s *Server) setSecret(cmd command) {
	store, ok := s.configStore(cmd)
	if !ok {
		return
	}
	name, err := requireName(cmd)
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	if err := store.SetSecret(name, cmd.Value); err != nil {
		s.respondError(cmd, err)
		return
	}
	_, hint := store.SecretStatus(name)
	s.respondOK(cmd, secretData{Name: name, Status: hint})
}

func (s *Server) deleteSecret(cmd command) {
	store, ok := s.configStore(cmd)
	if !ok {
		return
	}
	name, err := requireName(cmd)
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	if err := store.DeleteSecret(name); err != nil {
		s.respondError(cmd, err)
		return
	}
	s.respondOK(cmd, secretData{Name: name})
}

func (s *Server) getModelConfig(cmd command) {
	store, ok := s.configStore(cmd)
	if !ok {
		return
	}
	doc, err := store.ModelConfigDoc()
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	s.respondOK(cmd, modelConfigData{Doc: string(doc)})
}

func (s *Server) setModelConfig(cmd command) {
	store, ok := s.configStore(cmd)
	if !ok {
		return
	}
	if err := store.SetModelConfig([]byte(cmd.Value)); err != nil {
		s.respondError(cmd, err)
		return
	}
	doc, err := store.ModelConfigDoc()
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	s.respondOK(cmd, modelConfigData{Doc: string(doc)})
}

func (s *Server) respondEntry(cmd command, store Settings, key string) {
	entry, err := store.Get(key)
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	s.respondOK(cmd, configEntryData{
		Key:    entry.Key,
		Value:  entry.Value,
		Source: entry.Source.String(),
	})
}

func requireKey(cmd command) (string, error) {
	key := strings.TrimSpace(cmd.Key)
	if key == "" {
		return "", ErrNoKey
	}
	return key, nil
}

func requireName(cmd command) (string, error) {
	name := strings.TrimSpace(cmd.Name)
	if name == "" {
		return "", ErrNoSecretName
	}
	return name, nil
}

var (
	ErrNoCore       = errors.New("rpc: core is required")
	ErrNoRunID      = errors.New("runId is required")
	ErrNoRequestID  = errors.New("requestId is required")
	ErrNoUIID       = errors.New("id is required")
	ErrEmptyMessage = errors.New("the message must not be empty")
	ErrRawPrompt    = errors.New("raw prompts are not supported; the workflow engine owns prompt text")
	ErrNoSettings   = errors.New("settings unavailable")
	ErrNoKey        = errors.New("key is required")
	ErrNoSecretName = errors.New("secret name is required")
)

const (
	CommandStartRun          = "start_run"
	CommandAbort             = "abort"
	CommandSteer             = "steer"
	CommandFollowUp          = "follow_up"
	CommandClearQueue        = "clear_queue"
	CommandSetSteeringMode   = "set_steering_mode"
	CommandSetFollowUpMode   = "set_follow_up_mode"
	CommandPermissionRespond = "permission_response"
	CommandUIResponse        = "ui_response"
	CommandGetState          = "get_state"
	CommandGetRuns           = "get_runs"
	CommandSetModel          = "set_model"
	CommandSetEffort         = "set_effort"
	CommandGetModels         = "get_models"
	CommandGetConfig         = "get_config"
	CommandSetConfig         = "set_config"
	CommandUnsetConfig       = "unset_config"
	CommandSetSecret         = "set_secret"
	CommandDeleteSecret      = "delete_secret"
	CommandGetModelConfig    = "get_model_config"
	CommandSetModelConfig    = "set_model_config"
	CommandCloseRun          = "close_run"
	CommandShutdown          = "shutdown"
	CommandPrompt            = "prompt"
	CommandParse             = "parse"
)

const responseType = "response"

type command struct {
	ID           json.RawMessage `json:"id,omitempty"`
	Type         string          `json:"type"`
	Text         string          `json:"text,omitempty"`
	Message      string          `json:"message,omitempty"`
	RunID        string          `json:"runId,omitempty"`
	Cwd          string          `json:"cwd,omitempty"`
	AddDirs      []string        `json:"addDirs,omitempty"`
	Model        string          `json:"model,omitempty"`
	Effort       string          `json:"effort,omitempty"`
	WorkflowType string          `json:"workflowType,omitempty"`
	Interactive  bool            `json:"interactive,omitempty"`
	Away         string          `json:"away,omitempty"`
	Mode         string          `json:"mode,omitempty"`
	RequestID    string          `json:"requestId,omitempty"`
	OptionID     string          `json:"optionId,omitempty"`
	Key          string          `json:"key,omitempty"`
	Name         string          `json:"name,omitempty"`
	Value        string          `json:"value,omitempty"`
	OK           *bool           `json:"ok,omitempty"`
	// Images go with the text of start_run, steer and follow_up.
	Images []core.ImageData `json:"images,omitempty"`
	// Files go with it by reference: a path on this machine, or a name and
	// the content.
	Files []core.Attachment `json:"files,omitempty"`
}

// images are the command's images made ready for a model.
func (c command) images() ([]llm.Image, error) {
	out := make([]llm.Image, 0, len(c.Images))
	for i, sent := range c.Images {
		img, err := llm.DecodeImage(sent.MediaType, sent.Data)
		if err != nil {
			return nil, fmt.Errorf("image %d: %w", i+1, err)
		}
		out = append(out, img)
	}
	return out, nil
}

func (c command) text() string {
	if c.Text != "" {
		return c.Text
	}
	return c.Message
}

func (c command) ok() bool {
	if c.OK == nil {
		return true
	}
	return *c.OK
}

func (c command) idString() string {
	if c.RequestID != "" {
		return c.RequestID
	}
	if len(c.ID) == 0 {
		return ""
	}
	var value string
	if err := json.Unmarshal(c.ID, &value); err == nil {
		return value
	}
	return string(c.ID)
}

type response struct {
	ID      json.RawMessage `json:"id,omitempty"`
	Type    string          `json:"type"`
	Command string          `json:"command"`
	Success bool            `json:"success"`
	Data    any             `json:"data,omitempty"`
	Error   string          `json:"error,omitempty"`
}

type runData struct {
	RunID string `json:"runId"`
}

type modelsData struct {
	Models []core.Model `json:"models"`
}

type runsData struct {
	Runs []core.State `json:"runs"`
}

type shutdownData struct {
	Status string `json:"status"`
}

type configEntryData struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	Source string `json:"source"`
}

type configData struct {
	Entries []configEntryData `json:"entries"`
	Secrets map[string]string `json:"secrets"`
}

type secretData struct {
	Name   string `json:"name"`
	Status string `json:"status,omitempty"`
}

type modelConfigData struct {
	Doc string `json:"doc"`
}

const (
	shutdownTimeout = 10 * time.Second
	abortTimeout    = 30 * time.Second
	modelsTimeout   = 60 * time.Second
	rpcCloseTimeout = 5 * time.Second
)

type encoder struct {
	mu  sync.Mutex
	enc *json.Encoder
	err error
}

func newEncoder(w io.Writer) *encoder {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return &encoder{enc: enc}
}

func (e *encoder) write(value any) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.err != nil {
		return e.err
	}
	if err := e.enc.Encode(value); err != nil {
		e.err = err
		return err
	}
	return nil
}

func (e *encoder) failure() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.err
}

type runHandle struct {
	run Run
	sub Stream
}

// Backend is what the JSON-RPC server runs on: a Core in this process
// (ForCore), or a daemon's.
type Backend interface {
	StartRun(ctx context.Context, task core.Task) (Run, error)
	Run(id string) (Run, error)
	States() []core.State
	Models(ctx context.Context) ([]core.Model, error)
}

// Run is a run as the JSON-RPC server drives it.
type Run interface {
	ID() string
	Subscribe() Stream
	Abort(ctx context.Context) error
	SteerWith(ctx context.Context, text string, with core.Attached) error
	FollowUpWith(ctx context.Context, text string, with core.Attached) error
	ClearQueue(ctx context.Context) (core.Queue, error)
	SetSteeringMode(ctx context.Context, mode string) error
	SetFollowUpMode(ctx context.Context, mode string) error
	RespondPermission(requestID, optionID string) error
	RespondUI(id, value string, ok bool) error
	SetModel(ctx context.Context, model string) error
	SetEffort(ctx context.Context, effort string) error
	State() core.State
	Close(ctx context.Context) error
}

// Stream is a run's events until it ends or Unsubscribe.
type Stream interface {
	Events() <-chan core.Event
	Unsubscribe()
}

// Settings are the settings the JSON-RPC server reads and writes.
type Settings interface {
	Entries() ([]settings.Entry, error)
	Get(key string) (settings.Entry, error)
	Set(key, raw string) error
	Unset(key string) error
	SecretStatuses() (map[string]string, error)
	SecretStatus(name string) (bool, string)
	SetSecret(name, value string) error
	DeleteSecret(name string) error
	ModelConfigDoc() ([]byte, error)
	SetModelConfig(raw []byte) error
}

// ForCore is c as what the JSON-RPC server runs on.
func ForCore(c *core.Core) Backend { return coreBackend{c} }

type coreBackend struct{ c *core.Core }

func (b coreBackend) StartRun(ctx context.Context, task core.Task) (Run, error) {
	run, err := b.c.StartRun(ctx, task)
	if err != nil {
		return nil, err
	}
	return coreRun{run}, nil
}

func (b coreBackend) Run(id string) (Run, error) {
	run, err := b.c.Run(id)
	if err != nil {
		return nil, err
	}
	return coreRun{run}, nil
}

func (b coreBackend) States() []core.State {
	runs := b.c.Runs()
	out := make([]core.State, 0, len(runs))
	for _, run := range runs {
		out = append(out, run.State())
	}
	return out
}

func (b coreBackend) Models(ctx context.Context) ([]core.Model, error) { return b.c.Models(ctx) }

type coreRun struct{ *core.Run }

func (r coreRun) Subscribe() Stream { return r.Run.Subscribe() }

type Options struct {
	Settings *settings.Store
	// Config, when set, stands in for Settings, such as a daemon's.
	Config Settings
	Model  string
	// Encode turns an event into what is written, such as one whose data
	// came from a daemon still encoded; nil writes it as it is.
	Encode func(core.Event) any
}

type Server struct {
	core     Backend
	settings Settings
	encode   func(core.Event) any
	model    string
	out      *encoder
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup

	mu       sync.Mutex
	runs     map[string]*runHandle
	stopped  bool
	stopErrs error
}

func Serve(ctx context.Context, r io.Reader, w io.Writer, c *core.Core, opts Options) error {
	if c == nil {
		return ErrNoCore
	}
	return ServeOn(ctx, r, w, ForCore(c), opts)
}

// ServeOn is Serve on any backend.
func ServeOn(ctx context.Context, r io.Reader, w io.Writer, backend Backend, opts Options) error {
	if backend == nil {
		return ErrNoCore
	}
	if ctx == nil {
		return core.ErrNilContext
	}
	var config Settings = opts.Config
	if config == nil && opts.Settings != nil {
		config = opts.Settings
	}
	encode := opts.Encode
	if encode == nil {
		encode = func(event core.Event) any { return event }
	}
	serverCtx, cancel := context.WithCancel(ctx)
	s := &Server{
		core:     backend,
		settings: config,
		encode:   encode,
		model:    strings.TrimSpace(opts.Model),
		out:      newEncoder(w),
		ctx:      serverCtx,
		cancel:   cancel,
		runs:     make(map[string]*runHandle),
	}
	err := s.read(bufio.NewReader(r))
	stopErr := s.stop(ctx)
	return errors.Join(filterClosed(err), s.out.failure(), filterClosed(stopErr))
}

func filterClosed(err error) error {
	if err == nil {
		return nil
	}
	if !errors.Is(err, context.Canceled) && !errors.Is(err, core.ErrClosed) {
		return err
	}
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		return nil
	}
	var rest []error
	for _, part := range joined.Unwrap() {
		if filtered := filterClosed(part); filtered != nil {
			rest = append(rest, filtered)
		}
	}
	return errors.Join(rest...)
}

func (s *Server) read(reader *bufio.Reader) error {
	for {
		line, err := reader.ReadBytes('\n')
		if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			if s.dispatch(trimmed) {
				return nil
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func (s *Server) dispatch(line []byte) bool {
	var cmd command
	if err := json.Unmarshal(line, &cmd); err != nil {
		s.respond(response{
			Type:    responseType,
			Command: CommandParse,
			Success: false,
			Error:   "Failed to parse command: " + err.Error(),
		})
		return false
	}
	if cmd.Type == CommandShutdown {
		s.respond(response{
			ID:      cmd.ID,
			Type:    responseType,
			Command: cmd.Type,
			Success: true,
			Data:    shutdownData{Status: "shutdown"},
		})
		return true
	}
	s.wg.Go(func() {
		s.handle(cmd)
	})
	return false
}

func (s *Server) handle(cmd command) {
	switch cmd.Type {
	case CommandStartRun:
		s.startRun(cmd)
	case CommandAbort:
		s.abort(cmd)
	case CommandSteer:
		s.input(cmd, true)
	case CommandFollowUp:
		s.input(cmd, false)
	case CommandClearQueue:
		s.clearQueue(cmd)
	case CommandSetSteeringMode:
		s.setSteeringMode(cmd)
	case CommandSetFollowUpMode:
		s.setFollowUpMode(cmd)
	case CommandPermissionRespond:
		s.permission(cmd)
	case CommandUIResponse:
		s.ui(cmd)
	case CommandGetState:
		s.state(cmd)
	case CommandGetRuns:
		s.runsState(cmd)
	case CommandSetModel:
		s.setModel(cmd)
	case CommandSetEffort:
		s.setEffort(cmd)
	case CommandGetModels:
		s.models(cmd)
	case CommandGetConfig:
		s.getConfig(cmd)
	case CommandSetConfig:
		s.setConfig(cmd)
	case CommandUnsetConfig:
		s.unsetConfig(cmd)
	case CommandSetSecret:
		s.setSecret(cmd)
	case CommandDeleteSecret:
		s.deleteSecret(cmd)
	case CommandGetModelConfig:
		s.getModelConfig(cmd)
	case CommandSetModelConfig:
		s.setModelConfig(cmd)
	case CommandCloseRun:
		s.closeRun(cmd)
	case CommandPrompt:
		s.respondError(cmd, ErrRawPrompt)
	default:
		s.respondError(cmd, fmt.Errorf("unknown command: %s", cmd.Type))
	}
}

func (s *Server) startRun(cmd command) {
	text := strings.TrimSpace(cmd.text())
	images, err := cmd.images()
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	if text == "" && len(images)+len(cmd.Files) == 0 {
		s.respondError(cmd, core.ErrEmptyTask)
		return
	}
	model := strings.TrimSpace(cmd.Model)
	pin := ""
	if model == "" && s.model != "" {
		model = s.model
		pin = s.model
	}
	run, err := s.core.StartRun(s.ctx, core.Task{
		Text:         text,
		Cwd:          cmd.Cwd,
		AddDirs:      cmd.AddDirs,
		Model:        model,
		Pin:          pin,
		Effort:       cmd.Effort,
		WorkflowType: cmd.WorkflowType,
		Interactive:  cmd.Interactive,
		Away:         cmd.Away,
		Images:       images,
		Files:        cmd.Files,
	})
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	handle := &runHandle{run: run, sub: run.Subscribe()}
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		handle.sub.Unsubscribe()
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), rpcCloseTimeout)
		closeErr := run.Close(closeCtx)
		cancel()
		s.mu.Lock()
		s.stopErrs = errors.Join(s.stopErrs, closeErr)
		s.mu.Unlock()
		s.respondError(cmd, core.ErrClosed)
		return
	}
	s.runs[run.ID()] = handle
	s.mu.Unlock()
	s.respondOK(cmd, runData{RunID: run.ID()})
	s.wg.Add(1)
	go s.forward(handle)
}

func (s *Server) forward(handle *runHandle) {
	defer s.wg.Done()
	defer handle.sub.Unsubscribe()
	for {
		select {
		case event, ok := <-handle.sub.Events():
			if !ok {
				return
			}
			if err := s.out.write(s.encode(event)); err != nil {
				s.cancel()
				return
			}
		case <-s.ctx.Done():
			return
		}
	}
}

func (s *Server) abort(cmd command) {
	s.withRunTimeout(cmd, abortTimeout, func(ctx context.Context, run Run) error {
		return run.Abort(ctx)
	})
}

func (s *Server) input(cmd command, steer bool) {
	s.withRunTimeout(cmd, abortTimeout, func(ctx context.Context, run Run) error {
		text := strings.TrimSpace(cmd.text())
		images, err := cmd.images()
		if err != nil {
			return err
		}
		with := core.Attached{Images: images, Files: cmd.Files}
		if text == "" && with.Empty() {
			return ErrEmptyMessage
		}
		if steer {
			return run.SteerWith(ctx, text, with)
		}
		return run.FollowUpWith(ctx, text, with)
	})
}

func (s *Server) clearQueue(cmd command) {
	s.withRun(cmd, func(run Run) (any, error) {
		ctx, cancel := context.WithTimeout(s.ctx, abortTimeout)
		defer cancel()
		return run.ClearQueue(ctx)
	})
}

func (s *Server) setSteeringMode(cmd command) {
	s.withRunTimeout(cmd, abortTimeout, func(ctx context.Context, run Run) error {
		return run.SetSteeringMode(ctx, cmd.Mode)
	})
}

func (s *Server) setFollowUpMode(cmd command) {
	s.withRunTimeout(cmd, abortTimeout, func(ctx context.Context, run Run) error {
		return run.SetFollowUpMode(ctx, cmd.Mode)
	})
}

func (s *Server) permission(cmd command) {
	s.withRun(cmd, func(run Run) (any, error) {
		if cmd.RequestID == "" {
			return nil, ErrNoRequestID
		}
		if err := run.RespondPermission(cmd.RequestID, cmd.OptionID); err != nil {
			return nil, err
		}
		return runData{RunID: run.ID()}, nil
	})
}

func (s *Server) ui(cmd command) {
	s.withRun(cmd, func(run Run) (any, error) {
		id := cmd.idString()
		if id == "" {
			return nil, ErrNoUIID
		}
		if err := run.RespondUI(id, cmd.Value, cmd.ok()); err != nil {
			return nil, err
		}
		return runData{RunID: run.ID()}, nil
	})
}

func (s *Server) state(cmd command) {
	if cmd.RunID == "" {
		s.runsState(cmd)
		return
	}
	s.withRun(cmd, func(run Run) (any, error) {
		return run.State(), nil
	})
}

func (s *Server) runsState(cmd command) {
	s.respondOK(cmd, runsData{Runs: s.core.States()})
}

func (s *Server) setModel(cmd command) {
	s.withRunTimeout(cmd, abortTimeout, func(ctx context.Context, run Run) error {
		return run.SetModel(ctx, cmd.Model)
	})
}

func (s *Server) setEffort(cmd command) {
	s.withRunTimeout(cmd, abortTimeout, func(ctx context.Context, run Run) error {
		return run.SetEffort(ctx, cmd.Effort)
	})
}

func (s *Server) models(cmd command) {
	ctx, cancel := context.WithTimeout(s.ctx, modelsTimeout)
	defer cancel()
	models, err := s.core.Models(ctx)
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	s.respondOK(cmd, modelsData{Models: models})
}

func (s *Server) closeRun(cmd command) {
	s.withRun(cmd, func(run Run) (any, error) {
		s.mu.Lock()
		delete(s.runs, run.ID())
		s.mu.Unlock()
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), rpcCloseTimeout)
		defer cancel()
		if err := run.Close(closeCtx); err != nil {
			return nil, err
		}
		return runData{RunID: run.ID()}, nil
	})
}

func (s *Server) lookup(cmd command) (Run, error) {
	if strings.TrimSpace(cmd.RunID) == "" {
		return nil, ErrNoRunID
	}
	return s.core.Run(cmd.RunID)
}

func (s *Server) withRun(cmd command, fn func(Run) (any, error)) {
	run, err := s.lookup(cmd)
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	data, err := fn(run)
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	s.respondOK(cmd, data)
}

func (s *Server) withRunTimeout(cmd command, timeout time.Duration, fn func(context.Context, Run) error) {
	s.withRun(cmd, func(run Run) (any, error) {
		ctx, cancel := context.WithTimeout(s.ctx, timeout)
		defer cancel()
		if err := fn(ctx, run); err != nil {
			return nil, err
		}
		return runData{RunID: run.ID()}, nil
	})
}

func (s *Server) respondOK(cmd command, data any) {
	s.respond(response{
		ID:      cmd.ID,
		Type:    responseType,
		Command: cmd.Type,
		Success: true,
		Data:    data,
	})
}

func (s *Server) respondError(cmd command, err error) {
	s.respond(response{
		ID:      cmd.ID,
		Type:    responseType,
		Command: cmd.Type,
		Success: false,
		Error:   err.Error(),
	})
}

func (s *Server) respond(resp response) {
	if err := s.out.write(resp); err != nil {
		s.cancel()
	}
}

func (s *Server) stop(ctx context.Context) error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil
	}
	s.stopped = true
	handles := make([]*runHandle, 0, len(s.runs))
	for id, handle := range s.runs {
		handles = append(handles, handle)
		delete(s.runs, id)
	}
	s.mu.Unlock()
	s.cancel()
	var err error
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rpcCloseTimeout)
	for _, handle := range handles {
		err = errors.Join(err, handle.run.Close(closeCtx))
	}
	cancel()
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	waitCtx, stopWait := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer stopWait()
	select {
	case <-done:
	case <-waitCtx.Done():
		err = errors.Join(err, context.DeadlineExceeded)
	}
	s.mu.Lock()
	stopErrs := s.stopErrs
	s.stopErrs = nil
	s.mu.Unlock()
	return errors.Join(stopErrs, err)
}
