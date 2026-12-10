package acp

import (
	"encoding/json"
	"errors"
	"fmt"
)

var (
	ErrClosed       = errors.New("acp: connection closed")
	ErrRelativePath = errors.New("acp: the path must be absolute")
)

const (
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603
	CodeCancelled      = -32800
	CodeAuthRequired   = -32000
	CodeNotFound       = -32002
)

type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	if e == nil {
		return "acp: rpc error"
	}
	if len(e.Data) == 0 {
		return fmt.Sprintf("acp: rpc error %d: %s", e.Code, e.Message)
	}
	return fmt.Sprintf("acp: rpc error %d: %s (%s)", e.Code, e.Message, string(e.Data))
}

func errorf(code int, format string, args ...any) *RPCError {
	return &RPCError{Code: code, Message: fmt.Sprintf(format, args...)}
}
