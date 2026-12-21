package remote_test

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
)

// call is one process the executor started.
type call struct {
	name  string
	args  []string
	env   []string
	stdin string
}

func (c call) remoteCommand() string {
	if c.name != "ssh" || len(c.args) == 0 {
		return ""
	}
	return c.args[len(c.args)-1]
}

func (c call) isProbe() bool { return strings.HasPrefix(c.remoteCommand(), "echo endmin-probe:") }
func (c call) isFacts() bool { return strings.Contains(c.script(), "tools=") }

// script is the text the interpreter runs, decoded for PowerShell.
func (c call) script() string {
	encoded := regexp.MustCompile(`FromBase64String\('([^']+)'\)`).FindStringSubmatch(c.stdin)
	if encoded == nil {
		return c.stdin
	}
	script, err := base64.StdEncoding.DecodeString(encoded[1])
	if err != nil {
		return c.stdin
	}
	return string(script)
}
func (c call) isRemote() bool { return c.name == "ssh" }

// host is a fake target: it answers the shell probe and the facts scripts
// the way a real one with this login shell and dialect would, and every
// other command with command.
type host struct {
	mu       sync.Mutex
	calls    []call
	probe    string // what the login shell prints for the probe
	dialect  remote.Dialect
	facts    string
	refuse   int // how many ssh logins fail before one succeeds
	password string
	barrier  [2]chan struct{}
	command  command.Result
}

func (h *host) Run(_ context.Context, name string, args []string, opts command.RunOpts, _ func(string)) (command.Result, error) {
	stdin, _ := io.ReadAll(opts.Stdin)
	h.mu.Lock()
	if h.barrier[0] != nil {
		arrived, release := h.barrier[0], h.barrier[1]
		h.mu.Unlock()
		arrived <- struct{}{}
		<-release
		h.mu.Lock()
	}
	defer h.mu.Unlock()
	c := call{name: name, args: args, env: opts.Env, stdin: string(stdin)}
	h.calls = append(h.calls, c)
	if c.isRemote() && !slices.Contains(c.env, remote.AskpassEnv+"="+h.password) && h.refuse > 0 {
		return command.Result{Code: 255, Stderr: "deploy@web-1: Permission denied (publickey,password)."}, nil
	}
	interpreterIsPS := strings.Contains(c.remoteCommand(), "powershell") || name == "powershell"
	switch {
	case c.isProbe():
		return command.Result{Stdout: h.probe + "\n"}, nil
	case c.isFacts() && interpreterIsPS != (h.dialect == remote.PowerShell):
		return command.Result{Code: 127, Stderr: "not this shell"}, nil
	case c.isFacts():
		return command.Result{Stdout: h.facts}, nil
	}
	return h.command, nil
}

func (h *host) commands() []call {
	var out []call
	for _, c := range h.calls {
		if !c.isProbe() && !c.isFacts() {
			out = append(out, c)
		}
	}
	return out
}

const linuxFacts = "os=linux\narch=x86_64\nuser=deploy\nrelease=Ubuntu 24.04 LTS\nsudo=passwordless\ntools=systemctl docker \n"

func linuxHost() *host {
	return &host{probe: "endmin-probe:%OS%:/usr/bin/fish", dialect: remote.Sh, facts: linuxFacts}
}

// fakeVault holds values and answers every Ask from typed.
type fakeVault struct {
	values map[string]string
	typed  map[string]string
	asked  []string
}

func newVault(values map[string]string) *fakeVault {
	if values == nil {
		values = map[string]string{}
	}
	return &fakeVault{values: values, typed: map[string]string{}}
}

func (v *fakeVault) Ask(_ context.Context, name, _ string) error {
	if _, ok := v.values[name]; ok {
		return nil
	}
	v.asked = append(v.asked, name)
	value, ok := v.typed[name]
	if !ok {
		return errors.New("not given")
	}
	v.values[name] = value
	return nil
}

func (v *fakeVault) Value(name string) (string, bool) {
	value, ok := v.values[name]
	return value, ok
}

func (v *fakeVault) Forget(name string) { delete(v.values, name) }

type countingVault struct {
	mu     sync.Mutex
	answer string
	values map[string]string
	asked  []string
}

func (v *countingVault) Ask(_ context.Context, name, _ string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.asked = append(v.asked, name)
	v.values[name] = v.answer
	return nil
}

