package core

import "errors"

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
