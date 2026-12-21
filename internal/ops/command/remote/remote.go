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
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
	"github.com/sonroyaalmerol/endmin-cli/internal/secrets"
)

const (
	// Local is the target name of this machine.
	Local = "local"

	// DefaultTimeout bounds a command unless the caller sets another.
	DefaultTimeout = 60 * time.Second
	// MaxTimeout bounds what a caller may ask for.
	MaxTimeout = 30 * time.Minute

	maxOutputBytes  = 4 << 20
	passwordTries   = 3
	secretHashBytes = 4
)

var (
	ErrTarget        = errors.New("remote: a target is \"local\" or an ssh host such as web-1 or deploy@10.0.0.5")
	ErrSingleQuoted  = errors.New("remote: a {{secret:NAME}} placeholder inside single quotes would not expand; put it outside quotes or in double quotes")
	targetPattern    = regexp.MustCompile(`^([A-Za-z0-9._-]+@)?[A-Za-z0-9._:-]+$`)
	placeholderRegex = regexp.MustCompile(`\{\{secret:([A-Za-z][A-Za-z0-9_]{0,79})\}\}`)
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
	LocalDir string
	Runner   command.Runner
	Vault    secrets.Vault
	// ToModel is what output passes before a tool shortens it. It passes again
	// on its way out of the host, but by then a string may have been cut.
	ToModel *modelio.Gate
	// Askpass is the program ssh runs to read a password; see RunAskpass.
	Askpass []string
	// Approver decides whether to trust a host key ssh does not; without one
	// such a host is refused.
	Approver Approver
	// ControlDir keeps the shared ssh connections; empty disables sharing.
	ControlDir string
	// LocalOS is the system of this machine; empty for what it is.
	LocalOS string

	mu      sync.Mutex
	targets map[string]*targetState
}

// targetState is what the executor learned about one target.
type targetState struct {
	mu          sync.Mutex // held while the target is probed
	profile     *Profile
	sshPassword bool // ssh refused keys and the vault holds a password
	sshMu       sync.Mutex
	sudoMu      sync.Mutex  // held while the sudo password is settled
	sudoChecked atomic.Bool // sudo accepted the password in the vault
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
	asked := command
	command, bound, err := e.bindSecrets(profile.Dialect, command)
	if err != nil {
		return Result{}, err
	}
	prelude, err := e.sudoPrelude(ctx, target, profile, command)
	if err != nil {
		return Result{}, err
	}
	result, err := e.runScript(ctx, target, profile.Dialect, profile.Dialect.script(bound, prelude, command), timeout)
	// Screened before a tool shortens it: a secret cut in half would no longer
	// be recognised.
	source := "output on " + target.String() + " of " + shorten(asked)
	result.Stdout = e.ToModel.ToModel(ctx, modelio.Input{Source: source, Text: e.Vault.Redact(result.Stdout)})
	result.Stderr = e.ToModel.ToModel(ctx, modelio.Input{Source: source, Text: e.Vault.Redact(result.Stderr)})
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
		out      base.TextBuffer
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
		password, err := e.sudoPassword(ctx, target, profile)
		if err != nil {
			return "", err
		}
		return sudoFunction(password), nil
	default:
		return `sudo() { command sudo -n "$@"; }`, nil
	}
}

// runScript runs script with the dialect's interpreter on target.
func (e *Executor) runScript(ctx context.Context, target Target, dialect Dialect, script string, timeout time.Duration) (Result, error) {
	interpreter := dialect.interpreter()
	if target.Host == "" {
		return e.sendFrom(ctx, e.LocalDir, interpreter[0], interpreter[1:], nil, script, timeout)
	}
	return e.exchange(ctx, target, strings.Join(interpreter, " "), script, timeout)
}

// exchange runs remoteCommand over ssh and settles what ssh would have asked
// a person at a terminal: whether to trust the host's key, and, when the host
// refuses keys and the agent, the password. Nothing ran on the host until ssh
// has logged in, so trying again is safe.
func (e *Executor) exchange(ctx context.Context, target Target, remoteCommand, stdin string, timeout time.Duration) (Result, error) {
	secret := sshSecret(target)
	priorPassword, hadPrior := e.Vault.Value(secret)
	triedPassword := hadPrior && e.usesPassword(target) && len(e.Askpass) > 0
	attempt := func() (Result, error) {
		program, args, env := e.sshCommand(target, remoteCommand)
		return e.send(ctx, program, args, env, stdin, timeout)
	}
	result, err := attempt()
	if err == nil && hostKeyFailed(result) {
		if err := e.approveHostKey(ctx, target, result); err != nil {
			return result, err
		}
		result, err = attempt()
	}
	if err != nil || !sshAuthFailed(result) || len(e.Askpass) == 0 {
		return result, err
	}
	state := e.state(target)
	state.sshMu.Lock()
	defer state.sshMu.Unlock()
	if password, held := e.Vault.Value(secret); held && e.usesPassword(target) && (!triedPassword || password != priorPassword) {
		if result, err = attempt(); err != nil || !sshAuthFailed(result) {
			return result, err
		}
	}
	purpose := "the ssh password or key passphrase for " + target.Host
	for try := range passwordTries {
		if try > 0 || e.usesPassword(target) {
			e.Vault.Forget(sshSecret(target))
			purpose = "that was not accepted; " + strings.TrimPrefix(purpose, "that was not accepted; ")
		}
		if err := e.Vault.Ask(ctx, sshSecret(target), purpose); err != nil {
			return result, fmt.Errorf("remote: %s refused the keys ssh offered, and no password was given (%w). Nothing was run; tell the user instead of retrying", target, err)
		}
		e.setPassword(target, true)
		if result, err = attempt(); err != nil || !sshAuthFailed(result) {
			return result, err
		}
	}
	e.Vault.Forget(sshSecret(target))
	e.setPassword(target, false)
	return result, fmt.Errorf("remote: %s refused the keys ssh offered and %d passwords. Nothing was run; tell the user instead of retrying", target, passwordTries)
}

