// Package auth holds what the provider sign-ins share: the grant a browser
// sign-in leaves behind, and the redirect that catches the browser on the
// machine it is on. The providers sign in under internal/auth/anthropic,
// internal/auth/github and internal/auth/cloudflare.
//
// Nothing under internal/auth may import internal/auth/github: auth/github
// imports settings, which imports this package and the other two providers.
package auth

import (
	"errors"
	"time"
)

// ErrEnded says a sign-in can no longer be renewed.
var ErrEnded = errors.New("auth: the sign-in has ended")

// Grant is a sign-in in the browser.
type Grant struct {
	Client  string    `json:"client"`
	Access  string    `json:"access"`
	Refresh string    `json:"refresh"`
	Expires time.Time `json:"expires"`
}
