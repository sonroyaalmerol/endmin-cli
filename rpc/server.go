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

	"github.com/sonroyaalmerol/snry-agy/core"
)

const (
	shutdownTimeout = 10 * time.Second
	abortTimeout    = 30 * time.Second
	modelsTimeout   = 60 * time.Second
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

type Server struct {
	core   *core.Core
	out    *encoder
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu      sync.Mutex
	runs    map[string]*runHandle
	stopped bool
}

func Serve(ctx context.Context, r io.Reader, w io.Writer, c *core.Core) error {
	if c == nil {
		return ErrNoCore
	}
	if ctx == nil {
		ctx = context.Background()
	}
	serverCtx, cancel := context.WithCancel(ctx)
	s := &Server{
		core:   c,
		out:    newEncoder(w),
		ctx:    serverCtx,
		cancel: cancel,
		runs:   make(map[string]*runHandle),
	}
	err := s.read(bufio.NewReader(r))
	s.stop()
	if readErr := s.out.failure(); readErr != nil && err == nil {
		err = readErr
	}
	return err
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
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.handle(cmd)
	}()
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
	run, err := s.core.StartRun(s.ctx, core.Task{
		Text:    text,
		Cwd:     cmd.Cwd,
		AddDirs: cmd.AddDirs,
		Model:   cmd.Model,
		Effort:  cmd.Effort,
	})
	if err != nil {
		s.respondError(cmd, err)
		return
	}
	handle := &runHandle{run: run, sub: run.Subscribe()}
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		_ = run.Close(context.Background())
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
	s.withRun(cmd, func(run *core.Run) (any, error) {
		text := strings.TrimSpace(cmd.text())
		if text == "" {
			return nil, ErrEmptyMessage
		}
		var err error
		if steer {
			err = run.Steer(text)
		} else {
			err = run.FollowUp(text)
		}
		if err != nil {
			return nil, err
		}
		return runData{RunID: run.ID()}, nil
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
		if err := run.Close(context.Background()); err != nil {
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
	_ = s.out.write(resp)
}

func (s *Server) stop() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	handles := make([]*runHandle, 0, len(s.runs))
	for id, handle := range s.runs {
		handles = append(handles, handle)
		delete(s.runs, id)
	}
	s.mu.Unlock()
	s.cancel()
	for _, handle := range handles {
		_ = handle.run.Close(context.Background())
	}
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(shutdownTimeout):
	}
}
