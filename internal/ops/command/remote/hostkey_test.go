package remote_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/execrun"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"

	"golang.org/x/crypto/ssh"
)

// chooser answers each question with the option that starts with pick.
type chooser struct {
	pick      string
	questions []string
	first     []string
}

func (c *chooser) HasUI() bool { return true }

func (c *chooser) Select(_ context.Context, title string, options []string) (string, bool) {
	c.questions = append(c.questions, title)
	c.first = append(c.first, options[0])
	for _, option := range options {
		if strings.HasPrefix(option, c.pick) {
			return option, true
		}
	}
	return "", false
}

// configRunner runs real processes, with ssh reading the test's own config.
type configRunner struct{ config string }

func (r configRunner) Run(ctx context.Context, name string, args []string, opts command.RunOpts, onLine func(string)) (command.Result, error) {
	if name == "ssh" {
		args = append([]string{"-F", r.config}, args...)
	}
	return execrun.Runner{}.Run(ctx, name, args, opts, onLine)
}

type sshServer struct {
	t            *testing.T
	dir          string
	knownHosts   string
	config       string
	clientKey    ssh.PublicKey
	serverConfig atomic.Pointer[ssh.ServerConfig]
	fingerprint  string
	connections  sync.WaitGroup
}

const greeting = "it works"

const greet = "echo '" + greeting + "'"

func startSSHServer(t *testing.T) *sshServer {
	t.Helper()
	for _, program := range []string{"ssh", "ssh-keygen"} {
		if _, err := exec.LookPath(program); err != nil {
			t.Skipf("no %s to test with", program)
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	must.OK(t, err)
	s := &sshServer{t: t, dir: t.TempDir()}
	s.knownHosts, s.config = filepath.Join(s.dir, "known_hosts"), filepath.Join(s.dir, "ssh_config")
	public, private, err := ed25519.GenerateKey(rand.Reader)
	must.OK(t, err)
	if s.clientKey, err = ssh.NewPublicKey(public); err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(private, "")
	must.OK(t, err)
	s.write("client", string(pem.EncodeToMemory(block)))
	s.write("ssh_config", fmt.Sprintf("Host router\n HostName 127.0.0.1\n Port %d\n User endmin\n IdentityFile %s\n IdentitiesOnly yes\n IdentityAgent none\n UserKnownHostsFile %s\n GlobalKnownHostsFile %s\n",
		listener.Addr().(*net.TCPAddr).Port, filepath.Join(s.dir, "client"), s.knownHosts, os.DevNull))
	s.restart()
	s.connections.Go(func() { s.accept(listener) })
	t.Cleanup(func() {
		s.close(listener)
		s.connections.Wait()
	})
	return s
}

func (s *sshServer) write(name, text string) {
	s.t.Helper()
	if err := os.WriteFile(filepath.Join(s.dir, name), []byte(text), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func (s *sshServer) restart() {
	s.t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		s.t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		s.t.Fatal(err)
	}
	config := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		if !bytes.Equal(key.Marshal(), s.clientKey.Marshal()) {
			return nil, errors.New("unknown client key")
		}
		return nil, nil
	}}
	config.AddHostKey(signer)
	s.serverConfig.Store(config)
	s.fingerprint = ssh.FingerprintSHA256(signer.PublicKey())
}

func (s *sshServer) close(c io.Closer) {
	if err := c.Close(); err != nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, io.EOF) {
		s.t.Logf("ssh server: close: %v", err)
	}
}

func (s *sshServer) accept(listener net.Listener) {
	for {
		conn, err := listener.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			s.t.Errorf("ssh server: accept: %v", err)
			return
		}
		s.connections.Go(func() { s.serve(conn) })
	}
}

