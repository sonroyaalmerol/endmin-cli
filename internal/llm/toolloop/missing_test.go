package toolloop

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
)

func TestAMissingProgramOfAShellCommandReachesTheInstaller(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in program is a shell script")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	var asked []string
	ctx := base.WithProgramGetter(t.Context(), func(_ context.Context, name string) error {
		asked = append(asked, name)
		if name != "had-lint" {
			return errors.New("nobody has it")
		}
		return os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o700)
	})
	run := func(script string) string {
		t.Helper()
		result, err := process.RunCommand(ctx, "", []string{bash, "-c", script}, nil, 0, 0)
		must.OK(t, err)
		return missingPrograms(ctx, result)
	}
	if note := run("had-lint run 2>&1; had-lint"); !strings.Contains(note, "had-lint was missing and is installed now") || len(asked) != 1 {
		t.Fatalf("note %q, asked %q", note, asked)
	}
	if note := run("no-lint run"); !strings.Contains(note, "no-lint did not run") || !strings.Contains(note, "nobody has it") {
		t.Fatalf("note %q", note)
	}
	if note := run("echo 'bash: line 1: had-lint: command not found'"); note != "" || len(asked) != 2 {
		t.Fatalf("a program that is there: %q, asked %q", note, asked)
	}
}
