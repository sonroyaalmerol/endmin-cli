package worker_test

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker/workertest"
)

const remoteSecret = "s3cret-pass"

type remoteFixture struct {
	runner *workertest.Runner
	deps   worker.RemoteDeps
}

func newRemoteFixture(t *testing.T, targets worker.Targets) *remoteFixture {
	t.Helper()
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	runner := &workertest.Runner{}
	runner.Handler = func(workertest.Call) (worker.Result, error) {
		return workertest.OK("line one\nline two\n"), nil
	}
	return &remoteFixture{
		runner: runner,
		deps: worker.RemoteDeps{
			Targets:    targets,
			Exe:        "/proc/self/exe",
			LookPath:   func(string) (string, error) { return "/usr/bin/ssh", nil },
			SSHVersion: func(context.Context) (int, int, error) { return 9, 9, nil },
			RunSecret:  func(context.Context, []string) (string, error) { return remoteSecret + "\n", nil },
		},
	}
}

func remoteTargets() worker.Targets {
	return worker.Targets{
		SSH: map[string]worker.SSHTarget{
			"plain": {Host: "plain.example.com", User: "deploy", Port: 2222, Description: "Plain host", Sudo: "nopasswd", Persist: "10m"},
			"pw":    {Host: "pw.example.com", PasswordCmd: []string{"/bin/echo", "x"}, Sudo: "password", SudoPasswordCmd: []string{"/bin/echo", "y"}},
			"none":  {Host: "none.example.com", Sudo: "none"},
		},
		Kube: map[string]worker.KubeTarget{
			"cluster": {Context: "prod-ctx", Description: "Cluster"},
		},
	}
}

func hasOption(args []string, option string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-o" && args[i+1] == option {
			return true
		}
	}
	return false
}

func lastSSHCall(t *testing.T, f *remoteFixture) workertest.Call {
	t.Helper()
	call, ok := f.runner.Last()
	if !ok || call.Name != "ssh" {
		t.Fatalf("last call = %+v, ok=%v; want ssh", call, ok)
	}
	return call
}

func TestScoutRemoteTargets(t *testing.T) {
	f := newRemoteFixture(t, remoteTargets())
	got, err := worker.ScoutRemote(context.Background(), f.runner, worker.RemoteParams{Op: "targets"}, f.deps)
	if err != nil {
		t.Fatalf("targets: %v", err)
	}
	for _, want := range []string{
		"ssh plain — Plain host (sudo: nopasswd)",
		"ssh none — (no description) (sudo: none)",
		"ssh pw — (no description) (sudo: password)",
		"kube cluster — Cluster (context: prod-ctx)",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("targets output missing %q:\n%s", want, got)
		}
	}
	if len(f.runner.Calls()) != 0 {
		t.Fatalf("targets ran commands: %+v", f.runner.Calls())
	}
	empty := newRemoteFixture(t, worker.Targets{})
	got, err = worker.ScoutRemote(context.Background(), empty.runner, worker.RemoteParams{Op: "targets"}, empty.deps)
	if err != nil || got != worker.RemoteTargetsEmpty {
		t.Fatalf("empty targets = %q (%v)", got, err)
	}
}

