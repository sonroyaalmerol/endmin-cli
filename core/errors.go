package core

import "errors"

var (
	ErrNotFound         = errors.New("core: not found")
	ErrClosed           = errors.New("core: closed")
	ErrNilContext       = errors.New("core: nil context")
	ErrInvalidOption    = errors.New("core: invalid option")
	ErrInvalidExtension = errors.New("core: invalid extension")
	ErrDriverCommand    = errors.New("core: the driver command is empty")
	ErrNoPrimaryModel   = errors.New("core: the api driver has no primary model")
	ErrAntigravityOff   = errors.New("core: antigravity is disabled; use the api or acp driver")
)