func (s *sshServer) serve(conn net.Conn) {
	defer s.close(conn)
	stop := context.AfterFunc(s.t.Context(), func() { s.close(conn) })
	defer stop()
	_, channels, requests, err := ssh.NewServerConn(conn, s.serverConfig.Load())
	if err != nil {
		s.t.Logf("ssh server: handshake: %v", err)
		return
	}
	go ssh.DiscardRequests(requests)
	for opened := range channels {
		if opened.ChannelType() != "session" {
			if err := opened.Reject(ssh.UnknownChannelType, "sessions only"); err != nil {
				s.t.Logf("ssh server: reject: %v", err)
			}
			continue
		}
		channel, requests, err := opened.Accept()
		if err != nil {
			s.t.Logf("ssh server: open session: %v", err)
			return
		}
		s.session(channel, requests)
	}
}

func (s *sshServer) session(channel ssh.Channel, requests <-chan *ssh.Request) {
	defer s.close(channel)
	for request := range requests {
		isExec := request.Type == "exec"
		if err := request.Reply(isExec, nil); err != nil {
			s.t.Logf("ssh server: reply: %v", err)
			return
		}
		if !isExec {
			continue
		}
		stdin, err := io.ReadAll(channel)
		if err != nil {
			s.t.Logf("ssh server: read the script: %v", err)
			return
		}
		output := "os=linux\n"
		if strings.Contains(string(stdin), greet) {
			output = greeting + "\n"
		}
		if _, err := io.WriteString(channel, output); err != nil {
			s.t.Logf("ssh server: write: %v", err)
			return
		}
		if _, err := channel.SendRequest("exit-status", false, []byte{0, 0, 0, 0}); err != nil {
			s.t.Logf("ssh server: exit status: %v", err)
		}
		return
	}
}

func (s *sshServer) saved() string {
	s.t.Helper()
	data, err := os.ReadFile(s.knownHosts)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		s.t.Fatal(err)
	}
	return string(data)
}

// run connects as a new session would and runs one command.
func (s *sshServer) run(approver remote.Approver) (remote.Result, error) {
	// A control folder too deep for a socket must not stop ssh.
	deep := filepath.Join(s.dir, strings.Repeat("deep/", 20))
	executor := &remote.Executor{Runner: configRunner{s.config}, Vault: newVault(nil), Approver: approver, ControlDir: deep}
	return executor.Run(s.t.Context(), remote.Target{Host: "router"}, greet, 0)
}

func TestHostKeysAreSettledWithTheUser(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")
	server := startSSHServer(t)
	other := "unrelated.example ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAID+z6tuEMQSWJ7Ha8wVxaBWjniEyV/F9AFkSdYt2B0uK"
	server.write("known_hosts", other) // no newline at the end, as hand-edited files often have

	// Nobody to ask: refused, with the fingerprint, and nothing saved.
	var failure remote.HostKeyError
	if _, err := server.run(nil); !errors.As(err, &failure) || failure.Changed || failure.Fingerprint != "ED25519 "+server.fingerprint {
		t.Fatalf("headless first connection: %v", err)
	}
	// First contact, approved.
	first := &chooser{pick: "Trust this key"}
	result, err := server.run(first)
	if err != nil || strings.TrimSpace(result.Stdout) != greeting {
		t.Fatalf("first connection: %+v, %v", result, err)
	}
	if len(first.questions) != 1 || !strings.Contains(first.questions[0], server.fingerprint) {
		t.Fatalf("questions = %q, want one with %s", first.questions, server.fingerprint)
	}
	// Known now: no question.
	again := &chooser{}
	if _, err := server.run(again); err != nil || len(again.questions) != 0 {
		t.Fatalf("second connection asked %q, err %v", again.questions, err)
	}

	// The host is reinstalled.
	old := server.fingerprint
	server.restart()
	before := server.saved()
	declined := &chooser{pick: "Don't connect"}
	if _, err := server.run(declined); !errors.As(err, &failure) || !failure.Changed || !failure.Declined {
		t.Fatalf("declined key: %v", err)
	}
	if server.saved() != before {
		t.Fatal("declining changed known_hosts")
	}
	question := declined.questions[0]
	if !strings.Contains(question, "saved: ED25519 "+old) || !strings.Contains(question, "now:   ED25519 "+server.fingerprint) || declined.first[0] != "Don't connect" {
		t.Fatalf("question does not compare the keys, or does not offer refusing first:\n%s\n%q", question, declined.first)
	}
	result, err = server.run(&chooser{pick: "I expected this"})
	if err != nil || strings.TrimSpace(result.Stdout) != greeting {
		t.Fatalf("approved new key: %+v, %v", result, err)
	}
	if saved := server.saved(); strings.Count(saved, "ssh-ed25519") != 2 || !strings.Contains(saved, other+"\n") {
		t.Fatalf("known_hosts should hold the other host and the new key only:\n%s", saved)
	}
}

