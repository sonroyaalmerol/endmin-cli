//go:build windows

package sandbox

import (
	"os"
	"path/filepath"
	"testing"
)

func powershellInstall(t *testing.T, name string, modules bool) (exe, root string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exe = filepath.Join(root, name)
	if err := os.WriteFile(exe, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if modules {
		if err := os.Mkdir(filepath.Join(root, "Modules"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return exe, root
}

func legacyModules(t *testing.T) string {
	t.Helper()
	systemRoot := t.TempDir()
	dir := filepath.Join(systemRoot, "System32", "WindowsPowerShell", "v1.0", "Modules")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return systemRoot
}

func TestPowerShellModulePath(t *testing.T) {
	t.Run("sibling modules next to the executable win over system root fallback", func(t *testing.T) {
		exe, root := powershellInstall(t, "powershell.exe", true)
		if got, want := powershellModulePath(exe, legacyModules(t)), filepath.Join(root, "Modules"); got != want {
			t.Fatalf("powershellModulePath = %q, want sibling modules %q", got, want)
		}
	})
	t.Run("windows powershell falls back to system root modules", func(t *testing.T) {
		exe, _ := powershellInstall(t, "powershell.exe", false)
		systemRoot := legacyModules(t)
		want := filepath.Join(systemRoot, "System32", "WindowsPowerShell", "v1.0", "Modules")
		if got := powershellModulePath(exe, systemRoot); got != want {
			t.Fatalf("powershellModulePath = %q, want system root modules %q", got, want)
		}
	})
	t.Run("pwsh does not fall back to windows powershell modules", func(t *testing.T) {
		exe, _ := powershellInstall(t, "pwsh.exe", false)
		if got := powershellModulePath(exe, legacyModules(t)); got != "" {
			t.Fatalf("powershellModulePath = %q, want empty for pwsh without sibling modules", got)
		}
	})
	t.Run("no modules directory anywhere", func(t *testing.T) {
		exe, _ := powershellInstall(t, "powershell.exe", false)
		if got := powershellModulePath(exe, t.TempDir()); got != "" {
			t.Fatalf("powershellModulePath = %q, want empty when no modules directory exists", got)
		}
	})
}