func (v *countingVault) Value(name string) (string, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	value, ok := v.values[name]
	return value, ok
}

func (v *countingVault) Forget(name string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.values, name)
}

func (v *countingVault) Redact(text string) string {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, value := range v.values {
		text = strings.ReplaceAll(text, value, "{{secret:redacted}}")
	}
	return text
}

func (v *fakeVault) Redact(text string) string {
	for name, value := range v.values {
		text = strings.ReplaceAll(text, value, "{{secret:"+name+"}}")
	}
	return text
}

func newExecutor(runner command.Runner, vault *fakeVault) *remote.Executor {
	return &remote.Executor{Runner: runner, Vault: vault, Askpass: []string{"/usr/bin/endmin", "askpass"}}
}

func web1(t *testing.T) remote.Target {
	t.Helper()
	target, err := remote.ParseTarget("deploy@web-1")
	if err != nil {
		t.Fatal(err)
	}
	return target
}

func TestProfilesTellTheModelWhichShellItIsWritingFor(t *testing.T) {
	windowsFacts := "os=windows\r\narch=AMD64\r\nuser=admin\r\nrelease=Microsoft Windows Server 2022 Datacenter\r\ntools=kubectl git\r\n"
	for _, tc := range []struct {
		login   string
		probe   string
		dialect remote.Dialect
		facts   string
		want    []string
	}{
		{"fish", "endmin-probe:%OS%:/usr/bin/fish", remote.Sh, linuxFacts, []string{"Ubuntu 24.04 LTS", "login shell fish", "POSIX sh, not fish", "sudo needs no password", "systemctl docker"}},
		{"bash", "endmin-probe:%OS%:/bin/bash", remote.Sh, linuxFacts, []string{"login shell bash", "POSIX sh, not bash"}},
		{"cmd", "endmin-probe:Windows_NT:$SHELL", remote.PowerShell, windowsFacts, []string{"Windows Server 2022", "login shell cmd", "Windows PowerShell", "kubectl git"}},
		{"powershell", "endmin-probe:%OS%:", remote.PowerShell, windowsFacts, []string{"login shell powershell", "Windows PowerShell"}},
	} {
		t.Run(tc.login, func(t *testing.T) {
			h := &host{probe: tc.probe, dialect: tc.dialect, facts: tc.facts}
			executor := newExecutor(h, newVault(nil))
			profile, err := executor.Profile(t.Context(), web1(t))
			if err != nil {
				t.Fatal(err)
			}
			if profile.Dialect != tc.dialect || profile.LoginShell != tc.login {
				t.Fatalf("profile = %+v, want dialect %s and login shell %s", profile, tc.dialect, tc.login)
			}
			summary := profile.Summary()
			for _, want := range tc.want {
				if !strings.Contains(summary, want) {
					t.Errorf("Summary() = %q, missing %q", summary, want)
				}
			}
			if _, err := executor.Profile(t.Context(), web1(t)); err != nil {
				t.Fatal(err)
			}
			probes := 0
			for _, c := range h.calls {
				if c.isProbe() {
					probes++
				}
			}
			if probes != 1 {
				t.Fatalf("probed %d times, want once per session", probes)
			}
		})
	}
}

