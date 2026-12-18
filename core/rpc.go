package core

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"io"
	"strings"
	"sync"
	"time"
)

func (s *RPCServer) configStore(cmd command) (RPCSettings, bool) {
	if s.settings == nil {
		s.respondError(cmd, ErrRPCNoSettings)
		return nil, false
	}
	return s.settings, true
}

func (s *RPCServer) getConfig(cmd command) {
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
			Apply:  entry.Apply.String(),
		})
	}
	s.respondOK(cmd, configData{Entries: list, Secrets: statuses})
}

func (s *RPCServer) setConfig(cmd command) {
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

func (s *RPCServer) unsetConfig(cmd command) {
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

func (s *RPCServer) setSecret(cmd command) {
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

func (s *RPCServer) deleteSecret(cmd command) {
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

func (s *RPCServer) getModelConfig(cmd command) {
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

func (s *RPCServer) setModelConfig(cmd command) {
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

func (s *RPCServer) respondEntry(cmd command, store RPCSettings, key string) {
	entry, err := store.Get(key)
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	s.respondOK(cmd, configEntryData{
		Key:    entry.Key,
		Value:  entry.Value,
		Source: entry.Source.String(),
		Apply:  entry.Apply.String(),
	})
}

func requireKey(cmd command) (string, error) {
	key := strings.TrimSpace(cmd.Key)
	if key == "" {
		return "", ErrRPCNoKey
	}
	return key, nil
}

func requireName(cmd command) (string, error) {
	name := strings.TrimSpace(cmd.Name)
	if name == "" {
		return "", ErrRPCNoSecretName
	}
	return name, nil
}

var (
	ErrRPCNoCore       = errors.New("rpc: core is required")
	ErrRPCNoRunID      = errors.New("runId is required")
	ErrRPCNoRequestID  = errors.New("requestId is required")
	ErrRPCNoUIID       = errors.New("id is required")
	ErrRPCEmptyMessage = errors.New("the message must not be empty")
	ErrRPCRawPrompt    = errors.New("raw prompts are not supported; the workflow engine owns prompt text")
	ErrRPCNoSettings   = errors.New("settings unavailable")
	ErrRPCNoKey        = errors.New("key is required")
	ErrRPCNoSecretName = errors.New("secret name is required")
)

const (
	RPCCommandStartRun          = "start_run"
	RPCCommandAbort             = "abort"
	RPCCommandSteer             = "steer"
	RPCCommandFollowUp          = "follow_up"
	RPCCommandClearQueue        = "clear_queue"
	RPCCommandSetSteeringMode   = "set_steering_mode"
	RPCCommandSetFollowUpMode   = "set_follow_up_mode"
	RPCCommandPermissionRespond = "permission_response"
	RPCCommandUIResponse        = "ui_response"
	RPCCommandGetState          = "get_state"
	RPCCommandGetRuns           = "get_runs"
	RPCCommandSetModel          = "set_model"
	RPCCommandSetEffort         = "set_effort"
	RPCCommandGetModels         = "get_models"
	RPCCommandGetConfig         = "get_config"
	RPCCommandSetConfig         = "set_config"
	RPCCommandUnsetConfig       = "unset_config"
	RPCCommandSetSecret         = "set_secret"
	RPCCommandDeleteSecret      = "delete_secret"
	RPCCommandGetModelConfig    = "get_model_config"
	RPCCommandSetModelConfig    = "set_model_config"
	RPCCommandCloseRun          = "close_run"
	RPCCommandShutdown          = "shutdown"
	RPCCommandPrompt            = "prompt"
	RPCCommandParse             = "parse"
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
	Images []ImageData `json:"images,omitempty"`
	// Files go with it by reference: a path on this machine, or a name and
	// the content.
	Files []Attachment `json:"files,omitempty"`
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
	Models []Model `json:"models"`
}

type runsData struct {
	Runs []State `json:"runs"`
}

type shutdownData struct {
	Status string `json:"status"`
}

type configEntryData struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	Source string `json:"source"`
	Apply  string `json:"apply"`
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
	run RPCRun
	sub RPCStream
}

// RPCBackend is what the JSON-RPC server runs on: a Core in this process
// (CoreRPC), or a daemon's.
type RPCBackend interface {
	StartRun(ctx context.Context, task Task) (RPCRun, error)
	Run(id string) (RPCRun, error)
	States() []State
	Models(ctx context.Context) ([]Model, error)
}

// RPCRun is a run as the JSON-RPC server drives it.
type RPCRun interface {
	ID() string
	Subscribe() RPCStream
	Abort(ctx context.Context) error
	SteerWith(ctx context.Context, text string, with Attached) error
	FollowUpWith(ctx context.Context, text string, with Attached) error
	ClearQueue(ctx context.Context) (Queue, error)
	SetSteeringMode(ctx context.Context, mode string) error
	SetFollowUpMode(ctx context.Context, mode string) error
	RespondPermission(requestID, optionID string) error
	RespondUI(id, value string, ok bool) error
	SetModel(ctx context.Context, model string) error
	SetEffort(ctx context.Context, effort string) error
	State() State
	Close(ctx context.Context) error
}

// RPCStream is a run's events until it ends or Unsubscribe.
type RPCStream interface {
	Events() <-chan Event
	Unsubscribe()
}

// RPCSettings are the settings the JSON-RPC server reads and writes.
type RPCSettings interface {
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

// CoreRPC is c as what the JSON-RPC server runs on.
func CoreRPC(c *Core) RPCBackend { return coreRPC{c} }

type coreRPC struct{ c *Core }

func (b coreRPC) StartRun(ctx context.Context, task Task) (RPCRun, error) {
	run, err := b.c.StartRun(ctx, task)
	if err != nil {
		return nil, err
	}
	return rpcRun{run}, nil
}

func (b coreRPC) Run(id string) (RPCRun, error) {
	run, err := b.c.Run(id)
	if err != nil {
		return nil, err
	}
	return rpcRun{run}, nil
}

func (b coreRPC) States() []State {
	runs := b.c.Runs()
	out := make([]State, 0, len(runs))
	for _, run := range runs {
		out = append(out, run.State())
	}
	return out
}

func (b coreRPC) Models(ctx context.Context) ([]Model, error) { return b.c.Models(ctx) }

type rpcRun struct{ *Run }

func (r rpcRun) Subscribe() RPCStream { return r.Run.Subscribe() }

type RPCOptions struct {
	Settings *settings.Store
	// Config, when set, stands in for Settings, such as a daemon's.
	Config RPCSettings
	Model  string
	// Encode turns an event into what is written, such as one whose data
	// came from a daemon still encoded; nil writes it as it is.
	Encode func(Event) any
}

type RPCServer struct {
	core     RPCBackend
	settings RPCSettings
	encode   func(Event) any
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

func ServeRPC(ctx context.Context, r io.Reader, w io.Writer, c *Core, opts RPCOptions) error {
	if c == nil {
		return ErrRPCNoCore
	}
	return ServeRPCOn(ctx, r, w, CoreRPC(c), opts)
}

// ServeRPCOn is ServeRPC on any backend.
func ServeRPCOn(ctx context.Context, r io.Reader, w io.Writer, backend RPCBackend, opts RPCOptions) error {
	if backend == nil {
		return ErrRPCNoCore
	}
	if ctx == nil {
		return ErrNilContext
	}
	var config RPCSettings = opts.Config
	if config == nil && opts.Settings != nil {
		config = opts.Settings
	}
	encode := opts.Encode
	if encode == nil {
		encode = func(event Event) any { return event }
	}
	serverCtx, cancel := context.WithCancel(ctx)
	s := &RPCServer{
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
	if !errors.Is(err, context.Canceled) && !errors.Is(err, ErrClosed) {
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

func (s *RPCServer) read(reader *bufio.Reader) error {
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

func (s *RPCServer) dispatch(line []byte) bool {
	var cmd command
	if err := json.Unmarshal(line, &cmd); err != nil {
		s.respond(response{
			Type:    responseType,
			Command: RPCCommandParse,
			Success: false,
			Error:   "Failed to parse command: " + err.Error(),
		})
		return false
	}
	if cmd.Type == RPCCommandShutdown {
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

func (s *RPCServer) handle(cmd command) {
	switch cmd.Type {
	case RPCCommandStartRun:
		s.startRun(cmd)
	case RPCCommandAbort:
		s.abort(cmd)
	case RPCCommandSteer:
		s.input(cmd, true)
	case RPCCommandFollowUp:
		s.input(cmd, false)
	case RPCCommandClearQueue:
		s.clearQueue(cmd)
	case RPCCommandSetSteeringMode:
		s.setSteeringMode(cmd)
	case RPCCommandSetFollowUpMode:
		s.setFollowUpMode(cmd)
	case RPCCommandPermissionRespond:
		s.permission(cmd)
	case RPCCommandUIResponse:
		s.ui(cmd)
	case RPCCommandGetState:
		s.state(cmd)
	case RPCCommandGetRuns:
		s.runsState(cmd)
	case RPCCommandSetModel:
		s.setModel(cmd)
	case RPCCommandSetEffort:
		s.setEffort(cmd)
	case RPCCommandGetModels:
		s.models(cmd)
	case RPCCommandGetConfig:
		s.getConfig(cmd)
	case RPCCommandSetConfig:
		s.setConfig(cmd)
	case RPCCommandUnsetConfig:
		s.unsetConfig(cmd)
	case RPCCommandSetSecret:
		s.setSecret(cmd)
	case RPCCommandDeleteSecret:
		s.deleteSecret(cmd)
	case RPCCommandGetModelConfig:
		s.getModelConfig(cmd)
	case RPCCommandSetModelConfig:
		s.setModelConfig(cmd)
	case RPCCommandCloseRun:
		s.closeRun(cmd)
	case RPCCommandPrompt:
		s.respondError(cmd, ErrRPCRawPrompt)
	default:
		s.respondError(cmd, fmt.Errorf("unknown command: %s", cmd.Type))
	}
}

func (s *RPCServer) startRun(cmd command) {
	text := strings.TrimSpace(cmd.text())
	images, err := cmd.images()
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	if text == "" && len(images)+len(cmd.Files) == 0 {
		s.respondError(cmd, ErrEmptyTask)
		return
	}
	model := strings.TrimSpace(cmd.Model)
	pin := ""
	if model == "" && s.model != "" {
		model = s.model
		pin = s.model
	}
	run, err := s.core.StartRun(s.ctx, Task{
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
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), rpcCloseTimeout)
		closeErr := run.Close(closeCtx)
		cancel()
		s.mu.Lock()
		s.stopErrs = errors.Join(s.stopErrs, closeErr)
		s.mu.Unlock()
		s.respondError(cmd, ErrClosed)
		return
	}
	s.runs[run.ID()] = handle
	s.mu.Unlock()
	s.respondOK(cmd, runData{RunID: run.ID()})
	s.wg.Add(1)
	go s.forward(handle)
}

func (s *RPCServer) forward(handle *runHandle) {
	defer s.wg.Done()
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

func (s *RPCServer) abort(cmd command) {
	s.withRunTimeout(cmd, abortTimeout, func(ctx context.Context, run RPCRun) error {
		return run.Abort(ctx)
	})
}

func (s *RPCServer) input(cmd command, steer bool) {
	s.withRunTimeout(cmd, abortTimeout, func(ctx context.Context, run RPCRun) error {
		text := strings.TrimSpace(cmd.text())
		images, err := cmd.images()
		if err != nil {
			return err
		}
		with := Attached{Images: images, Files: cmd.Files}
		if text == "" && with.empty() {
			return ErrRPCEmptyMessage
		}
		if steer {
			return run.SteerWith(ctx, text, with)
		}
		return run.FollowUpWith(ctx, text, with)
	})
}

func (s *RPCServer) clearQueue(cmd command) {
	s.withRun(cmd, func(run RPCRun) (any, error) {
		ctx, cancel := context.WithTimeout(s.ctx, abortTimeout)
		defer cancel()
		return run.ClearQueue(ctx)
	})
}

func (s *RPCServer) setSteeringMode(cmd command) {
	s.withRunTimeout(cmd, abortTimeout, func(ctx context.Context, run RPCRun) error {
		return run.SetSteeringMode(ctx, cmd.Mode)
	})
}

func (s *RPCServer) setFollowUpMode(cmd command) {
	s.withRunTimeout(cmd, abortTimeout, func(ctx context.Context, run RPCRun) error {
		return run.SetFollowUpMode(ctx, cmd.Mode)
	})
}

func (s *RPCServer) permission(cmd command) {
	s.withRun(cmd, func(run RPCRun) (any, error) {
		if cmd.RequestID == "" {
			return nil, ErrRPCNoRequestID
		}
		if err := run.RespondPermission(cmd.RequestID, cmd.OptionID); err != nil {
			return nil, err
		}
		return runData{RunID: run.ID()}, nil
	})
}

func (s *RPCServer) ui(cmd command) {
	s.withRun(cmd, func(run RPCRun) (any, error) {
		id := cmd.idString()
		if id == "" {
			return nil, ErrRPCNoUIID
		}
		if err := run.RespondUI(id, cmd.Value, cmd.ok()); err != nil {
			return nil, err
		}
		return runData{RunID: run.ID()}, nil
	})
}

func (s *RPCServer) state(cmd command) {
	if cmd.RunID == "" {
		s.runsState(cmd)
		return
	}
	s.withRun(cmd, func(run RPCRun) (any, error) {
		return run.State(), nil
	})
}

func (s *RPCServer) runsState(cmd command) {
	s.respondOK(cmd, runsData{Runs: s.core.States()})
}

func (s *RPCServer) setModel(cmd command) {
	s.withRunTimeout(cmd, abortTimeout, func(ctx context.Context, run RPCRun) error {
		return run.SetModel(ctx, cmd.Model)
	})
}

func (s *RPCServer) setEffort(cmd command) {
	s.withRunTimeout(cmd, abortTimeout, func(ctx context.Context, run RPCRun) error {
		return run.SetEffort(ctx, cmd.Effort)
	})
}

func (s *RPCServer) models(cmd command) {
	ctx, cancel := context.WithTimeout(s.ctx, modelsTimeout)
	defer cancel()
	models, err := s.core.Models(ctx)
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	s.respondOK(cmd, modelsData{Models: models})
}

func (s *RPCServer) closeRun(cmd command) {
	s.withRun(cmd, func(run RPCRun) (any, error) {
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

func (s *RPCServer) lookup(cmd command) (RPCRun, error) {
	if strings.TrimSpace(cmd.RunID) == "" {
		return nil, ErrRPCNoRunID
	}
	return s.core.Run(cmd.RunID)
}

func (s *RPCServer) withRun(cmd command, fn func(RPCRun) (any, error)) {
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

func (s *RPCServer) withRunTimeout(cmd command, timeout time.Duration, fn func(context.Context, RPCRun) error) {
	s.withRun(cmd, func(run RPCRun) (any, error) {
		ctx, cancel := context.WithTimeout(s.ctx, timeout)
		defer cancel()
		if err := fn(ctx, run); err != nil {
			return nil, err
		}
		return runData{RunID: run.ID()}, nil
	})
}

func (s *RPCServer) respondOK(cmd command, data any) {
	s.respond(response{
		ID:      cmd.ID,
		Type:    responseType,
		Command: cmd.Type,
		Success: true,
		Data:    data,
	})
}

func (s *RPCServer) respondError(cmd command, err error) {
	s.respond(response{
		ID:      cmd.ID,
		Type:    responseType,
		Command: cmd.Type,
		Success: false,
		Error:   err.Error(),
	})
}

func (s *RPCServer) respond(resp response) {
	if err := s.out.write(resp); err != nil {
		s.cancel()
	}
}

func (s *RPCServer) stop(ctx context.Context) error {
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
