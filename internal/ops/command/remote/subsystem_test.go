package remote

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestMinimalPathFindsSystemCommands(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh is not available")
	}
	cmd := exec.CommandContext(t.Context(), "sh", "-c", Sh.script(nil, "", "echo \":$PATH:\" && command -v uname && command -v cat"))
	cmd.Env = []string{"PATH=/missing"}
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), ":/usr/bin:") || !strings.Contains(string(out), ":/bin:") {
		t.Fatalf("system commands unavailable: %s %v", out, err)
	}
}

func TestSFTPServerFromSSHDConfig(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh is not available")
	}
	dir := t.TempDir()
	server := filepath.Join(dir, "sftp-server")
	if err := os.WriteFile(server, []byte("#!/bin/sh\ncat\n"), 0700); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "sshd_config")
	for _, tc := range []struct {
		entry string
		ok    bool
	}{
		{"# Subsystem sftp /missing\nsubsystem sftp " + server + " -f AUTH", true},
		{"Subsystem sftp internal-sftp", false},
		{"Subsystem sftp /bin/sh", false},
		{"Subsystem other " + server, false},
		{"Subsystem sftp " + server + ";exit", false},
	} {
		if err := os.WriteFile(config, []byte(tc.entry+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), "sh", "-c", sftpScript("env", "/missing", config))
		cmd.Stdin = strings.NewReader("protocol data")
		out, err := cmd.CombinedOutput()
		if (err == nil) != tc.ok || tc.ok && string(out) != "protocol data" || !tc.ok && !strings.Contains(string(out), "no sftp-server") {
			t.Errorf("config %q: %q, %v", tc.entry, out, err)
		}
	}
}