func TestSecretsTravelOnlyOnStdinAndComeBackRedacted(t *testing.T) {
	h := linuxHost()
	h.command = command.Result{Stdout: "connected with p4ssw0rd-xyz"}
	vault := newVault(map[string]string{"db": "p4ssw0rd-xyz"})
	result, err := newExecutor(h, vault).Run(t.Context(), web1(t), `psql "postgres://app:{{secret:db}}@db/app" -c 'select 1'`, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := h.commands()[0]
	if got.remoteCommand() != "sh -s" {
		t.Fatalf("remote command = %q, want sh -s", got.remoteCommand())
	}
	if !strings.Contains(got.stdin, "ENDMIN_SECRET_0='p4ssw0rd-xyz'") || !strings.Contains(got.stdin, `postgres://app:${ENDMIN_SECRET_0}@db/app`) {
		t.Fatalf("script does not bind the secret:\n%s", got.stdin)
	}
	if strings.Contains(strings.Join(append(got.args, got.env...), " "), "p4ssw0rd") {
		t.Fatal("the secret reached the process arguments or environment")
	}
	if result.Stdout != "connected with {{secret:db}}" {
		t.Fatalf("Stdout = %q, want the value redacted", result.Stdout)
	}
}

func TestPowerShellTargetsGetPowerShellScripts(t *testing.T) {
	h := &host{probe: "endmin-probe:Windows_NT:$SHELL", dialect: remote.PowerShell, facts: "os=windows\r\n"}
	vault := newVault(map[string]string{"tok": "it's-a-token"})
	command := remote.PowerShell.Command("kubectl", "get", "pods") + "; Write-Output \"Bearer {{secret:tok}}\""
	if _, err := newExecutor(h, vault).Run(t.Context(), web1(t), command, 0); err != nil {
		t.Fatal(err)
	}
	got := h.commands()[0]
	if !strings.HasPrefix(got.remoteCommand(), "powershell -NoProfile -NonInteractive") {
		t.Fatalf("remote command = %q, want PowerShell reading stdin", got.remoteCommand())
	}
	if strings.Count(strings.TrimSpace(got.stdin), "\n") != 0 || strings.Contains(got.stdin, "it's-a-token") {
		t.Fatalf("stdin should be one line with the script encoded:\n%s", got.stdin)
	}
	script := got.script()
	if script == got.stdin {
		t.Fatalf("no encoded script in %q", got.stdin)
	}
	for _, want := range []string{"${ENDMIN_SECRET_0} = 'it''s-a-token'", "& 'kubectl' 'get' 'pods'", `Write-Output "Bearer ${ENDMIN_SECRET_0}"`} {
		if !strings.Contains(string(script), want) {
			t.Errorf("script missing %q:\n%s", want, script)
		}
	}
	if _, err := newExecutor(h, vault).Run(t.Context(), web1(t), "sudo Get-Service", 0); err == nil {
		t.Fatal("sudo on Windows was accepted")
	}
}

func TestPlaceholdersMustBeHeldAndExpandable(t *testing.T) {
	executor := newExecutor(linuxHost(), newVault(map[string]string{"tok": "abcd-1234"}))
	if _, err := executor.Run(t.Context(), web1(t), "echo '{{secret:tok}}'", 0); !errors.Is(err, remote.ErrSingleQuoted) {
		t.Fatalf("single-quoted placeholder err = %v", err)
	}
	var missing remote.MissingSecretError
	if _, err := executor.Run(t.Context(), web1(t), "echo {{secret:other}}", 0); !errors.As(err, &missing) || missing.Name != "other" {
		t.Fatalf("missing secret err = %v", err)
	}
}

func TestSSHAsksForAPasswordOnlyWhenKeysAreRefused(t *testing.T) {
	h := linuxHost()
	h.refuse, h.password = 1, "ssh-pass-123"
	vault := newVault(nil)
	vault.typed["ssh_password_deploy_web_1_8b185a20"] = "ssh-pass-123"
	executor := newExecutor(h, vault)
	for range 2 {
		if _, err := executor.Run(t.Context(), web1(t), "uptime", 0); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(vault.asked, []string{"ssh_password_deploy_web_1_8b185a20"}) || len(h.commands()) != 2 {
		t.Fatalf("asked = %v, commands = %d; want one question and both commands run", vault.asked, len(h.commands()))
	}
	first, retry := h.calls[0], h.calls[1]
	if !slices.Contains(first.args, "BatchMode=yes") {
		t.Fatalf("first try = %v, want batch mode", first.args)
	}
	if !slices.Contains(retry.args, "BatchMode=no") || !slices.Contains(retry.env, "SSH_ASKPASS=/usr/bin/endmin") {
		t.Fatalf("retry args %v env %v, want the askpass helper", retry.args, retry.env)
	}
	for _, c := range h.calls {
		if strings.Contains(strings.Join(c.args, " ")+c.stdin, "ssh-pass-123") {
			t.Fatal("the ssh password reached ssh's arguments or a script")
		}
	}
	if args := retry.args; args[len(args)-3] != "--" || args[len(args)-2] != "deploy@web-1" {
		t.Fatalf("ssh args = %v, want -- host command at the end", args)
	}
}

func TestSudoFollowsWhatTheProfileFound(t *testing.T) {
	for _, tc := range []struct {
		sudo    string
		want    string
		asks    bool
		refused bool
	}{
		{"password", "command sudo -S -p ''", true, false},
		{"passwordless", `command sudo -n "$@"`, false, false},
		{"root", `sudo() { "$@"; }`, false, false},
		{"none", "", false, true},
	} {
		t.Run(tc.sudo, func(t *testing.T) {
			h := linuxHost()
			h.facts = strings.Replace(linuxFacts, "sudo=passwordless", "sudo="+tc.sudo, 1)
			vault := newVault(nil)
			vault.typed["sudo_password_deploy_web_1_8b185a20"] = "sudo-pass-9"
			executor := newExecutor(h, vault)
			var err error
			for range 2 {
				if _, err = executor.Run(t.Context(), web1(t), "sudo systemctl is-active nginx", 0); err != nil {
					break
				}
			}
			if tc.refused {
				if err == nil {
					t.Fatal("sudo without sudo was accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			script := h.commands()[0].stdin
			if !strings.Contains(script, tc.want) {
				t.Fatalf("script lacks %q:\n%s", tc.want, script)
			}
			if asked := len(vault.asked); tc.asks != (asked == 1) || asked > 1 {
				t.Fatalf("asked %v, want a question: %v, at most once", vault.asked, tc.asks)
			}
		})
	}
}

func TestTargetsAndQuoting(t *testing.T) {
	for _, bad := range []string{"-oProxyCommand=x", "web 1", "a;b"} {
		if _, err := remote.ParseTarget(bad); err == nil {
			t.Errorf("ParseTarget(%q) accepted", bad)
		}
	}
	if got := remote.Sh.Command("curl", "-H", "Authorization: Bearer {{secret:tok}}", "it's"); got != `'curl' '-H' 'Authorization: Bearer '{{secret:tok}} 'it'\''s'` {
		t.Fatalf("Sh.Command = %s", got)
	}
	if got := remote.PowerShell.Command("curl.exe", "-H", "Bearer {{secret:tok}} $x", "it's"); got != "& 'curl.exe' '-H' \"Bearer {{secret:tok}} `$x\" 'it''s'" {
		t.Fatalf("PowerShell.Command = %s", got)
	}
}

func TestCommandsAtTheSameTimeAskForSudoOnce(t *testing.T) {
	h := linuxHost()
	h.facts = strings.Replace(linuxFacts, "sudo=passwordless", "sudo=password", 1)
	vault := newVault(nil)
	vault.typed["sudo_password_deploy_web_1_8b185a20"] = "sudo-pass-9"
	executor := newExecutor(h, vault)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if _, err := executor.Run(t.Context(), web1(t), "sudo systemctl is-active nginx", 0); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if len(vault.asked) != 1 {
		t.Fatalf("asked %v, want one question", vault.asked)
	}
}

func TestSudoIsFoundByReadingTheScript(t *testing.T) {
	h := linuxHost()
	h.facts = strings.Replace(linuxFacts, "sudo=passwordless", "sudo=none", 1)
	executor := newExecutor(h, newVault(nil))
	for _, command := range []string{
		"echo sudo",
		`echo "sudo systemctl restart nginx"`,
		"grep sudo /etc/hosts",
		"echo 'no sudo here' | cat",
	} {
		if _, err := executor.Run(t.Context(), web1(t), command, 0); err != nil {
			t.Errorf("Run(%q) = %v, want success without sudo", command, err)
		}
	}
	for _, command := range []string{
		"sudo ls",
		"echo start && sudo systemctl restart nginx",
		"sh -c 'sudo ls'",
		"env A=1 sudo ls",
		"command sudo ls",
		"echo 'unterminated; sudo ls",
	} {
		if _, err := executor.Run(t.Context(), web1(t), command, 0); err == nil {
			t.Errorf("Run(%q) = nil, want a refusal for missing sudo", command)
		}
	}
}

func TestSecretNamesStayDistinctAfterSanitizing(t *testing.T) {
	for _, pair := range [][2]string{
		{"deploy@web-1", "deploy@web.1"},
		{"deploy@" + strings.Repeat("a", 30) + "-1", "deploy@" + strings.Repeat("a", 30) + ".1"},
	} {
		h := linuxHost()
		h.facts = strings.Replace(linuxFacts, "sudo=passwordless", "sudo=password", 1)
		vault := &countingVault{answer: "sudo-pass-9", values: map[string]string{}}
		executor := &remote.Executor{Runner: h, Vault: vault, Askpass: []string{"/usr/bin/endmin", "askpass"}}
		for _, host := range pair {
			target, err := remote.ParseTarget(host)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := executor.Run(t.Context(), target, "sudo ls", 0); err != nil {
				t.Fatalf("Run on %s: %v", host, err)
			}
		}
		if len(vault.asked) != 2 {
			t.Fatalf("asked %v, want one question per target", vault.asked)
		}
		if vault.asked[0] == vault.asked[1] {
			t.Fatalf("targets %s and %s share the secret name %q", pair[0], pair[1], vault.asked[0])
		}
	}
}

func TestSSHAccountWithoutAskpassDoesNotUseOne(t *testing.T) {
	h := linuxHost()
	h.refuse, h.password = 1, "ssh-pass-123"
	vault := &countingVault{answer: "ssh-pass-123", values: map[string]string{}}
	executor := &remote.Executor{Runner: h, Vault: vault, Askpass: []string{"/usr/bin/endmin", "askpass"}}
	if _, err := executor.Run(t.Context(), web1(t), "uptime", 0); err != nil {
		t.Fatal(err)
	}
	executor.Askpass = nil
	result, err := executor.Run(t.Context(), web1(t), "uptime", 0)
	if err != nil {
		t.Fatal(err)
	}
	if result.Code != 255 {
		t.Fatalf("result = %+v, want ssh's refusal", result)
	}
}

func TestCommandsAtTheSameTimeReplaceAStaleSSHPasswordOnce(t *testing.T) {
	h := linuxHost()
	vault := &countingVault{answer: "stale-pass", values: map[string]string{}}
	executor := &remote.Executor{Runner: h, Vault: vault, Askpass: []string{"/usr/bin/endmin", "askpass"}}
	h.refuse, h.password = 1, "stale-pass"
	if _, err := executor.Profile(t.Context(), web1(t)); err != nil {
		t.Fatal(err)
	}
	vault.mu.Lock()
	vault.answer = "new-pass"
	vault.asked = nil
	vault.mu.Unlock()
	h.password = "new-pass"
	arrived, release := make(chan struct{}), make(chan struct{})
	h.barrier = [2]chan struct{}{arrived, release}
	h.refuse = 1
	var wg sync.WaitGroup
	wg.Add(2)
	for range 2 {
		go func() {
			defer wg.Done()
			if _, err := executor.Run(t.Context(), web1(t), "uptime", 0); err != nil {
				t.Error(err)
			}
		}()
	}
	go func() {
		for range 2 {
			<-arrived
		}
		h.mu.Lock()
		h.barrier = [2]chan struct{}{}
		h.mu.Unlock()
		close(release)
	}()
	wg.Wait()
	vault.mu.Lock()
	asked := slices.Clone(vault.asked)
	vault.mu.Unlock()
	if len(asked) != 1 {
		t.Fatalf("asked %v, want one question for both commands", asked)
	}
}

func TestCommandsAtTheSameTimeAskForTheSSHPasswordOnce(t *testing.T) {
	h := linuxHost()
	executor := &remote.Executor{
		Runner:  h,
		Vault:   &countingVault{answer: "ssh-pass-123", values: map[string]string{}},
		Askpass: []string{"/usr/bin/endmin", "askpass"},
	}
	if _, err := executor.Profile(t.Context(), web1(t)); err != nil {
		t.Fatal(err)
	}
	h.password = "ssh-pass-123"
	arrived, release := make(chan struct{}), make(chan struct{})
	h.barrier = [2]chan struct{}{arrived, release}
	h.refuse = 1
	var wg sync.WaitGroup
	wg.Add(2)
	for range 2 {
		go func() {
			defer wg.Done()
			if _, err := executor.Run(t.Context(), web1(t), "uptime", 0); err != nil {
				t.Error(err)
			}
		}()
	}
	go func() {
		for range 2 {
			<-arrived
		}
		h.mu.Lock()
		h.barrier = [2]chan struct{}{}
		h.mu.Unlock()
		close(release)
	}()
	wg.Wait()
	vault := executor.Vault.(*countingVault)
	if len(vault.asked) != 1 {
		t.Fatalf("asked %v, want one question for both commands", vault.asked)
	}
}
