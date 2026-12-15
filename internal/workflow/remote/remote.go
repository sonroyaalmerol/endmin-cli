// Package remote runs shell commands on a target: this machine or a host
// reached over ssh.
//
// Every command is sent as a script on the standard input of sh -s, locally
// or through ssh, so nothing sensitive appears in a process's arguments.
// Commands may name secrets as {{secret:NAME}}; the script binds their values
// from the session's vault into shell variables, and the result has them
// replaced by their placeholders again. Authentication is the executor's
// job, not the model's: ssh tries keys and the agent first and asks the user
// for a password only when the host refuses them, and sudo is checked once
// per target and, when it needs a password, asked for once and fed to sudo
// -S. A shared ssh connection per host means the user types each password at
// most once a session.
package remote

import (
	"context"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/toolkit"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

const (
	// Local is the target name of this machine.
	Local = "local"

	// DefaultTimeout bounds a command unless the caller sets another.
	DefaultTimeout = 60 * time.Second
	// MaxTimeout bounds what a caller may ask for.
	MaxTimeout = 30 * time.Minute

	maxOutputBytes = 4 << 20
)

var (
	ErrTarget        = errors.New("remote: a target is \"local\" or an ssh host such as web-1 or deploy@10.0.0.5")
	ErrSingleQuoted  = errors.New("remote: a {{secret:NAME}} placeholder inside single quotes would not expand; put it outside quotes or in double quotes")
	targetPattern    = regexp.MustCompile(`^([A-Za-z0-9._-]+@)?[A-Za-z0-9._:-]+$`)
	placeholderRegex = regexp.MustCompile(`\{\{secret:([A-Za-z][A-Za-z0-9_]{0,63})\}\}`)
)

// MissingSecretError says a command names a secret the session does not
// hold yet.
type MissingSecretError struct{ Name string }

func (e MissingSecretError) Error() string {
	return fmt.Sprintf("remote: the secret %q is not set; call secret_request with that name first", e.Name)
}

// Target is where a command runs.
type Target struct {
	// Host is the ssh destination, or empty for this machine.
	Host string
}

// ParseTarget reads "local" or an ssh destination.
func ParseTarget(value string) (Target, error) {
	value = strings.TrimSpace(value)
	if value == "" || value == Local {
		return Target{}, nil
	}
	if !targetPattern.MatchString(value) || strings.HasPrefix(value, "-") {
		return Target{}, ErrTarget
	}
	return Target{Host: value}, nil
}

func (t Target) String() string {
	if t.Host == "" {
		return Local
	}
	return t.Host
}

// Result is how a command ended, with secret values already redacted.
type Result struct {
	Stdout   string
	Stderr   string
	Code     int
	TimedOut bool
	Duration time.Duration
}

// OK says the command exited 0 in time.
func (r Result) OK() bool { return r.Code == 0 && !r.TimedOut }

// Executor runs commands on targets for one session.
type Executor struct {
	Runner adapter.Runner
	Vault  adapter.Vault
	// Askpass is the program ssh runs to read a password; see RunAskpass.
	Askpass []string
	// ControlDir keeps the shared ssh connections; empty disables sharing.
	ControlDir string

	mu      sync.Mutex
	targets map[string]*targetState
}

// targetState is what the executor learned about one target.
type targetState struct {
	mu          sync.Mutex // held while the target is probed
	profile     *Profile
	sshPassword bool // ssh refused keys and the vault holds a password
}

// Run runs command on target in the target's dialect, POSIX sh or
// PowerShell, as its profile reports.
func (e *Executor) Run(ctx context.Context, target Target, command string, timeout time.Duration) (Result, error) {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	timeout = min(timeout, MaxTimeout)
	profile, err := e.Profile(ctx, target)
	if err != nil {
		return Result{}, err
	}
	command, bound, err := e.bindSecrets(profile.Dialect, command)
	if err != nil {
		return Result{}, err
	}
	prelude, err := e.sudoPrelude(ctx, target, profile, command)
	if err != nil {
		return Result{}, err
	}
	result, err := e.runScript(ctx, target, profile.Dialect, profile.Dialect.script(bound, prelude, command), timeout)
	result.Stdout = e.Vault.Redact(result.Stdout)
	result.Stderr = e.Vault.Redact(result.Stderr)
	return result, err
}

func (e *Executor) state(target Target) *targetState {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.state0(target)
}

func (e *Executor) usesPassword(target Target) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.state0(target).sshPassword
}