func TestScoutRemoteSSHArgvHardened(t *testing.T) {
	f := newRemoteFixture(t, remoteTargets())
	_, err := worker.ScoutRemote(context.Background(), f.runner, worker.RemoteParams{Target: "plain", Op: "list", Path: "/var/log", Sudo: true}, f.deps)
	if err != nil {
		t.Fatalf("ScoutRemote: %v", err)
	}
	call := lastSSHCall(t, f)
	if call.Args[0] != "-T" {
		t.Fatalf("argv = %q, want -T first", call.Args)
	}
	for _, option := range []string{
		"StrictHostKeyChecking=yes",
		"UpdateHostKeys=no",
		"ForwardAgent=no",
		"ForwardX11=no",
		"ClearAllForwardings=yes",
		"PermitLocalCommand=no",
		"RemoteCommand=none",
		"RequestTTY=no",
		"NumberOfPasswordPrompts=1",
		"ConnectTimeout=10",
		"LogLevel=ERROR",
		"BatchMode=yes",
	} {
		if !hasOption(call.Args, option) {
			t.Fatalf("argv missing -o %s: %q", option, call.Args)
		}
	}
	if hasOption(call.Args, "BatchMode=no") {
		t.Fatalf("argv has BatchMode=no: %q", call.Args)
	}
	if !hasOption(call.Args, "ControlMaster=auto") || !hasOption(call.Args, "ControlPersist=10m") {
		t.Fatalf("argv missing control options: %q", call.Args)
	}
	if !slices.ContainsFunc(call.Args, func(arg string) bool {
		return strings.HasPrefix(arg, "ControlPath=") && strings.Contains(arg, "endmin-ssh")
	}) {
		t.Fatalf("argv missing ControlPath: %q", call.Args)
	}
	dash := slices.Index(call.Args, "--")
	if dash < 0 || dash+2 >= len(call.Args) || call.Args[dash+1] != "plain.example.com" {
		t.Fatalf("argv separator = %q", call.Args)
	}
	if !slices.Contains(call.Args, "-l") || !slices.Contains(call.Args, "-p") || !slices.Contains(call.Args, "2222") {
		t.Fatalf("argv missing user or port: %q", call.Args)
	}
	command := call.Args[len(call.Args)-1]
	if !strings.HasPrefix(command, "sudo -n -- ") {
		t.Fatalf("command = %q, want nopasswd prefix", command)
	}
	if !strings.Contains(command, "'ls' '-la' '--' '/var/log'") {
		t.Fatalf("command = %q", command)
	}
	if call.Opts.Timeout != 60*time.Second || call.Opts.MaxBuffer != 256*1024 {
		t.Fatalf("opts = %+v", call.Opts)
	}
	if len(call.Opts.Env) != 0 || call.Opts.Stdin != nil {
		t.Fatalf("plain opts = %+v", call.Opts)
	}
}

func TestScoutRemotePasswordArgv(t *testing.T) {
	f := newRemoteFixture(t, remoteTargets())
	_, err := worker.ScoutRemote(context.Background(), f.runner, worker.RemoteParams{Target: "pw", Op: "list", Path: "/var/log/it's", Sudo: true}, f.deps)
	if err != nil {
		t.Fatalf("ScoutRemote: %v", err)
	}
	call := lastSSHCall(t, f)
	if !hasOption(call.Args, "BatchMode=no") || hasOption(call.Args, "BatchMode=yes") {
		t.Fatalf("argv batch mode = %q", call.Args)
	}
	command := call.Args[len(call.Args)-1]
	if !strings.HasPrefix(command, "sudo -k -S -p '' -- ") {
		t.Fatalf("command = %q, want sudo password prefix", command)
	}
	if !strings.Contains(command, `'/var/log/it'\''s'`) {
		t.Fatalf("command = %q, want quoted apostrophe", command)
	}
	if strings.Contains(strings.Join(call.Args, " "), remoteSecret) {
		t.Fatalf("secret leaked into argv: %q", call.Args)
	}
	if len(call.Opts.Env) != 3 {
		t.Fatalf("env = %q", call.Opts.Env)
	}
	for _, prefix := range []string{"SSH_ASKPASS=", "SSH_ASKPASS_REQUIRE=force", "ENDMIN_ASKPASS="} {
		if !slices.ContainsFunc(call.Opts.Env, func(env string) bool { return strings.HasPrefix(env, prefix) }) {
			t.Fatalf("env missing %s: %q", prefix, call.Opts.Env)
		}
	}
	if strings.Contains(strings.Join(call.Opts.Env, " "), remoteSecret) {
		t.Fatalf("secret leaked into env: %q", call.Opts.Env)
	}
	if call.Opts.Stdin == nil {
		t.Fatalf("sudo password stdin is nil")
	}
	stdin, err := io.ReadAll(call.Opts.Stdin)
	if err != nil {
		t.Fatalf("read stdin: %v", err)
	}
	if string(stdin) != remoteSecret+"\n" {
		t.Fatalf("stdin = %q", stdin)
	}
}

