package rpc

import "errors"

var (
	ErrNoCore       = errors.New("rpc: core is required")
	ErrNilContext   = errors.New("rpc: nil context")
	ErrNoRunID      = errors.New("runId is required")
	ErrNoRequestID  = errors.New("requestId is required")
	ErrNoUIID       = errors.New("id is required")
	ErrEmptyTask    = errors.New("the task must not be empty")
	ErrEmptyMessage = errors.New("the message must not be empty")
	ErrRawPrompt    = errors.New("raw prompts are not supported; the workflow engine owns prompt text")
	ErrNoSettings   = errors.New("settings unavailable")
	ErrNoKey        = errors.New("key is required")
	ErrNoSecretName = errors.New("secret name is required")
)
