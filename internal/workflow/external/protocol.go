package external

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/jsonrpc"
)

const (
	maxLineBytes = 16 << 20

	methodDescribe       = "driver/describe"
	methodStart          = "driver/start"
	methodSuspend        = "driver/suspend"
	methodResume         = "driver/resume"
	methodExecute        = "driver/execute"
	methodRunCommand     = "driver/runCommand"
	methodOnToolCall     = "driver/onToolCall"
	methodOnInput        = "driver/onInput"
	methodOnSessionStart = "driver/onSessionStart"
	methodOnAgentSettled = "driver/onAgentSettled"
	methodStop           = "driver/stop"
	methodClose          = "driver/close"
)

var (
	ErrNilContext = errors.New("external driver: nil context")
	errConnClosed = errors.New("external driver: connection closed")
)

// newRPCConn asks a driver over its output and input. ended says why the
// output closed.
func newRPCConn(r io.Reader, w io.Writer, ended func() error) *jsonrpc.Conn {
	return jsonrpc.NewConn(jsonrpc.Lines(r, w, maxLineBytes), jsonrpc.Peer{Ended: func(err error) error {
		if errors.Is(err, io.EOF) {
			return ended()
		}
		return err
	}})
}

func isNullRaw(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}