func TestScoutRemoteSearchExcludes(t *testing.T) {
	f := newRemoteFixture(t, remoteTargets())
	_, err := worker.ScoutRemote(context.Background(), f.runner, worker.RemoteParams{Target: "plain", Op: "search", Path: "/etc", Query: "token"}, f.deps)
	if err != nil {
		t.Fatalf("ScoutRemote: %v", err)
	}
	command := lastSSHCall(t, f).Args[len(lastSSHCall(t, f).Args)-1]
	for _, want := range []string{
		"'--exclude-dir=.ssh'",
		"'--exclude-dir=.gnupg'",
		"'--exclude-dir=secret*'",
		"'--exclude-dir=private[-_]key*'",
		"'--exclude-dir=node_modules'",
		"'--exclude-dir=vendor'",
		"'--exclude=id_*'",
		"'--exclude=shadow'",
		"'--exclude=gshadow-'",
		"'--exclude=*.pem'",
		"'--exclude=*.PEM'",
		"'--exclude=*.kdbx'",
	} {
		if !strings.Contains(command, want) {
			t.Fatalf("search command missing %s: %q", want, command)
		}
	}
	if strings.Index(command, "--exclude") > strings.Index(command, "'-e'") {
		t.Fatalf("excludes must come before -e: %q", command)
	}
}

func TestScoutRemoteTrimsCRLFSecret(t *testing.T) {
	f := newRemoteFixture(t, remoteTargets())
	f.deps.RunSecret = func(context.Context, []string) (string, error) { return remoteSecret + "\r\n", nil }
	_, err := worker.ScoutRemote(context.Background(), f.runner, worker.RemoteParams{Target: "pw", Op: "list", Path: "/srv", Sudo: true}, f.deps)
	if err != nil {
		t.Fatalf("ScoutRemote: %v", err)
	}
	call := lastSSHCall(t, f)
	stdin, err := io.ReadAll(call.Opts.Stdin)
	if err != nil {
		t.Fatalf("read stdin: %v", err)
	}
	if string(stdin) != remoteSecret+"\n" {
		t.Fatalf("stdin = %q", stdin)
	}
	for _, arg := range call.Args {
		if strings.Contains(arg, remoteSecret) {
			t.Fatalf("secret leaked into argv: %q", call.Args)
		}
	}
}

func TestScoutRemoteReadFormatting(t *testing.T) {
	f := newRemoteFixture(t, remoteTargets())
	f.runner.Handler = func(workertest.Call) (worker.Result, error) {
		return workertest.OK("alpha\nbeta\n"), nil
	}
	got, err := worker.ScoutRemote(context.Background(), f.runner, worker.RemoteParams{Target: "plain", Op: "read", Path: "/srv/app/conf", Line: 7, Limit: 2}, f.deps)
	if err != nil {
		t.Fatalf("ScoutRemote: %v", err)
	}
	want := "/srv/app/conf:7: alpha\n/srv/app/conf:8: beta"
	if got != want {
		t.Fatalf("read output = %q, want %q", got, want)
	}
	command := lastSSHCall(t, f).Args[len(lastSSHCall(t, f).Args)-1]
	if !strings.Contains(command, "'7,8p'") {
		t.Fatalf("command = %q", command)
	}
}

func TestScoutRemoteEmptyRead(t *testing.T) {
	f := newRemoteFixture(t, remoteTargets())
	f.runner.Handler = func(workertest.Call) (worker.Result, error) {
		return workertest.OK(""), nil
	}
	got, err := worker.ScoutRemote(context.Background(), f.runner, worker.RemoteParams{Target: "plain", Op: "read", Path: "/srv/app/conf", Line: 99}, f.deps)
	if err != nil || got != worker.NoLinesInRange {
		t.Fatalf("empty read = %q (%v)", got, err)
	}
}

func TestScoutRemoteRedactsSecrets(t *testing.T) {
	f := newRemoteFixture(t, remoteTargets())
	f.runner.Handler = func(workertest.Call) (worker.Result, error) {
		return workertest.OK("value=" + remoteSecret + "\n"), nil
	}
	got, err := worker.ScoutRemote(context.Background(), f.runner, worker.RemoteParams{Target: "pw", Op: "list", Path: "/srv"}, f.deps)
	if err != nil {
		t.Fatalf("ScoutRemote: %v", err)
	}
	if strings.Contains(got, remoteSecret) || !strings.Contains(got, worker.RedactedText) {
		t.Fatalf("stdout = %q", got)
	}
	f.runner.Handler = func(workertest.Call) (worker.Result, error) {
		return worker.Result{Code: 1, Stderr: "denied " + remoteSecret + "\n"}, nil
	}
	_, err = worker.ScoutRemote(context.Background(), f.runner, worker.RemoteParams{Target: "pw", Op: "list", Path: "/srv"}, f.deps)
	if err == nil || !strings.Contains(err.Error(), worker.RedactedText) || strings.Contains(err.Error(), remoteSecret) {
		t.Fatalf("stderr error = %v", err)
	}
}