// state0 is state for callers that hold e.mu.
func (e *Executor) state0(target Target) *targetState {
	if e.targets == nil {
		e.targets = map[string]*targetState{}
	}
	state, ok := e.targets[target.String()]
	if !ok {
		state = &targetState{}
		e.targets[target.String()] = state
	}
	return state
}

// binding is one variable the script sets from a secret.
type binding struct {
	variable string
	value    string
}

// bindSecrets replaces each placeholder with a quoted variable and returns
// the values to set, in order of first use.
func (e *Executor) bindSecrets(dialect Dialect, command string) (string, []binding, error) {
	matches := placeholderRegex.FindAllStringSubmatchIndex(command, -1)
	if len(matches) == 0 {
		return command, nil, nil
	}
	var (
		out      toolkit.Buffer
		bindings []binding
		seen     = map[string]string{}
		last     int
	)
	for _, m := range matches {
		single, double := quoteState(command, m[0], dialect.escapeRune())
		if single && !double {
			return "", nil, ErrSingleQuoted
		}
		name := command[m[2]:m[3]]
		variable, ok := seen[name]
		if !ok {
			value, held := e.Vault.Value(name)
			if !held {
				return "", nil, MissingSecretError{Name: name}
			}
			variable = fmt.Sprintf("ENDMIN_SECRET_%d", len(bindings))
			seen[name] = variable
			bindings = append(bindings, binding{variable: variable, value: value})
		}
		out.Add(command[last:m[0]])
		if double {
			out.Add("${" + variable + "}")
		} else {
			out.Add(`"${` + variable + `}"`)
		}
		last = m[1]
	}
	out.Add(command[last:])
	return out.String(), bindings, nil
}

// sudoPrelude defines sudo for commands that use it, from what the profile
// found: a no-op for root, sudo -n when no password is needed, and sudo -S
// fed the user's password, asked for once, when one is.
func (e *Executor) sudoPrelude(ctx context.Context, target Target, profile Profile, command string) (string, error) {
	if !usesSudo(command) {
		return "", nil
	}
	if profile.Dialect == PowerShell {
		return "", fmt.Errorf("remote: %s is Windows, which has no sudo; connect as a user with the rights the command needs", target)
	}
	switch profile.Sudo {
	case SudoRoot:
		return `sudo() { "$@"; }`, nil
	case SudoNone:
		return "", fmt.Errorf("remote: %s has no sudo for %s; connect as a user who has it, or as root", target, profile.User)
	case SudoPassword:
		name := sudoSecret(target)
		if err := e.Vault.Ask(ctx, name, "the sudo password of "+profile.User+" on "+target.String()); err != nil {
			return "", err
		}
		value, _ := e.Vault.Value(name)
		return "ENDMIN_SUDO=" + shellQuote(value) + "\nsudo() { printf '%s\\n' \"$ENDMIN_SUDO\" | command sudo -S -p '' \"$@\"; }", nil
	default:
		return `sudo() { command sudo -n "$@"; }`, nil
	}
}

// runScript runs script with the dialect's interpreter on target.
func (e *Executor) runScript(ctx context.Context, target Target, dialect Dialect, script string, timeout time.Duration) (Result, error) {
	interpreter := dialect.interpreter()
	if target.Host == "" {
		return e.send(ctx, interpreter[0], interpreter[1:], nil, script, timeout)
	}
	return e.exchange(ctx, target, strings.Join(interpreter, " "), script, timeout)
}

// exchange runs remoteCommand over ssh, and when the host refuses keys and
// the agent, asks the user for a password once and tries again with it.
func (e *Executor) exchange(ctx context.Context, target Target, remoteCommand, stdin string, timeout time.Duration) (Result, error) {
	name, args, env := e.sshCommand(target, remoteCommand)
	result, err := e.send(ctx, name, args, env, stdin, timeout)
	if err != nil || !sshAuthFailed(result) || e.usesPassword(target) || len(e.Askpass) == 0 {
		return result, err
	}
	if err := e.Vault.Ask(ctx, sshSecret(target), "the ssh password or key passphrase for "+target.Host); err != nil {
		return result, err
	}
	e.mu.Lock()
	e.state0(target).sshPassword = true
	e.mu.Unlock()
	name, args, env = e.sshCommand(target, remoteCommand)
	return e.send(ctx, name, args, env, stdin, timeout)
}

