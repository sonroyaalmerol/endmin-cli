package worker_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
)

func writeTargets(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("chmod: %v", err)
	}
}

func TestLoadTargetsValid(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	path := filepath.Join(dir, "targets.json")
	writeTargets(t, path, `{
		"ssh": {
			"prod": {
				"host": "deploy.example.com",
				"user": "deploy",
				"port": 2222,
				"description": "Production",
				"password_cmd": ["/bin/echo", "x"],
				"sudo": "password",
				"sudo_password_cmd": ["/bin/echo", "y"],
				"persist": "10m"
			},
			"plain": {"host": "plain.example.com", "sudo": "nopasswd"}
		},
		"kube": {
			"prod": {"context": "prod-ctx", "kubeconfig": "~/.kube/config", "namespaces": ["app", "ops"]}
		}
	}`, 0o644)
	targets, err := worker.LoadTargets(path)
	if err != nil {
		t.Fatalf("LoadTargets: %v", err)
	}
	prod, ok := targets.SSH["prod"]
	if !ok || prod.Host != "deploy.example.com" || prod.User != "deploy" || prod.Port != 2222 {
		t.Fatalf("prod = %+v, ok=%v", prod, ok)
	}
	if prod.Sudo != "password" || len(prod.SudoPasswordCmd) != 2 || prod.Persist != "10m" {
		t.Fatalf("prod sudo = %+v", prod)
	}
	kube, ok := targets.Kube["prod"]
	if !ok || kube.Context != "prod-ctx" {
		t.Fatalf("kube = %+v, ok=%v", kube, ok)
	}
	if kube.Kubeconfig != filepath.Join(dir, ".kube", "config") {
		t.Fatalf("kubeconfig = %q", kube.Kubeconfig)
	}
}

func TestLoadTargetsPermissions(t *testing.T) {
	for _, mode := range []os.FileMode{0o664, 0o646} {
		path := filepath.Join(t.TempDir(), "targets.json")
		writeTargets(t, path, `{"ssh":{"a":{"host":"h"}}}`, mode)
		if _, err := worker.LoadTargets(path); err == nil || err.Error() != worker.ErrTargetsMode {
			t.Fatalf("mode %v = %v, want %s", mode, err, worker.ErrTargetsMode)
		}
	}
}

func TestLoadTargetsSymlink(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.json")
	writeTargets(t, real, `{"ssh":{"a":{"host":"h"}}}`, 0o600)
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(real, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if _, err := worker.LoadTargets(link); err == nil || err.Error() != worker.ErrTargetsSymlink {
		t.Fatalf("symlink = %v, want %s", err, worker.ErrTargetsSymlink)
	}
}

func TestLoadTargetsRejectsUnknownAndLiteralSecrets(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"unknown top-level", `{"bogus":1}`, "unknown field"},
		{"unknown target field", `{"ssh":{"a":{"host":"h","bogus":1}}}`, "unknown field"},
		{"trailing data", `{"ssh":{}} {}`, worker.ErrTargetsTrailing},
		{"password", `{"ssh":{"a":{"host":"h","password":"x"}}}`, `"password"`},
		{"sudo_password", `{"ssh":{"a":{"host":"h","sudo_password":"x"}}}`, `"sudo_password"`},
		{"token", `{"kube":{"a":{"context":"c","token":"x"}}}`, `"token"`},
		{"sudo password needs command", `{"ssh":{"a":{"host":"h","sudo":"password"}}}`, "sudo_password_cmd"},
		{"sudo password without password mode", `{"ssh":{"a":{"host":"h","sudo":"none","sudo_password_cmd":["/bin/echo"]}}}`, "must not set sudo_password_cmd"},
		{"bad host", `{"ssh":{"a":{"host":"-bad"}}}`, "Invalid host"},
		{"bad user", `{"ssh":{"a":{"host":"h","user":"Root"}}}`, "Invalid user"},
		{"bad port", `{"ssh":{"a":{"host":"h","port":70000}}}`, "Invalid port"},
		{"bad sudo", `{"ssh":{"a":{"host":"h","sudo":"always"}}}`, "Invalid sudo"},
		{"bad persist", `{"ssh":{"a":{"host":"h","persist":"10"}}}`, "Invalid persist"},
		{"bad cmd", `{"ssh":{"a":{"host":"h","password_cmd":["missing-binary-xyz"]}}}`, "Invalid command"},
		{"empty cmd", `{"ssh":{"a":{"host":"h","password_cmd":[]}}}`, worker.ErrTargetsCmdEmpty},
		{"empty sudo cmd", `{"ssh":{"a":{"host":"h","sudo":"password","sudo_password_cmd":[]}}}`, worker.ErrTargetsCmdEmpty},
		{"bad kube context", `{"kube":{"a":{"context":""}}}`, "Invalid context"},
		{"bad kubeconfig", `{"kube":{"a":{"context":"c","kubeconfig":"relative/path"}}}`, "Invalid kubeconfig"},
		{"bad namespace", `{"kube":{"a":{"context":"c","namespaces":["Bad"]}}}`, "Invalid namespace"},
		{"bad target name", `{"ssh":{"bad name":{"host":"h"}}}`, "Invalid remote target name"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "targets.json")
			writeTargets(t, path, tc.body, 0o600)
			_, err := worker.LoadTargets(path)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestLoadTargetsMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.json")
	if _, err := worker.LoadTargets(path); !errors.Is(err, worker.ErrNoTargets) {
		t.Fatalf("err = %v, want ErrNoTargets", err)
	}
	if _, err := worker.LoadTargets(""); !errors.Is(err, worker.ErrNoTargets) {
		t.Fatalf("empty path err = %v, want ErrNoTargets", err)
	}
}

func TestTargetsPath(t *testing.T) {
	agentDir := t.TempDir()
	configDir := t.TempDir()
	t.Setenv(worker.TargetsAgentDirEnv, agentDir)
	t.Setenv("XDG_CONFIG_HOME", configDir)
	agentPath := filepath.Join(agentDir, worker.TargetsFileName)
	if got := worker.TargetsPath(); got != filepath.Join(configDir, "endmin", "targets.json") {
		t.Fatalf("missing agent file = %q", got)
	}
	writeTargets(t, agentPath, `{"ssh":{}}`, 0o600)
	if got := worker.TargetsPath(); got != agentPath {
		t.Fatalf("agent file = %q, want %q", got, agentPath)
	}
	t.Setenv(worker.TargetsAgentDirEnv, "")
	userPath := filepath.Join(configDir, "endmin", "targets.json")
	writeTargets(t, userPath, `{"ssh":{}}`, 0o600)
	if got := worker.TargetsPath(); got != userPath {
		t.Fatalf("user config = %q, want %q", got, userPath)
	}
}