func TestScoutRemoteHostKeyHint(t *testing.T) {
	f := newRemoteFixture(t, remoteTargets())
	f.runner.Handler = func(workertest.Call) (worker.Result, error) {
		return worker.Result{Code: 255, Stderr: "Host key verification failed.\n"}, nil
	}
	_, err := worker.ScoutRemote(context.Background(), f.runner, worker.RemoteParams{Target: "plain", Op: "list", Path: "/srv"}, f.deps)
	if err == nil || !strings.Contains(err.Error(), "ssh plain.example.com") {
		t.Fatalf("host key error = %v", err)
	}
}

func TestScoutRemoteValidation(t *testing.T) {
	cases := []struct {
		name   string
		params worker.RemoteParams
		mutate func(*remoteFixture)
		want   string
	}{
		{"relative path", worker.RemoteParams{Target: "plain", Op: "list", Path: "etc/passwd"}, nil, worker.ErrRemotePath},
		{"dotdot path", worker.RemoteParams{Target: "plain", Op: "list", Path: "/etc/../etc/passwd"}, nil, worker.ErrRemotePath},
		{"ssh key", worker.RemoteParams{Target: "plain", Op: "read", Path: "/root/.ssh/id_ed25519"}, nil, worker.ErrRemotePathSecret},
		{"shadow", worker.RemoteParams{Target: "plain", Op: "read", Path: "/etc/shadow"}, nil, worker.ErrRemotePathSecret},
		{"pem", worker.RemoteParams{Target: "plain", Op: "read", Path: "/srv/x.pem"}, nil, worker.ErrRemotePathSecret},
		{"multiline query", worker.RemoteParams{Target: "plain", Op: "search", Path: "/srv", Query: "a\nb"}, nil, worker.ErrRemoteQueryFmt},
		{"short query", worker.RemoteParams{Target: "plain", Op: "find", Path: "/srv", Query: "a"}, nil, worker.ErrRemoteQueryFmt},
		{"bad unit", worker.RemoteParams{Target: "plain", Op: "probe", Probe: "service", Unit: "bad unit"}, nil, worker.ErrRemoteUnitFmt},
		{"missing unit", worker.RemoteParams{Target: "plain", Op: "probe", Probe: "journal"}, nil, worker.ErrRemoteUnitNeeded},
		{"unknown target", worker.RemoteParams{Target: "nope", Op: "list", Path: "/srv"}, nil, "Unknown remote target"},
		{"unknown op", worker.RemoteParams{Target: "plain", Op: "run"}, nil, "Unknown remote operation"},
		{"unknown probe", worker.RemoteParams{Target: "plain", Op: "probe", Probe: "gpu"}, nil, "Unknown remote probe"},
		{"sudo disabled", worker.RemoteParams{Target: "none", Op: "list", Path: "/srv", Sudo: true}, nil, "Sudo is not configured"},
		{"old ssh", worker.RemoteParams{Target: "pw", Op: "list", Path: "/srv"}, func(f *remoteFixture) {
			f.deps.SSHVersion = func(context.Context) (int, int, error) { return 8, 3, nil }
		}, worker.ErrRemoteSSHVersion},
		{"limit too high", worker.RemoteParams{Target: "plain", Op: "probe", Probe: "journal", Unit: "app.service", Limit: 201}, nil, worker.ErrRemoteLimitFmt},
		{"negative line", worker.RemoteParams{Target: "plain", Op: "read", Path: "/srv/x", Line: -1}, nil, worker.ErrRemoteLineFmt},
		{"missing ssh", worker.RemoteParams{Target: "plain", Op: "list", Path: "/srv"}, func(f *remoteFixture) {
			f.deps.LookPath = func(string) (string, error) { return "", errors.New("missing") }
		}, worker.ErrRemoteSSHMissing},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newRemoteFixture(t, remoteTargets())
			if tc.mutate != nil {
				tc.mutate(f)
			}
			if _, err := worker.ScoutRemote(context.Background(), f.runner, tc.params, f.deps); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}