func TestAWrongPasswordIsAskedForAgain(t *testing.T) {
	h := linuxHost()
	h.refuse, h.password = 1, "right-pass"
	vault := &retypingVault{fakeVault: newVault(nil), answers: []string{"wrong-pass", "right-pass"}}
	executor := &remote.Executor{Runner: h, Vault: vault, Askpass: []string{"/usr/bin/endmin", "askpass"}}
	if _, err := executor.Run(t.Context(), web1(t), "uptime", 0); err != nil {
		t.Fatal(err)
	}
	if len(vault.purposes) != 2 || !strings.HasPrefix(vault.purposes[1], "that was not accepted") {
		t.Fatalf("asked %q", vault.purposes)
	}

	h = linuxHost()
	h.refuse, h.password = 1, "right-pass"
	vault = &retypingVault{fakeVault: newVault(nil), answers: []string{"bad-1", "bad-2", "bad-3", "right-pass"}}
	executor = &remote.Executor{Runner: h, Vault: vault, Askpass: []string{"/usr/bin/endmin", "askpass"}}
	if _, err := executor.Run(t.Context(), web1(t), "uptime", 0); err == nil || len(vault.purposes) != 3 || len(vault.values) != 0 {
		t.Fatalf("after three wrong passwords: err %v, asked %d, kept %v", err, len(vault.purposes), vault.values)
	}
	if _, err := executor.Run(t.Context(), web1(t), "uptime", 0); err != nil {
		t.Fatalf("a later try must ask afresh: %v", err)
	}
}

// retypingVault gives a new answer each time it has to ask.
type retypingVault struct {
	*fakeVault
	answers  []string
	purposes []string
}

func (v *retypingVault) Ask(_ context.Context, name, purpose string) error {
	if _, ok := v.values[name]; ok {
		return nil
	}
	if len(v.answers) == 0 {
		return errors.New("not given")
	}
	v.purposes = append(v.purposes, purpose)
	v.values[name], v.answers = v.answers[0], v.answers[1:]
	return nil
}

func TestAWrongSudoPasswordNeverReachesTheCommand(t *testing.T) {
	h := linuxHost()
	h.facts = strings.Replace(linuxFacts, "sudo=passwordless", "sudo=password", 1)
	h.command = command.Result{Code: 1, Stderr: "sudo: 1 incorrect password attempt"}
	vault := &retypingVault{fakeVault: newVault(nil), answers: []string{"bad-1", "bad-2", "bad-3"}}
	executor := &remote.Executor{Runner: h, Vault: vault}
	if _, err := executor.Run(t.Context(), web1(t), "touch /tmp/x && sudo systemctl restart nginx", 0); err == nil {
		t.Fatal("a command ran with a sudo password that was refused")
	}
	if len(vault.purposes) != 3 || len(vault.values) != 0 {
		t.Fatalf("asked %q and kept %v, want three questions and nothing kept", vault.purposes, vault.values)
	}
	for _, c := range h.commands() {
		if strings.Contains(c.stdin, "touch /tmp/x") {
			t.Fatal("the command ran before the sudo password was checked")
		}
	}
}
