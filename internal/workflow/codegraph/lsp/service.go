package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	defaultTimeout  = 45 * time.Second
	maxSynced       = 200
	defaultIdle     = 5 * time.Minute
	shutdownTimeout = 2 * time.Second
)

var ErrUnavailable = errors.New("lsp: the language server is unavailable")

type Command struct {
	Root        string
	Documents   []string
	diagnostics bool
	Argv        []string
	Env         []string
}

func (c Command) identity() string {
	return c.Root + "\x00" + strings.Join(c.Argv, "\x00")
}

type Launcher func(ctx context.Context, command Command) (io.ReadWriteCloser, error)

type Config struct {
	Launch  Launcher
	Timeout time.Duration
	Idle    time.Duration
	After   func(d time.Duration, fire func()) (stop func())
}

type Service struct {
	config Config
	turn   sync.Mutex
	live   *session
	uses   int
}

type session struct {
	identity string
	life     context.Context
	conn     *conn
	sources  sources
	open     map[string]int
	stopIdle func()
}

func NewService(config Config) *Service {
	if config.Timeout <= 0 {
		config.Timeout = defaultTimeout
	}
	if config.Idle <= 0 {
		config.Idle = defaultIdle
	}
	if config.After == nil {
		config.After = func(d time.Duration, fire func()) func() {
			timer := time.AfterFunc(d, fire)
			return func() { timer.Stop() }
		}
	}
	return &Service{config: config}
}

func (s *Service) Close() error {
	s.turn.Lock()
	defer s.turn.Unlock()
	return s.stop()
}

func (s *Service) with(ctx context.Context, command Command, ask func(context.Context, *conn) error) error {
	s.turn.Lock()
	defer s.turn.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	s.uses++
	bounded, cancel := context.WithTimeout(ctx, s.config.Timeout)
	defer cancel()
	err := s.ready(bounded, command)
	ready := err == nil
	if ready && command.diagnostics && s.live.conn.pushOnly {
		c := s.live.conn
		c.mu.Lock()
		c.published = make(map[string]chan json.RawMessage)
		for _, path := range command.Documents {
			c.published[URI(path)] = make(chan json.RawMessage, 1)
		}
		c.mu.Unlock()
		defer func() { c.mu.Lock(); c.published = nil; c.mu.Unlock() }()
	}
	if ready {
		for _, path := range command.Documents {
			if s.live.open[path] == 0 {
				if err = s.live.overlay(bounded, fileEvent{URI: URI(path), path: path, Type: fileCreated}); err != nil {
					break
				}
			}
		}
	}
	if err == nil {
		err = ask(bounded, s.live.conn)
	}
	broken := !ready || bounded.Err() != nil && ctx.Err() == nil || s.live.conn.failure() != nil
	if err != nil && broken {
		s.discard()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	s.armIdle()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func (s *Service) ready(ctx context.Context, command Command) error {
	lang := languages[".go"]
	if len(command.Documents) > 0 {
		lang = languageOf(command.Documents[0])
	}
	current, err := scan(command.Root, lang.command)
	if err != nil {
		return err
	}
	if s.live != nil && (command.diagnostics && s.live.conn.pushOnly || s.live.identity != command.identity() || s.live.conn.failure() != nil || !current.complete) {
		s.discard()
	}
	if s.live == nil {
		return s.start(ctx, command, current)
	}
	s.live.stopIdle()
	changed := s.live.sources.changes(current)
	if len(changed) > maxSynced {
		s.discard()
		return s.start(ctx, command, current)
	}
	s.live.sources = current
	return s.live.sync(ctx, changed)
}

func (s *Service) start(ctx context.Context, command Command, current sources) error {
	transport, err := s.config.Launch(ctx, command)
	if err != nil {
		return err
	}
	life := context.WithoutCancel(ctx)
	s.live = &session{identity: command.identity(), life: life, conn: newConn(life, transport), sources: current, open: map[string]int{}, stopIdle: func() {}}
	root := URI(command.Root)
	params := initializeParams{
		ProcessID:             os.Getpid(),
		RootURI:               root,
		WorkspaceFolders:      []workspaceFolder{{URI: root, Name: "workspace"}},
		InitializationOptions: initializationOptions{PullDiagnostics: true},
		Capabilities:          capabilities{Workspace: workspaceCapabilities{WorkspaceEdit: workspaceEditCapabilities{DocumentChanges: true}}},
	}
	reply, err := s.live.conn.call(ctx, params)
	if err != nil {
		return err
	}
	var init struct {
		Capabilities *struct{ DiagnosticProvider json.RawMessage }
	}
	if len(reply) > 0 && json.Unmarshal(reply, &init) == nil && init.Capabilities != nil {
		provider := string(init.Capabilities.DiagnosticProvider)
		s.live.conn.pushOnly = provider == "" || provider == "false" || provider == "null"
	}
	return s.live.conn.notify(ctx, initializedParams{})
}

func (s *Service) armIdle() {
	if s.live == nil {
		return
	}
	uses := s.uses
	s.live.stopIdle = s.config.After(s.config.Idle, func() {
		s.turn.Lock()
		defer s.turn.Unlock()
		if s.uses == uses {
			s.discard()
		}
	})
}

func (s *Service) discard() {
	if err := s.stop(); err != nil {
		slog.Debug("lsp: stop the server", "error", err)
	}
}

func (s *Service) stop() error {
	live := s.live
	if live == nil {
		return nil
	}
	s.live = nil
	live.stopIdle()
	var farewell error
	if live.conn.failure() == nil {
		ctx, cancel := context.WithTimeout(live.life, min(shutdownTimeout, s.config.Timeout))
		defer cancel()
		if _, farewell = live.conn.call(ctx, shutdownParams{}); farewell == nil {
			farewell = live.conn.notify(ctx, exitParams{})
		}
	}
	return errors.Join(farewell, live.conn.close())
}