func (e *Executor) setPassword(target Target, uses bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.state0(target).sshPassword = uses
}

// sudoPassword asks for the sudo password on target and checks it before any
// command depends on it: a command that ran halfway before sudo refused could
// not simply be run again.
func (e *Executor) sudoPassword(ctx context.Context, target Target, profile Profile) (string, error) {
	name := sudoSecret(target)
	state := e.state(target)
	state.sudoMu.Lock()
	defer state.sudoMu.Unlock()
	purpose := "the sudo password of " + profile.User + " on " + target.String()
	for try := range passwordTries {
		ask := purpose
		if try > 0 {
			ask = "that was not accepted; " + purpose
		}
		if err := e.Vault.Ask(ctx, name, ask); err != nil {
			return "", err
		}
		value, _ := e.Vault.Value(name)
		if state.sudoChecked.Load() {
			return value, nil
		}
		check := profile.Dialect.script(nil, sudoFunction(value), "sudo -v")
		result, err := e.runScript(ctx, target, profile.Dialect, check, probeTimeout)
		if err != nil {
			return "", err
		}
		if result.OK() {
			state.sudoChecked.Store(true)
			return value, nil
		}
		e.Vault.Forget(name)
	}
	return "", fmt.Errorf("remote: sudo on %s did not accept the password %d times. Nothing was run; tell the user instead of retrying", target, passwordTries)
}

func sudoFunction(password string) string {
	return "ENDMIN_SUDO=" + shellQuote(password) + "\nsudo() { printf '%s\\n' \"$ENDMIN_SUDO\" | command sudo -S -p '' \"$@\"; }"
}

// send starts one process with stdin as its input.
func (e *Executor) send(ctx context.Context, name string, args, env []string, stdin string, timeout time.Duration) (Result, error) {
	return e.sendFrom(ctx, "", name, args, env, stdin, timeout)
}

func (e *Executor) sendFrom(ctx context.Context, dir, name string, args, env []string, stdin string, timeout time.Duration) (Result, error) {
	start := time.Now()
	out, err := e.Runner.Run(ctx, name, args, command.RunOpts{
		Cwd:       dir,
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
	if dir := controlDir(e.ControlDir); dir != "" {
		args = append(args, "-o", "ControlMaster=auto", "-o", "ControlPath="+filepath.Join(dir, "%C"), "-o", "ControlPersist=300")
	}
	var env []string
	password, held := e.Vault.Value(sshSecret(target))
	if held && e.usesPassword(target) && len(e.Askpass) > 0 {
		args = append(args, "-o", "BatchMode=no", "-o", "NumberOfPasswordPrompts=1",
			// The password must never be the answer to a host key question.
			"-o", "StrictHostKeyChecking=yes")
		env = []string{"SSH_ASKPASS=" + e.Askpass[0], "SSH_ASKPASS_REQUIRE=force", "DISPLAY=endmin", AskpassEnv + "=" + password}
	} else {
		args = append(args, "-o", "BatchMode=yes")
	}
	return "ssh", append(args, "--", target.Host, remoteCommand), env
}

// controlDir is the folder for shared ssh connections: dir, the user's
// runtime folder when dir is too deep for a socket path, or none. Sharing
// only saves time, so ssh must never fail over where its socket lives.
func controlDir(dir string) string {
	if dir == "" {
		return ""
	}
	candidates := []string{dir}
	if runtimeDir := os.Getenv("XDG_RUNTIME_DIR"); runtimeDir != "" {
		candidates = append(candidates, filepath.Join(runtimeDir, "endmin-ssh"))
	}
	for _, candidate := range candidates {
		// ssh appends a 40 character hash and, while connecting, a 17
		// character suffix; macOS allows 104 bytes in all.
		if len(candidate)+1+40+17 >= 104 {
			continue
		}
		if err := os.MkdirAll(candidate, 0o700); err == nil {
			return candidate
		}
	}
	return ""
}

// sshAuthFailed says ssh could not log in with what it had.
func sshAuthFailed(result Result) bool {
	return result.Code == 255 && strings.Contains(result.Stderr, "Permission denied")
}

var sudoWord = regexp.MustCompile(`(^|[\s;&|(])sudo(\s|$)`)

func usesSudo(command string) bool {
	script, err := shell.Parse(shell.Sh, command)
	if err != nil {
		return sudoWord.MatchString(command)
	}
	for _, call := range script.Calls {
		if call.Name == "sudo" || call.Elevated {
			return true
		}
	}
	return false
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
	sum := sha256.Sum256([]byte(target.String()))
	return suffix + "_" + hex.EncodeToString(sum[:secretHashBytes])
}

// shellQuote quotes value for POSIX sh.
func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// Quote quotes an argument for POSIX sh while leaving {{secret:NAME}}
// placeholders outside the quotes, so they still bind.
func Quote(value string) string {
	var out base.TextBuffer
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

// shorten is command on one line, cut for a question to the user.
func shorten(command string) string {
	line := base.OneLine(command)
	if runes := []rune(line); len(runes) > 80 {
		return string(runes[:80]) + "…"
	}
	return line
}
