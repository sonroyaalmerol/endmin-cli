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
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

const (
	shutdownTimeout = 10 * time.Second
	abortTimeout    = 30 * time.Second
	modelsTimeout   = 60 * time.Second
	closeTimeout    = 5 * time.Second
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
	run *core.Run
	sub *core.Subscription
}

type Options struct {
	Settings *settings.Store
	Model    string
}

type Server struct {
	core     *core.Core
	settings *settings.Store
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

func Serve(ctx context.Context, r io.Reader, w io.Writer, c *core.Core) error {
	return ServeWithOptions(ctx, r, w, c, Options{})
}

func ServeWithOptions(ctx context.Context, r io.Reader, w io.Writer, c *core.Core, opts Options) error {
	if c == nil {
		return ErrNoCore
	}
	if ctx == nil {
		return ErrNilContext
	}
	serverCtx, cancel := context.WithCancel(ctx)
	s := &Server{
		core:     c,
		settings: opts.Settings,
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
	if text == "" {
		s.respondError(cmd, ErrEmptyTask)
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
	})
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	handle := &runHandle{run: run, sub: run.Subscribe()}
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), closeTimeout)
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
	for {
		select {
		case event, ok := <-handle.sub.Events():
			if !ok {
				return
			}
			if err := s.out.write(event); err != nil {
				s.cancel()
				return
			}
		case <-s.ctx.Done():
			return
		}
	}
}

func (s *Server) abort(cmd command) {
	s.withRunTimeout(cmd, abortTimeout, func(ctx context.Context, run *core.Run) error {
		return run.Abort(ctx)
	})
}

func (s *Server) input(cmd command, steer bool) {
	s.withRunTimeout(cmd, abortTimeout, func(ctx context.Context, run *core.Run) error {
		text := strings.TrimSpace(cmd.text())
		if text == "" {
			return ErrEmptyMessage
		}
		if steer {
			return run.Steer(ctx, text)
		}
		return run.FollowUp(ctx, text)
	})
}

func (s *Server) clearQueue(cmd command) {
	s.withRun(cmd, func(run *core.Run) (any, error) {
		ctx, cancel := context.WithTimeout(s.ctx, abortTimeout)
		defer cancel()
		return run.ClearQueue(ctx)
	})
}

func (s *Server) setSteeringMode(cmd command) {
	s.withRunTimeout(cmd, abortTimeout, func(ctx context.Context, run *core.Run) error {
		return run.SetSteeringMode(ctx, cmd.Mode)
	})
}

func (s *Server) setFollowUpMode(cmd command) {
	s.withRunTimeout(cmd, abortTimeout, func(ctx context.Context, run *core.Run) error {
		return run.SetFollowUpMode(ctx, cmd.Mode)
	})
}

func (s *Server) permission(cmd command) {
	s.withRun(cmd, func(run *core.Run) (any, error) {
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
	s.withRun(cmd, func(run *core.Run) (any, error) {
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
	s.withRun(cmd, func(run *core.Run) (any, error) {
		return run.State(), nil
	})
}

func (s *Server) runsState(cmd command) {
	runs := s.core.Runs()
	states := make([]core.State, 0, len(runs))
	for _, run := range runs {
		states = append(states, run.State())
	}
	s.respondOK(cmd, runsData{Runs: states})
}

func (s *Server) setModel(cmd command) {
	s.withRunTimeout(cmd, abortTimeout, func(ctx context.Context, run *core.Run) error {
		return run.SetModel(ctx, cmd.Model)
	})
}

func (s *Server) setEffort(cmd command) {
	s.withRunTimeout(cmd, abortTimeout, func(ctx context.Context, run *core.Run) error {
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
	s.withRun(cmd, func(run *core.Run) (any, error) {
		s.mu.Lock()
		delete(s.runs, run.ID())
		s.mu.Unlock()
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), closeTimeout)
		defer cancel()
		if err := run.Close(closeCtx); err != nil {
			return nil, err
		}
		return runData{RunID: run.ID()}, nil
	})
}

func (s *Server) lookup(cmd command) (*core.Run, error) {
	if strings.TrimSpace(cmd.RunID) == "" {
		return nil, ErrNoRunID
	}
	return s.core.Run(cmd.RunID)
}

func (s *Server) withRun(cmd command, fn func(*core.Run) (any, error)) {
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

func (s *Server) withRunTimeout(cmd command, timeout time.Duration, fn func(context.Context, *core.Run) error) {
	s.withRun(cmd, func(run *core.Run) (any, error) {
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
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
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
