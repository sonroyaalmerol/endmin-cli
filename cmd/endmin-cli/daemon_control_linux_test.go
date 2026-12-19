//go:build linux

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// fakeSystemctl puts a systemctl on PATH and an XDG runtime dir in place so
// service.Daemon.Possible() is true on any machine.
func fakeSystemctl(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	return config
}

func TestDaemonServiceStateUnsupported(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", "")
	if got := daemonServiceState(t.TempDir()); got != "" {
		t.Fatalf("daemonServiceState = %q, want empty", got)
	}
}

func TestDaemonServiceStateNotInstalled(t *testing.T) {
	fakeSystemctl(t)
	if got := daemonServiceState(t.TempDir()); got != "not installed" {
		t.Fatalf("daemonServiceState = %q, want %q", got, "not installed")
	}
}

func TestDaemonServiceStateInstalled(t *testing.T) {
	config := fakeSystemctl(t)
	link := filepath.Join(config, "systemd", "user", "default.target.wants", "endmin.service")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(link, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := daemonServiceState(t.TempDir()); got != "installed" {
		t.Fatalf("daemonServiceState = %q, want %q", got, "installed")
	}
}
