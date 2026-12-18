package remote

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Approver asks the user to choose; the host's UI is one.
type Approver interface {
	HasUI() bool
	Select(ctx context.Context, title string, options []string) (string, bool)
}

const (
	trustNewKey     = "Trust this key and connect"
	trustChangedKey = "I expected this: replace the saved key and connect"
	refuseKey       = "Don't connect"

	hostKeyTimeout = 30 * time.Second
)

// HostKeyError says a host was not contacted because its identity is not
// trusted. Nothing was sent to it.
type HostKeyError struct {
	Host        string
	Fingerprint string
	Changed     bool
	Declined    bool
}

func (e HostKeyError) Error() string {
	what := "is not known yet"
	if e.Changed {
		what = "is not the one saved from earlier connections"
	}
	if e.Declined {
		return fmt.Sprintf("remote: the host key of %s %s (%s), and the user chose not to connect. Nothing was run. Stop here and tell them; do not retry or work around it unless they ask", e.Host, what, e.Fingerprint)
	}
	return fmt.Sprintf("remote: the host key of %s %s (%s), and nobody is here to approve it. Nothing was run; the user must connect once with ssh to check it", e.Host, what, e.Fingerprint)
}

// hostKey is one known_hosts line.
type hostKey struct {
	name string // as known_hosts files it, such as web-1 or [web-1]:2222
	kind string
	line string
	sum  string
}

func hostKeyFailed(result Result) bool {
	return result.Code == 255 && strings.Contains(result.Stderr, "Host key verification failed")
}

// approveHostKey handles a host ssh does not trust: it reads the key the
// host presents, shows its fingerprint next to the saved one, and saves that
// exact key when the user approves. ssh then checks the host against it, so a
// host that presents yet another key is still refused.
func (e *Executor) approveHostKey(ctx context.Context, target Target, result Result) error {
	presented, err := e.presentedKeys(ctx, target)
	if err != nil {
		return err
	}
	file := e.knownHostsFile(ctx, target)
	saved := e.savedKeys(ctx, file, presented[0].name)
	failure := HostKeyError{Host: target.Host, Fingerprint: presented[0].describe(),
		Changed: len(saved) > 0 || strings.Contains(result.Stderr, "IDENTIFICATION HAS CHANGED")}
	if e.Approver == nil || !e.Approver.HasUI() {
		return failure
	}
	question, options, yes := hostKeyQuestion(target, presented[0], saved, failure.Changed)
	level := risk.Medium
	if failure.Changed {
		level = risk.Extreme
	}
	if choice, ok := e.Approver.Select(risk.With(ctx, level), question, options); !ok || choice != yes {
		failure.Declined = true
		return failure
	}
	if failure.Changed {
		removed, err := e.send(ctx, "ssh-keygen", []string{"-R", presented[0].name, "-f", file}, nil, "", hostKeyTimeout)
		if err == nil && !removed.OK() {
			err = errors.New(firstLine(removed.Stderr))
		}
		if err != nil {
			return fmt.Errorf("remote: remove the old host key of %s from %s: %w", target, file, err)
		}
	}
	return appendHostKeys(file, presented)
}

func hostKeyQuestion(target Target, now hostKey, saved []hostKey, changed bool) (question string, options []string, yes string) {
	if !changed {
		return fmt.Sprintf("First connection to %s. Is this its key?\n\n   %s", target, now.describe()),
			[]string{trustNewKey, refuseKey}, trustNewKey
	}
	old := "not readable"
	for _, key := range saved {
		old = key.describe()
		if key.kind == now.kind {
			break
		}
	}
	return fmt.Sprintf("The identity of %s has changed since the last connection.\n\n   saved: %s\n   now:   %s\n\n"+
			"This is normal if the host was reinstalled or restored. If not, someone may be intercepting the connection: "+
			"check the fingerprint on the host's own console first, with ssh-keygen -lf on its ssh_host key.",
			target, old, now.describe()),
		// Refusing comes first: an answer given without reading must be the safe one.
		[]string{refuseKey, trustChangedKey}, trustChangedKey
}

// presentedKeys connects just far enough to learn the key the host presents,
// through the same ssh configuration as a real connection. It offers no
// credentials and saves the key in a scratch file only.
func (e *Executor) presentedKeys(ctx context.Context, target Target) (keys []hostKey, err error) {
	dir, err := os.MkdirTemp("", "endmin-hostkey-")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	file := filepath.Join(dir, "known_hosts")
	args := []string{"-T"}
	for _, option := range []string{
		"BatchMode=yes", "StrictHostKeyChecking=accept-new", "UserKnownHostsFile=" + file, "GlobalKnownHostsFile=" + os.DevNull,
		"HashKnownHosts=no", "UpdateHostKeys=no", "PreferredAuthentications=none", "ControlMaster=no", "ControlPath=none", "ConnectTimeout=10",
	} {
		args = append(args, "-o", option)
	}
	result, err := e.send(ctx, "ssh", append(args, "--", target.Host, "exit"), nil, "", hostKeyTimeout)
	if err != nil {
		return nil, err
	}
	data, readErr := os.ReadFile(file)
	keys = parseHostKeys(string(data))
	if readErr != nil || len(keys) == 0 {
		return nil, fmt.Errorf("remote: could not read the host key of %s: %s", target, lastLine(result.Stderr))
	}
	return keys, nil
}

// knownHostsFile is where ssh saves the keys of target.
func (e *Executor) knownHostsFile(ctx context.Context, target Target) string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	file := filepath.Join(home, ".ssh", "known_hosts")
	config, err := e.send(ctx, "ssh", []string{"-G", "--", target.Host}, nil, "", hostKeyTimeout)
	if err != nil || !config.OK() {
		return file
	}
	for line := range strings.SplitSeq(config.Stdout, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 1 && strings.EqualFold(fields[0], "userknownhostsfile") {
			if rest, ok := strings.CutPrefix(fields[1], "~/"); ok {
				return filepath.Join(home, rest)
			}
			return fields[1]
		}
	}
	return file
}

func (e *Executor) savedKeys(ctx context.Context, file, name string) []hostKey {
	found, err := e.send(ctx, "ssh-keygen", []string{"-F", name, "-f", file}, nil, "", hostKeyTimeout)
	if err != nil {
		return nil
	}
	return parseHostKeys(found.Stdout)
}

func parseHostKeys(text string) []hostKey {
	var keys []hostKey
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		fields := strings.Fields(line)
		if len(fields) < 3 || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "@") {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(fields[2])
		if err != nil {
			continue
		}
		sum := sha256.Sum256(raw)
		name, _, _ := strings.Cut(fields[0], ",")
		keys = append(keys, hostKey{name: name, kind: fields[1], line: line, sum: "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])})
	}
	return keys
}

// describe is the key the way ssh prints it: ED25519 SHA256:….
func (k hostKey) describe() string {
	kind := strings.ToUpper(strings.TrimPrefix(k.kind, "ssh-"))
	if strings.HasPrefix(k.kind, "ecdsa-") {
		kind = "ECDSA"
	}
	return kind + " " + k.sum
}

func appendHostKeys(path string, keys []hostKey) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	current, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var add string
	if len(current) > 0 && !strings.HasSuffix(string(current), "\n") {
		add = "\n"
	}
	for _, key := range keys {
		add += key.line + "\n"
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := file.WriteString(add)
	return errors.Join(writeErr, file.Close())
}

func lastLine(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if line := strings.TrimSpace(lines[len(lines)-1]); line != "" {
		return line
	}
	return "no output"
}
