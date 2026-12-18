// Package remotetest fakes targets and a vault for tests of code that runs
// commands through a remote.Executor.
package remotetest

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"regexp"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/secrets"
)

// LinuxFacts are the facts of an Ubuntu host with passwordless sudo.
const LinuxFacts = "os=linux\narch=x86_64\nuser=deploy\nrelease=Ubuntu 24.04 LTS\nsudo=passwordless\ntools=systemctl journalctl docker kubectl curl \n"

// Call is one process the executor started.
type Call struct {
	Name  string
	Args  []string
	Env   []string
	Stdin string
}

// Script is the text the interpreter ran, decoded for PowerShell.
func (c Call) Script() string {
	encoded := regexp.MustCompile(`FromBase64String\('([^']+)'\)`).FindStringSubmatch(c.Stdin)
	if encoded == nil {
		return c.Stdin
	}
	script, err := base64.StdEncoding.DecodeString(encoded[1])
	if err != nil {
		return c.Stdin
	}
	return string(script)
}

func (c Call) isProbe() bool {
	return len(c.Args) > 0 && strings.HasPrefix(c.Args[len(c.Args)-1], "echo endmin-probe:")
}
func (c Call) isFacts() bool { return strings.Contains(c.Script(), "tools=") }

// Host is a fake target, local or reached over ssh: it answers the shell
// probe and the facts script, and every other command with Respond.
type Host struct {
	// Facts are what the facts script prints; LinuxFacts by default.
	Facts string
	// Respond answers a command, given the script that runs it.
	Respond func(script string) command.Result

	mu    sync.Mutex
	calls []Call
}

// Run implements command.Runner.
func (h *Host) Run(_ context.Context, name string, args []string, opts command.RunOpts, _ func(string)) (command.Result, error) {
	var stdin []byte
	if opts.Stdin != nil {
		read, err := io.ReadAll(opts.Stdin)
		if err != nil {
			return command.Result{}, err
		}
		stdin = read
	}
	call := Call{Name: name, Args: args, Env: opts.Env, Stdin: string(stdin)}
	h.mu.Lock()
	h.calls = append(h.calls, call)
	h.mu.Unlock()
	switch {
	case call.isProbe():
		return command.Result{Stdout: "endmin-probe:%OS%:/bin/bash\n"}, nil
	case call.isFacts():
		facts := h.Facts
		if facts == "" {
			facts = LinuxFacts
		}
		return command.Result{Stdout: facts}, nil
	case h.Respond != nil:
		return h.Respond(call.Script()), nil
	}
	return command.Result{}, nil
}

// Commands are the calls that ran a command, not a probe.
func (h *Host) Commands() []Call {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []Call
	for _, c := range h.calls {
		if !c.isProbe() && !c.isFacts() {
			out = append(out, c)
		}
	}
	return out
}

// Ran says whether a command whose script contains text ran.
func (h *Host) Ran(text string) bool {
	for _, c := range h.Commands() {
		if strings.Contains(c.Script(), text) {
			return true
		}
	}
	return false
}

// Vault holds secrets in memory and answers questions from Typed.
type Vault struct {
	mu     sync.Mutex
	values map[string]string
	Typed  map[string]string
	Asked  []string
}

// NewVault holds values.
func NewVault(values map[string]string) *Vault {
	if values == nil {
		values = map[string]string{}
	}
	return &Vault{values: values, Typed: map[string]string{}}
}

func (v *Vault) Ask(_ context.Context, name, _ string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if _, ok := v.values[name]; ok {
		return nil
	}
	v.Asked = append(v.Asked, name)
	value, ok := v.Typed[name]
	if !ok {
		return errors.New("not given")
	}
	v.values[name] = value
	return nil
}

func (v *Vault) Value(name string) (string, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	value, ok := v.values[name]
	return value, ok
}

func (v *Vault) Forget(name string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.values, name)
}

func (v *Vault) Redact(text string) string {
	v.mu.Lock()
	defer v.mu.Unlock()
	for name, value := range v.values {
		text = strings.ReplaceAll(text, value, secrets.Placeholder(name))
	}
	return text
}

// Executor is an executor over host and vault.
func Executor(host *Host, vault *Vault) *remote.Executor {
	return &remote.Executor{Runner: host, Vault: vault, Askpass: []string{"/usr/bin/endmin-cli"}, LocalOS: "linux"}
}
