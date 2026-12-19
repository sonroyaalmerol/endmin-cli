package localshell

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
)

func TestWindowsShell(t *testing.T) {
	const script = "echo ok"
	path := filepath.Join("Program Files", "PowerShell", "pwsh.exe")
	for _, tc := range []struct {
		setting string
		dialect shell.Dialect
		args    []string
	}{
		{"PWSH.EXE -NoLogo", shell.PowerShell, []string{"PWSH.EXE", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", script}},
		{`"` + path + `"`, shell.PowerShell, []string{path, "-NoProfile", "-NonInteractive", "-Command", script}},
		{"CMD.EXE", shell.Cmd, []string{"CMD.EXE", "/d", "/s", "/c", script}},
		{"bash --noprofile", shell.Sh, []string{"bash", "--noprofile", "-c", script}},
	} {
		t.Setenv("ENDMIN_SHELL", tc.setting)
		got := windowsCommand(script)
		if got.Dialect != tc.dialect || !slices.Equal(got.Args, tc.args) {
			t.Errorf("%q yielded %+v, want %s %q", tc.setting, got, tc.dialect, tc.args)
		}
	}
}
