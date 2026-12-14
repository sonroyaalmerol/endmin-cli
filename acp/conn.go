package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"sync"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/borrowcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/errs"
)

type RequestHandler func(ctx context.Context, method string, params json.RawMessage) (any, *RPCError)

type NotificationHandler func(ctx context.Context, method string, params json.RawMessage)

type inbound struct {
	JSONRPC string     `json:"jsonrpc"`
	ID      *borrowed  `json:"id,omitempty"`
	Method  methodName `json:"method,omitempty"`
	Params  borrowed   `json:"params,omitempty"`
	Result  borrowed   `json:"result,omitempty"`
	Error   *RPCError  `json:"error,omitempty"`
}

type methodName string

func (m *methodName) UnmarshalJSON(data []byte) error {
	if len(data) >= 2 && data[0] == '"' && data[len(data)-1] == '"' {
		inner := data[1 : len(data)-1]
		if bytes.IndexByte(inner, '\\') < 0 {
			if known, ok := knownMethod(inner); ok {
				*m = methodName(known)
				return nil
			}
		}
	}
	var name string
	if err := json.Unmarshal(data, &name); err != nil {
		return err
	}
	*m = methodName(name)
	return nil
}

func knownMethod(name []byte) (string, bool) {
	switch string(name) {
	case MethodInitialize:
		return MethodInitialize, true
	case MethodAuthenticate:
		return MethodAuthenticate, true
	case MethodSessionNew:
		return MethodSessionNew, true
	case MethodSessionLoad:
		return MethodSessionLoad, true
	case MethodSessionResume:
		return MethodSessionResume, true
	case MethodSessionPrompt:
		return MethodSessionPrompt, true
	case MethodSessionCancel:
		return MethodSessionCancel, true
	case MethodSessionSetMode:
		return MethodSessionSetMode, true
	case MethodSessionSetModel:
		return MethodSessionSetModel, true
	case MethodSessionSetConfig:
		return MethodSessionSetConfig, true
	case MethodSessionClose:
		return MethodSessionClose, true
	case MethodSessionUpdate:
		return MethodSessionUpdate, true
	case MethodRequestPermission:
		return MethodRequestPermission, true
	case MethodReadTextFile:
		return MethodReadTextFile, true
	case MethodWriteTextFile:
		return MethodWriteTextFile, true
	case MethodTakeSteering:
		return MethodTakeSteering, true
	}
	return "", false
}

