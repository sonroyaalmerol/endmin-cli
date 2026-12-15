package endmin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	execChunkSize   = 64 * 1024
	stderrTailBytes = 16384
	forceKillDelay  = 3 * time.Second
)

type RunOpts struct {
	Env       []string
	Cwd       string
	Stdin     io.Reader
	Timeout   time.Duration
	Idle      time.Duration
	MaxBuffer int
}

type Result struct {
	Stdout    string
	Stderr    string
	Code      int
	Killed    bool
	Truncated bool
}

type Runner interface {
	Run(ctx context.Context, name string, args []string, opts RunOpts, onLine func(string)) (Result, error)
}

type ExecRunner struct {
	Env []string
}

func (r ExecRunner) Run(ctx context.Context, name string, args []string, opts RunOpts, onLine func(string)) (Result, error) {
	if onLine == nil {
		onLine = func(string) {}
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if opts.Timeout > 0 {
		var stop context.CancelFunc
		runCtx, stop = context.WithTimeout(runCtx, opts.Timeout)
		defer stop()
	}

	cmd := exec.Command(name, args...)
	cmd.Dir = opts.Cwd
	cmd.Stdin = opts.Stdin
	prepareCmd(cmd)
	cmd.Env = r.Env
	if opts.Env != nil {
		base := r.Env
		if base == nil {
			base = os.Environ()
		}
		cmd.Env = append(slices.Clone(base), opts.Env...)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Result{Stderr: err.Error(), Code: 1}, nil
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return Result{Stderr: err.Error(), Code: 1}, nil
	}
	if err := cmd.Start(); err != nil {
		return Result{Stderr: err.Error(), Code: 1}, nil
	}
	tree := attachTree(cmd.Process)

	state := &streamState{maxBuffer: opts.MaxBuffer}
	var readers sync.WaitGroup
	readers.Add(2)
	go func() {
		defer readers.Done()
		pumpLines(idleReader(stdout, opts.Idle, cancel), state, onLine)
	}()
	go func() {
		defer readers.Done()
		pumpTail(stderr, state)
	}()

	reaped := make(chan struct{})
	var killMu sync.Mutex
	var killErr error
	exited := false
	kill := func(force bool) {
		killMu.Lock()
		defer killMu.Unlock()
		if !exited {
			killErr = errors.Join(killErr, terminateTree(tree, force))
		}
	}
	go func() {
		select {
		case <-runCtx.Done():
			state.markKilled()
			kill(false)
			timer := time.NewTimer(forceKillDelay)
			defer timer.Stop()
			select {
			case <-reaped:
			case <-timer.C:
				kill(true)
			}
		case <-reaped:
		}
	}()

	readers.Wait()
	waitExited(cmd.Process.Pid)
	killMu.Lock()
	exited = true
	// The kill goroutine can no longer touch the tree once exited is set and the
	// mutex is released, so its accumulated failure can be read without a race.
	signalErr := killErr
	killMu.Unlock()
	waitErr := cmd.Wait()
	close(reaped)
	treeErr := errors.Join(signalErr, tree.Close())

	res := Result{
		Stdout:    state.stdoutText(),
		Stderr:    state.stderrText(),
		Killed:    state.killed || runCtx.Err() != nil,
		Truncated: state.truncated,
	}
	if waitErr != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](waitErr); ok {
			res.Code = exitErr.ExitCode()
		} else {
			res.Code = 1
			if res.Stderr == "" {
				res.Stderr = waitErr.Error()
			}
		}
		if res.Code < 0 {
			res.Code = 1
		}
	}
	return res, treeErr
}

type streamState struct {
	mu        sync.Mutex
	maxBuffer int
	stdout    []byte
	stderr    []byte
	killed    bool
	truncated bool
}

func (s *streamState) accept(chunk []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stdout = append(s.stdout, chunk...)
	if s.maxBuffer <= 0 || len(s.stdout) <= s.maxBuffer {
		return
	}
	s.truncated = true
	s.stdout = s.stdout[len(s.stdout)-s.maxBuffer:]
	if idx := bytes.IndexByte(s.stdout, '\n'); idx >= 0 {
		s.stdout = s.stdout[idx+1:]
	} else {
		for len(s.stdout) > 0 && !utf8.RuneStart(s.stdout[0]) {
			s.stdout = s.stdout[1:]
		}
	}
	if cap(s.stdout) > 2*s.maxBuffer {
		s.stdout = append([]byte(nil), s.stdout...)
	}
}

func (s *streamState) acceptErr(chunk []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stderr = append(s.stderr, chunk...)
	if len(s.stderr) <= stderrTailBytes {
		return
	}
	s.stderr = s.stderr[len(s.stderr)-stderrTailBytes:]
	for len(s.stderr) > 0 && !utf8.RuneStart(s.stderr[0]) {
		s.stderr = s.stderr[1:]
	}
}

func (s *streamState) markKilled() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.killed = true
}

func (s *streamState) stdoutText() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.stdout)
}

func (s *streamState) stderrText() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.stderr)
}

type activityReader struct {
	r     io.Reader
	idle  time.Duration
	timer *time.Timer
}

func idleReader(r io.Reader, idle time.Duration, expire func()) io.Reader {
	if idle <= 0 {
		return r
	}
	return &activityReader{r: r, idle: idle, timer: time.AfterFunc(idle, expire)}
}

func (a *activityReader) Read(p []byte) (int, error) {
	n, err := a.r.Read(p)
	if n > 0 {
		a.timer.Reset(a.idle)
	}
	if err != nil {
		a.timer.Stop()
	}
	return n, err
}

func pumpLines(rd io.Reader, state *streamState, onLine func(string)) {
	buf := make([]byte, execChunkSize)
	var pending []byte
	for {
		n, err := rd.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			state.accept(chunk)
			pending = append(pending, chunk...)
			for {
				idx := bytes.IndexByte(pending, '\n')
				if idx < 0 {
					break
				}
				line := pending[:idx]
				pending = pending[idx+1:]
				if len(line) > 0 {
					onLine(string(line))
				}
			}
		}
		if err != nil {
			break
		}
	}
	if len(pending) > 0 {
		onLine(string(pending))
	}
}

func pumpTail(rd io.Reader, state *streamState) {
	buf := make([]byte, execChunkSize)
	for {
		n, err := rd.Read(buf)
		if n > 0 {
			state.acceptErr(buf[:n])
		}
		if err != nil {
			break
		}
	}
}

type agyCollector struct {
	seen      bool
	final     map[string]any
	edits     int
	malformed bool
}

func (c *agyCollector) line(line string) {
	c.seen = true
	if !strings.HasPrefix(line, "{") {
		return
	}
	var event map[string]any
	if err := json.Unmarshal([]byte(line), &event); err != nil {
		c.malformed = true
		return
	}
	if event["event"] == "result" {
		c.final, _ = event["result"].(map[string]any)
	}
	step, _ := event["step_update"].(map[string]any)
	if step != nil && step["step_type"] == "tool" && step["state"] == "DONE" && implementerEditRe.MatchString(str(step["tool_name"])) {
		c.edits++
	}
}

func (c *agyCollector) fromStdout(stdout string) {
	if c.seen {
		return
	}
	for line := range strings.SplitSeq(stdout, "\n") {
		c.line(line)
	}
}

func teeLines(fns ...func(string)) func(string) {
	return func(line string) {
		for _, fn := range fns {
			if fn != nil {
				fn(line)
			}
		}
	}
}
