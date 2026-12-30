package agy_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
)

func installedAgy(t *testing.T, h *testHost) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agy")
	must.OK(t, os.WriteFile(path, []byte("x"), 0o700))
	h.find("agy", path)
	return path
}

func TestUpdateNowUpdatesEvenWhenItIsNotDue(t *testing.T) {
	h := newHost(t, "linux")
	path := installedAgy(t, h)
	version := "1.0.0"
	h.execute = func(_ context.Context, call runCall) (process.RunResult, error) {
		if call.argv[len(call.argv)-1] == "update" {
			version = "1.1.0"
		}
		return process.RunResult{Stdout: version + "\n"}, nil
	}
	for range 2 {
		out, err := h.manager.UpdateNow(t.Context(), h.config())
		if err != nil || out.Path != path || out.After != "1.1.0" || out.Package != "" || out.Installed {
			t.Fatalf("%+v, %v", out, err)
		}
	}
	h.execute = func(_ context.Context, call runCall) (process.RunResult, error) {
		return process.RunResult{Code: 1, Stderr: "permission denied"}, nil
	}
	if _, err := h.manager.UpdateNow(t.Context(), h.config()); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("a failed update = %v", err)
	}
}

func TestUpdateNowLeavesAPackageToItsManager(t *testing.T) {
	for name, tc := range map[string]struct {
		foreign bool
		helper  string
		want    string
	}{
		"from a repository":     {false, "", "sudo pacman -Syu antigravity-cli"},
		"from the AUR":          {true, "paru", "paru -Syu antigravity-cli"},
		"from the AUR, by hand": {true, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHost(t, "linux")
			installedAgy(t, h)
			h.find("pacman", "/usr/bin/pacman")
			if tc.helper != "" {
				h.find(tc.helper, "/usr/bin/"+tc.helper)
			}
			h.execute = func(_ context.Context, call runCall) (process.RunResult, error) {
				switch {
				case call.argv[len(call.argv)-1] == "update":
					t.Error("agy was told to update itself")
				case call.argv[0] == "pacman" && call.argv[1] == "-Qmq" && !tc.foreign:
					return process.RunResult{Code: 1}, nil
				case call.argv[0] == "pacman":
					return process.RunResult{Stdout: "antigravity-cli\n"}, nil
				}
				return process.RunResult{Stdout: "1.0.0"}, nil
			}
			out, err := h.manager.UpdateNow(t.Context(), h.config())
			if err != nil || out.Package != "antigravity-cli" || strings.Join(out.Command, " ") != tc.want {
				t.Fatalf("%+v, %v", out, err)
			}
		})
	}
}