// send starts one process with stdin as its input.
func (e *Executor) send(ctx context.Context, name string, args, env []string, stdin string, timeout time.Duration) (Result, error) {
	start := time.Now()
	out, err := e.Runner.Run(ctx, name, args, adapter.RunOpts{
		Env:       env,
		Stdin:     strings.NewReader(stdin),
		Timeout:   timeout,
		MaxBuffer: maxOutputBytes,
	}, nil)
	result := Result{Stdout: out.Stdout, Stderr: out.Stderr, Code: out.Code, TimedOut: out.Killed, Duration: time.Since(start)}
	// The runner reports exit codes and failed starts in the result; its
	// error is about cleaning up, unless the caller gave up.
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	return result, err
}

// sshCommand is the ssh invocation that runs remoteCommand on target: batch
// mode with keys and the agent, or the askpass helper once the host asked
// for a password.
func (e *Executor) sshCommand(target Target, remoteCommand string) (string, []string, []string) {
	args := []string{"-T", "-o", "ConnectTimeout=10", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=2"}
	if e.ControlDir != "" {
		if err := os.MkdirAll(e.ControlDir, 0o700); err == nil {
			args = append(args, "-o", "ControlMaster=auto", "-o", "ControlPath="+filepath.Join(e.ControlDir, "%C"), "-o", "ControlPersist=300")
		}
	}
	var env []string
	password, held := e.Vault.Value(sshSecret(target))
	if held && e.usesPassword(target) {
		args = append(args, "-o", "BatchMode=no", "-o", "NumberOfPasswordPrompts=1")
		env = []string{"SSH_ASKPASS=" + e.Askpass[0], "SSH_ASKPASS_REQUIRE=force", "DISPLAY=endmin", AskpassEnv + "=" + password}
	} else {
		args = append(args, "-o", "BatchMode=yes")
	}
	return "ssh", append(args, "--", target.Host, remoteCommand), env
}

// sshAuthFailed says ssh could not log in with what it had.
func sshAuthFailed(result Result) bool {
	return result.Code == 255 && strings.Contains(result.Stderr, "Permission denied")
}

var sudoWord = regexp.MustCompile(`(^|[\s;&|(])sudo(\s|$)`)

func usesSudo(command string) bool {
	return sudoWord.MatchString(command)
}

// sshSecret and sudoSecret name the vault entries for a target's passwords.
func sshSecret(target Target) string  { return "ssh_password_" + secretSuffix(target) }
func sudoSecret(target Target) string { return "sudo_password_" + secretSuffix(target) }

var nonName = regexp.MustCompile(`[^A-Za-z0-9_]`)

func secretSuffix(target Target) string {
	suffix := nonName.ReplaceAllString(target.String(), "_")
	if len(suffix) > 40 {
		suffix = suffix[:40]
	}
	return suffix
}

// shellQuote quotes value for POSIX sh.
func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// Quote quotes an argument for POSIX sh while leaving {{secret:NAME}}
// placeholders outside the quotes, so they still bind.
func Quote(value string) string {
	var out toolkit.Buffer
	last := 0
	for _, m := range placeholderRegex.FindAllStringIndex(value, -1) {
		if m[0] > last {
			out.Add(shellQuote(value[last:m[0]]))
		}
		out.Add(value[m[0]:m[1]])
		last = m[1]
	}
	if last < len(value) || last == 0 {
		out.Add(shellQuote(value[last:]))
	}
	return out.String()
}

// quoteState says whether position at in command is inside single or
// double quotes; escape is the dialect's escape character.
func quoteState(command string, at int, escape byte) (single, double bool) {
	for i := 0; i < at; i++ {
		switch command[i] {
		case escape:
			if !single {
				i++
			}
		case '\'':
			if !double {
				single = !single
			}
		case '"':
			if !single {
				double = !double
			}
		}
	}
	return single, double
}

// Placeholder is how a secret named name appears to the model.
func Placeholder(name string) string {
	return "{{secret:" + name + "}}"
}
