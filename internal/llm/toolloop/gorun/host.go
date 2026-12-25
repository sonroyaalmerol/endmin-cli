package gorun

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/traefik/yaegi/v2/vm"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

const RunProgramCall = "run_program"

var ErrNoHost = errors.New("this script cannot call the host")

var ErrCallTooLarge = fmt.Errorf("the host call is larger than %d MiB", maxCallBytes/mebibyte)

type Dispatcher func(ctx context.Context, name string, args json.RawMessage) (string, int, error)

type Timer interface {
	Stop() bool
	Reset(d time.Duration) bool
}

type Clock interface {
	Now() time.Time
	AfterFunc(d time.Duration, f func()) Timer
}

type wallClock struct{}

func (wallClock) Now() time.Time                            { return time.Now() }
func (wallClock) AfterFunc(d time.Duration, f func()) Timer { return time.AfterFunc(d, f) }

type budget struct {
	clock Clock
	timer Timer
	left  time.Duration
	since time.Time
}

func startBudget(clock Clock, limit time.Duration, expire func()) *budget {
	if clock == nil {
		clock = wallClock{}
	}
	b := &budget{clock: clock, left: limit, since: clock.Now()}
	if limit > 0 {
		b.timer = clock.AfterFunc(limit, expire)
	}
	return b
}

func (b *budget) pause() {
	if b.timer != nil && b.timer.Stop() {
		b.left -= b.clock.Now().Sub(b.since)
	}
}

func (b *budget) resume() {
	if b.timer != nil {
		b.since = b.clock.Now()
		b.timer.Reset(max(b.left, 0))
	}
}

func (b *budget) stop() {
	if b.timer != nil {
		b.timer.Stop()
	}
}

func serveHost(ctx context.Context, stdin io.Writer, request []byte, calls <-chan []byte, dispatch Dispatcher, limit *budget) error {
	frames := &frameWriter{w: stdin}
	sendErr := frames.send(frameRequest, "", request)
	var head [replyHead]byte
	for call := range calls {
		limit.pause()
		output, code, callErr := dispatchCall(ctx, dispatch, call)
		limit.resume()
		var message string
		head[0] = 0
		if callErr != nil {
			head[0] = 1
			message = callErr.Error()
		}
		binary.BigEndian.PutUint64(head[replyCodeAt:], uint64(code))
		binary.BigEndian.PutUint32(head[replySizeAt:], uint32(len(message)))
		if err := frames.send(frameReply, output, head[:], []byte(message)); err != nil {
			sendErr = errors.Join(sendErr, err)
		}
	}
	if isBrokenPipe(sendErr) {
		return nil
	}
	return base.IgnoreClosed(sendErr)
}

func dispatchCall(ctx context.Context, dispatch Dispatcher, call []byte) (string, int, error) {
	if dispatch == nil {
		return "", 1, ErrNoHost
	}
	if err := ctx.Err(); err != nil {
		return "", 1, err
	}
	if len(call) < callHead {
		return "", 1, errFrame
	}
	end := callHead + int(binary.BigEndian.Uint32(call))
	if end > len(call) {
		return "", 1, errFrame
	}
	return dispatch(ctx, string(call[callHead:end]), json.RawMessage(call[end:]))
}

type hostCaller struct {
	mu      sync.Mutex
	frames  *frameWriter
	replies *frameReader
	head    [callHead]byte
}

func (h *hostCaller) call(name, args string) (string, int, error) {
	if callHead+len(name)+len(args) > maxCallBytes {
		return "", 1, ErrCallTooLarge
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	binary.BigEndian.PutUint32(h.head[:], uint32(len(name)))
	if err := h.frames.send(frameCall, args, h.head[:], []byte(name)); err != nil {
		return "", 1, err
	}
	reply, err := h.replies.next(frameReply)
	if err != nil {
		return "", 1, err
	}
	if len(reply) < replyHead {
		return "", 1, errFrame
	}
	code := int(int64(binary.BigEndian.Uint64(reply[replyCodeAt:])))
	end := replyHead + int(binary.BigEndian.Uint32(reply[replySizeAt:]))
	if end > len(reply) {
		return "", 1, errFrame
	}
	if reply[0] != 0 {
		err = errors.New(string(reply[replyHead:end]))
	}
	return string(reply[end:]), code, err
}

func (h *hostCaller) run(argv []string) (string, int, error) {
	args, err := json.Marshal(struct {
		Argv []string `json:"argv"`
	}{argv})
	if err != nil {
		return "", 1, err
	}
	return h.call(RunProgramCall, string(args))
}

const hostVars = `import (
	"errors"
	"os"
)
var __hostTool func(string, string) (string, int, error)
var __hostRun func([]string) (string, int, error)
var __hostStdio = []*os.File{os.Stdin, os.Stdout, os.Stderr}
func __hostCloseStdio() error {
	var err error
	for _, f := range __hostStdio {
		if f == nil {
			continue
		}
		if closeErr := f.Close(); closeErr != nil && !errors.Is(closeErr, os.ErrClosed) {
			err = errors.Join(err, closeErr)
		}
	}
	return err
}`

const hostFuncs = `type __hostBinding struct{}
func (*__hostBinding) Bind(tool func(string, string) (string, int, error), run func([]string) (string, int, error)) {
	__hostTool, __hostRun = tool, run
}
func tool(name, argsJSON string) (string, int, error) { return __hostTool(name, argsJSON) }
func run(argv ...string) (string, int, error) { return __hostRun(argv) }
&__hostBinding{}`

func bindHost(ctx context.Context, session *vm.Session, host *hostCaller) (func() error, error) {
	if _, err := session.Eval(ctx, hostVars); err != nil {
		return nil, err
	}
	cleanup := func() error {
		_, err := session.Eval(context.WithoutCancel(ctx), "__hostCloseStdio()")
		return err
	}
	bindings, err := session.Eval(ctx, hostFuncs)
	if err != nil {
		return cleanup, err
	}
	if _, err = bindings[0].Call(ctx, "Bind", host.call, host.run); err != nil {
		return cleanup, err
	}
	return cleanup, nil
}
