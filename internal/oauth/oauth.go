// Package oauth holds what a browser sign-in leaves behind, shared by the
// providers that keep one.
package oauth

import (
	"errors"
	"time"
)

// ErrEnded says a sign-in can no longer be renewed.
var ErrEnded = errors.New("oauth: the sign-in has ended")

// Grant is a sign-in in the browser.
type Grant struct {
	Client  string    `json:"client"`
	Access  string    `json:"access"`
	Refresh string    `json:"refresh"`
	Expires time.Time `json:"expires"`
}