type outbound struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  any             `json:"params,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

const (
	maxPooledBuffer  = 4 << 20
	maxPooledBuffers = 16
	maxRetainedBytes = 8 << 20
)

var bufferPool = struct {
	mu       sync.Mutex
	free     []*bytes.Buffer
	retained int
}{}

func getBuffer() *bytes.Buffer {
	bufferPool.mu.Lock()
	defer bufferPool.mu.Unlock()
	n := len(bufferPool.free)
	if n == 0 {
		return new(bytes.Buffer)
	}
	buf := bufferPool.free[n-1]
	bufferPool.free[n-1] = nil
	bufferPool.free = bufferPool.free[:n-1]
	bufferPool.retained -= buf.Cap()
	return buf
}

type callResult struct {
	result json.RawMessage
	err    error
}

type Conn struct {
	r         io.Reader
	w         io.WriteCloser
	writeCh   chan *bytes.Buffer
	done      chan struct{}
	closeOnce sync.Once
	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	waitOnce  sync.Once
	waited    chan struct{}

	mu       sync.Mutex
	nextID   int64
	pending  map[int64]chan callResult
	requests RequestHandler
	notifies NotificationHandler
	onError  func(error)
}

func NewConn(ctx context.Context, r io.Reader, w io.WriteCloser) *Conn {
	connCtx, cancel := context.WithCancel(ctx)
	c := &Conn{
		r:       r,
		w:       w,
		writeCh: make(chan *bytes.Buffer, 64),
		done:    make(chan struct{}),
		ctx:     connCtx,
		cancel:  cancel,
		pending: make(map[int64]chan callResult),
		waited:  make(chan struct{}),
	}
	c.wg.Go(c.readLoop)
	c.wg.Go(c.writeLoop)
	return c
}

func (c *Conn) Wait(ctx context.Context) error {
	c.waitOnce.Do(func() {
		go func() {
			c.wg.Wait()
			close(c.waited)
		}()
	})
	select {
	case <-c.waited:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Conn) SetRequestHandler(h RequestHandler) {
	c.mu.Lock()
	c.requests = h
	c.mu.Unlock()
}

func (c *Conn) SetNotificationHandler(h NotificationHandler) {
	c.mu.Lock()
	c.notifies = h
	c.mu.Unlock()
}

func (c *Conn) OnError(fn func(error)) {
	c.mu.Lock()
	c.onError = fn
	c.mu.Unlock()
}

func (c *Conn) Done() <-chan struct{} {
	return c.done
}

func (c *Conn) Call(ctx context.Context, method string, params, result any) error {
	id := c.allocateID()
	rawID := strconv.AppendInt(nil, id, 10)
	ch := make(chan callResult, 1)
	select {
	case <-c.done:
		return ErrClosed
	default:
	}
	c.mu.Lock()
	c.pending[id] = ch
	c.mu.Unlock()
	env := outbound{JSONRPC: "2.0", ID: rawID, Method: method, Params: paramValue(params)}
	if err := c.send(env); err != nil {
		c.forget(id)
		return err
	}
	select {
	case res := <-ch:
		if res.err != nil {
			return res.err
		}
		if result != nil && len(res.result) > 0 {
			if err := json.Unmarshal(res.result, result); err != nil {
				return err
			}
		}
		return nil
	case <-ctx.Done():
		c.forget(id)
		return ctx.Err()
	case <-c.done:
		c.forget(id)
		return ErrClosed
	}
}

func (c *Conn) Notify(method string, params any) error {
	return c.send(outbound{JSONRPC: "2.0", Method: method, Params: paramValue(params)})
}

func (c *Conn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		c.cancel()
		close(c.done)
		c.failPending(ErrClosed)
		if c.w != nil {
			err = c.w.Close()
		}
	})
	return err
}

func (c *Conn) allocateID() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextID++
	return c.nextID
}

func (c *Conn) forget(id int64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

func (c *Conn) failPending(err error) {
	c.mu.Lock()
	pending := c.pending
	c.pending = make(map[int64]chan callResult)
	c.mu.Unlock()
	for _, ch := range pending {
		select {
		case ch <- callResult{err: err}:
		default:
		}
	}
}

func (c *Conn) send(env outbound) error {
	buf, err := encodeEnvelope(env)
	if err != nil {
		return err
	}
	return c.dispatch(buf)
}

func encodeEnvelope(env outbound) (*bytes.Buffer, error) {
	if env.Error == nil {
		params, paramsPresent, paramsRaw := envelopeRaw(env.Params)
		result, resultPresent, resultRaw := envelopeRaw(env.Result)
		if (paramsPresent || resultPresent) && paramsRaw && resultRaw {
			return encodeRawEnvelope(env, params, paramsPresent, result, resultPresent)
		}
	}
	buf := getBuffer()
	if err := json.NewEncoder(buf).Encode(env); err != nil {
		releaseBuffer(buf)
		return nil, err
	}
	return buf, nil
}

func envelopeRaw(v any) (json.RawMessage, bool, bool) {
	if v == nil {
		return nil, false, true
	}
	raw, ok := v.(json.RawMessage)
	if !ok || len(raw) == 0 {
		return nil, false, false
	}
	return raw, true, true
}

func encodeRawEnvelope(env outbound, params json.RawMessage, paramsPresent bool, result json.RawMessage, resultPresent bool) (*bytes.Buffer, error) {
	buf := getBuffer()
	if err := appendEnvelope(buf, env, params, paramsPresent, result, resultPresent); err != nil {
		releaseBuffer(buf)
		return nil, err
	}
	return buf, nil
}

func appendEnvelope(buf *bytes.Buffer, env outbound, params json.RawMessage, paramsPresent bool, result json.RawMessage, resultPresent bool) error {
	buf.Grow(envelopeLen(env, params, paramsPresent, result, resultPresent))
	head := appendJSONString(append(buf.AvailableBuffer(), `{"jsonrpc":`...), env.JSONRPC)
	if len(env.ID) > 0 {
		if err := writeJSONField(buf, append(head, `,"id":`...), env.ID); err != nil {
			return err
		}
		head = buf.AvailableBuffer()
	}
	if env.Method != "" {
		head = appendJSONString(append(head, `,"method":`...), env.Method)
	}
	if paramsPresent {
		if err := writeJSONField(buf, append(head, `,"params":`...), params); err != nil {
			return err
		}
		head = buf.AvailableBuffer()
	}
	if resultPresent {
		if err := writeJSONField(buf, append(head, `,"result":`...), result); err != nil {
			return err
		}
		head = buf.AvailableBuffer()
	}
	_, err := buf.Write(append(head, "}\n"...))
	return err
}

func writeJSONField(buf *bytes.Buffer, head, raw []byte) error {
	if _, err := buf.Write(head); err != nil {
		return err
	}
	return json.Compact(buf, raw)
}

const hexDigits = "0123456789abcdef"

func envelopeLen(env outbound, params json.RawMessage, paramsPresent bool, result json.RawMessage, resultPresent bool) int {
	size := len(`{"jsonrpc":`) + jsonStringLen(env.JSONRPC)
	if len(env.ID) > 0 {
		size += len(`,"id":`) + len(env.ID)
	}
	if env.Method != "" {
		size += len(`,"method":`) + jsonStringLen(env.Method)
	}
	if paramsPresent {
		size += len(`,"params":`) + len(params)
	}
	if resultPresent {
		size += len(`,"result":`) + len(result)
	}
	return size + len("}\n")
}

func jsonStringLen(s string) int {
	size := 2
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			switch {
			case b >= 0x20 && b != '"' && b != '\\' && b != '<' && b != '>' && b != '&':
				size++
			case b == '"' || b == '\\' || b == '\n' || b == '\r' || b == '\t':
				size += 2
			default:
				size += 6
			}
			i++
			continue
		}
		r, width := utf8.DecodeRuneInString(s[i:])
		if (r == utf8.RuneError && width == 1) || r == '\u2028' || r == '\u2029' {
			size += 6
		} else {
			size += width
		}
		i += width
	}
	return size
}

func appendJSONString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			if b >= 0x20 && b != '"' && b != '\\' && b != '<' && b != '>' && b != '&' {
				i++
				continue
			}
			if start < i {
				dst = append(dst, s[start:i]...)
			}
			switch b {
			case '"', '\\':
				dst = append(dst, '\\', b)
			case '\n':
				dst = append(dst, `\n`...)
			case '\r':
				dst = append(dst, `\r`...)
			case '\t':
				dst = append(dst, `\t`...)
			default:
				dst = append(dst, `\u00`...)
				dst = append(dst, hexDigits[b>>4], hexDigits[b&0xF])
			}
			i++
			start = i
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			if start < i {
				dst = append(dst, s[start:i]...)
			}
			dst = append(dst, `\ufffd`...)
			i += size
			start = i
			continue
		}
		if r == '\u2028' || r == '\u2029' {
			if start < i {
				dst = append(dst, s[start:i]...)
			}
			dst = append(dst, `\u202`...)
			dst = append(dst, hexDigits[r&0xF])
			i += size
			start = i
			continue
		}
		i += size
	}
	if start < len(s) {
		dst = append(dst, s[start:]...)
	}
	return append(dst, '"')
}

func releaseBuffer(buf *bytes.Buffer) {
	if buf.Cap() > maxPooledBuffer {
		return
	}
	buf.Reset()
	bufferPool.mu.Lock()
	if len(bufferPool.free) < maxPooledBuffers && bufferPool.retained+buf.Cap() <= maxRetainedBytes {
		bufferPool.free = append(bufferPool.free, buf)
		bufferPool.retained += buf.Cap()
	}
	bufferPool.mu.Unlock()
}

func (c *Conn) dispatch(buf *bytes.Buffer) error {
	select {
	case c.writeCh <- buf:
		return nil
	case <-c.done:
		releaseBuffer(buf)
		return ErrClosed
	}
}

func paramValue(v any) any {
	if v == nil {
		return nil
	}
	raw, ok := v.(json.RawMessage)
	if !ok {
		return v
	}
	if len(raw) == 0 {
		return nil
	}
	return raw
}

func (c *Conn) report(err error) {
	c.mu.Lock()
	fn := c.onError
	c.mu.Unlock()
	if fn != nil {
		fn(err)
	}
}

func (c *Conn) writeLoop() {
	for {
		select {
		case <-c.done:
			return
		case buf := <-c.writeCh:
			_, err := c.w.Write(buf.Bytes())
			releaseBuffer(buf)
			if err != nil {
				c.report(err)
				if closeErr := errs.IgnoreClosed(c.Close()); closeErr != nil {
					c.report(closeErr)
				}
				return
			}
		}
	}
}

func (c *Conn) readLoop() {
	defer func() {
		if err := errs.IgnoreClosed(c.Close()); err != nil {
			c.report(err)
		}
	}()
	reader := bufio.NewReader(c.r)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			line = bytes.TrimSpace(line)
			if len(line) > 0 {
				c.handleLine(line)
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrClosedPipe) && !errors.Is(err, context.Canceled) {
				c.report(err)
			}
			return
		}
	}
}

func (c *Conn) handleLine(line []byte) {
	var env inbound
	if err := json.Unmarshal(line, &env); err != nil {
		c.report(err)
		return
	}
	if env.Method != "" {
		if env.ID != nil {
			id := json.RawMessage(*env.ID)
			method := string(env.Method)
			params := json.RawMessage(env.Params)
			c.wg.Go(func() {
				defer errs.Recover(func(err error) { c.report(err) })
				c.serveRequest(id, method, params)
			})
			return
		}
		c.mu.Lock()
		h := c.notifies
		c.mu.Unlock()
		if h != nil {
			params := json.RawMessage(env.Params)
			done := borrowcheck.Guard("notification params", params)
			h(c.ctx, string(env.Method), params)
			done()
		}
		return
	}
	if env.ID == nil {
		c.report(errors.New("acp: response without id"))
		return
	}
	id, err := parseID(*env.ID)
	if err != nil {
		c.report(err)
		return
	}
	c.mu.Lock()
	ch := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if ch == nil {
		return
	}
	if env.Error != nil {
		select {
		case ch <- callResult{err: env.Error}:
		case <-c.done:
		}
		return
	}
	select {
	case ch <- callResult{result: json.RawMessage(env.Result)}:
	case <-c.done:
	}
}

func parseID(data []byte) (int64, error) {
	if len(data) == 0 {
		return 0, errors.New("acp: empty id")
	}
	negative := data[0] == '-'
	digits := data
	if negative {
		digits = data[1:]
	}
	if len(digits) == 0 {
		return 0, fmt.Errorf("acp: invalid id %q", data)
	}
	var magnitude int64
	for _, digit := range digits {
		if digit < '0' || digit > '9' {
			return 0, fmt.Errorf("acp: invalid id %q", data)
		}
		value := int64(digit - '0')
		if magnitude > (math.MaxInt64-value)/10 {
			return 0, fmt.Errorf("acp: id out of range %q", data)
		}
		magnitude = magnitude*10 + value
	}
	if negative {
		return -magnitude, nil
	}
	return magnitude, nil
}

func (c *Conn) serveRequest(id json.RawMessage, method string, params json.RawMessage) {
	done := borrowcheck.Guard("request params", params)
	defer done()
	c.mu.Lock()
	h := c.requests
	c.mu.Unlock()
	var result any = struct{}{}
	var rpcErr *RPCError
	if h == nil {
		rpcErr = errorf(CodeMethodNotFound, "method not found: %s", method)
	} else {
		result, rpcErr = h(c.ctx, method, params)
	}
	resp := outbound{JSONRPC: "2.0", ID: id}
	switch {
	case rpcErr != nil:
		resp.Error = rpcErr
	case result == nil:
		resp.Result = json.RawMessage("null")
	default:
		resp.Result = result
	}
	buf, err := encodeEnvelope(resp)
	if err != nil {
		encodeErr := err
		buf, err = encodeEnvelope(outbound{JSONRPC: "2.0", ID: id, Error: errorf(CodeInternalError, "%s", encodeErr.Error())})
		if err != nil {
			c.report(err)
			return
		}
	}
	if err := c.dispatch(buf); err != nil {
		c.report(err)
	}
}
