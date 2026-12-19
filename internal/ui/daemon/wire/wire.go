// Package wire is the protocol between the daemon and its frontends: CBOR
// frames over any stream, a unix socket on this machine or a network
// connection from the other side of the world.
//
// There is little to it, as all that a frontend shows and does is decided in
// the daemon (see package view). A frontend opens a screen, gets the patches
// that make it and then every change, unasked, and sends back what the user
// did. It never waits for an answer: what the user did shows as the next
// patches. When the link drops it opens the same screen again, naming the
// last patch it has, and gets what it missed; events it does not know to have
// arrived it sends again, numbered, so that none is taken twice.
//
// That is all a new kind of frontend has to speak: hello, screen.open,
// screen.event, and the screen push.
package wire

import (
	"errors"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

// Version changes when a daemon and a frontend of different versions would
// misunderstand each other. Components that are new do not change it: a
// frontend shows one it does not know as the text in it.
const Version = 2

// Frame is one line in either direction. A request has Method and, unless
// nobody waits for the answer, ID; its response repeats the ID with Result
// or Error. A push has Push and comes unasked.
type Frame struct {
	ID     uint64 `cbor:"1,keyasint,omitempty"`
	Method string `cbor:"2,keyasint,omitempty"`
	Params Raw    `cbor:"3,keyasint,omitempty"`
	Result Raw    `cbor:"4,keyasint,omitempty"`
	Error  *Error `cbor:"5,keyasint,omitempty"`
	Push   string `cbor:"6,keyasint,omitempty"`
	// Key says which run, or which folder, a push is about.
	Key  string `cbor:"7,keyasint,omitempty"`
	Data Raw    `cbor:"8,keyasint,omitempty"`
}

type ValueFrame struct {
	ID     uint64 `cbor:"1,keyasint,omitempty"`
	Method string `cbor:"2,keyasint,omitempty"`
	Params any    `cbor:"3,keyasint,omitempty"`
	Result any    `cbor:"4,keyasint,omitempty"`
	Error  *Error `cbor:"5,keyasint,omitempty"`
	Push   string `cbor:"6,keyasint,omitempty"`
	Key    string `cbor:"7,keyasint,omitempty"`
	Data   any    `cbor:"8,keyasint,omitempty"`
}

// Pushes.
const (
	// PushScreen carries a Changes of the screen in Key.
	PushScreen = "screen"
	// PushRPC carries what the JSON-RPC server writes, as bytes.
	PushRPC = "rpc"
)

// Methods.
const (
	Hello  = "hello"
	Ping   = "ping"
	Cancel = "cancel"
	// Stop ends the daemon, and every run with it. It is the one request a
	// daemon takes before hello, so a frontend of any version can stop it.
	Stop = "stop"

	// ScreenOpen opens a screen, or the one of that name again, and has its
	// patches pushed from then on.
	ScreenOpen = "screen.open"
	// ScreenEvent brings what the user did; its answer says it was taken.
	ScreenEvent = "screen.event"
	// ScreenClose ends a screen that nobody will come back to.
	ScreenClose = "screen.close"

	// RPCOpen starts a JSON-RPC server on this connection, RPCWrite gives it
	// what a program wrote, and RPCClose says that was all.
	RPCOpen  = "rpc.open"
	RPCWrite = "rpc.write"
	RPCClose = "rpc.close"

	// GitSignIn gets git a password, asking the user for it when needed, and
	// GitRefused says that one did not work. Only this machine may ask.
	GitSignIn  = "git.sign_in"
	GitRefused = "git.refused"
)

// Port is where a daemon answers on its tailnet.
const Port = 7879

type HelloParams struct {
	Version int    `json:"version"`
	Client  string `json:"client,omitempty"`
	// SSH is SSH_CONNECTION of the frontend, when it runs in an ssh session.
	SSH string `json:"ssh,omitempty"`
}

type HelloResult struct {
	Version int `json:"version"`
	// Build is the release of the daemon.
	Build    string `json:"build"`
	AgentDir string `json:"agentDir"`
	// Home is the user's home folder on the daemon's machine.
	Home string `json:"home"`
	// Local says the daemon is on the frontend's machine.
	Local bool `json:"local"`
	// Runs is how many runs are going on, and Web where the web UI is.
	Runs int    `json:"runs"`
	Web  string `json:"web,omitempty"`
	// Tailnet is where the daemon is on the tailnet; nil when it is not to be.
	Tailnet *Tailnet `json:"tailnet,omitempty"`
}

// Tailnet is the daemon's place on the tailnet.
type Tailnet struct {
	Up   bool   `json:"up"`
	Name string `json:"name,omitempty"`
	URL  string `json:"url,omitempty"`
	// LoginURL is where to let the daemon into the tailnet, while it is not.
	LoginURL string `json:"loginUrl,omitempty"`
}

type CancelParams struct {
	ID uint64 `json:"id"`
}

// OpenParams opens a screen. Since is the last patch the frontend has of it;
// zero is none.
type OpenParams struct {
	view.Begin
	Since uint64 `json:"since,omitempty"`
}

// Changes are the patches up to number Seq.
type Changes struct {
	Seq     uint64       `json:"seq"`
	Patches []view.Patch `json:"patches"`
	// Run is the run on the screen, to name when opening it again.
	Run string `json:"run,omitempty"`
}

// EventParams is what the user did on a screen, numbered from one.
type EventParams struct {
	Screen string     `json:"screen"`
	N      uint64     `json:"n"`
	Event  view.Event `json:"event"`
}

type ScreenParams struct {
	Screen string `json:"screen"`
}

type RPCParams struct {
	Model string `json:"model,omitempty"`
	Data  []byte `json:"data,omitempty"`
}

// GitCredential is a sign-in to a Git server.
type GitCredential struct {
	Host       string `json:"host"`
	Repository string `json:"repository,omitempty"`
	User       string `json:"user,omitempty"`
	Password   string `json:"password,omitempty"`
}

// Error is a failed request. Code names the errors a frontend tells apart.
type Error struct {
	Code    string `json:"code,omitempty"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Message }

// Unwrap lets errors.Is find the error Code stands for.
func (e *Error) Unwrap() error { return codes[e.Code] }

var (
	// ErrCanceled answers a request the frontend took back.
	ErrCanceled = errors.New("canceled")
	// ErrDisconnected answers a request the link dropped before its answer.
	ErrDisconnected = errors.New("the link to the daemon dropped")
	// ErrVersion answers a hello from a frontend of another version.
	ErrVersion = errors.New("the daemon speaks another version of the protocol")
)

var codes = map[string]error{
	"canceled":     ErrCanceled,
	"disconnected": ErrDisconnected,
	"version":      ErrVersion,
}

// Fail turns err into an Error that keeps what the frontend tells apart.
func Fail(err error) *Error {
	out := &Error{Message: err.Error()}
	for code, known := range codes {
		if errors.Is(err, known) {
			out.Code = code
			break
		}
	}
	return out
}
