package desktop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/atotto/clipboard"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/programs"
)

// ErrNoClipboard says this machine has no clipboard of the user's, or no
// tool to write to it.
var ErrNoClipboard = errors.New("there is no tool here that writes to the clipboard")

// Copy puts text on the clipboard of this machine.
func Copy(ctx context.Context, text string) error {
	return copyText(ctx, programs.Here(), text, clipboard.WriteAll)
}

func copyText(ctx context.Context, here programs.Machine, text string, writeWindows func(string) error) error {
	err := ErrNoClipboard
	if here.OS == "windows" && here.Desktop {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err = writeWindows(text); err == nil {
			return nil
		}
		err = fmt.Errorf("clipboard: %w", err)
	}
	for _, argv := range copiers(here, os.Getenv) {
		if !here.Has(argv[0]) {
			continue
		}
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Stdin = strings.NewReader(text)
		// Some of them stay to serve what was copied.
		process.PrepareCmd(cmd)
		if err = cmd.Run(); err == nil {
			return nil
		}
		err = fmt.Errorf("%s: %w", argv[0], err)
	}
	return err
}

func OverSSH(env func(string) string) bool {
	return env("SSH_CONNECTION") != "" || env("SSH_TTY") != ""
}

func copiers(here programs.Machine, env func(string) string) [][]string {
	var tools [][]string
	switch {
	case here.OS == "linux" && OverSSH(env):
		return nil
	case here.OS == "linux" && env("WSL_DISTRO_NAME") != "":
		tools = append(tools, []string{"clip.exe"})
	case !here.Desktop:
		return nil
	case here.OS == "windows":
		return [][]string{{"clip.exe"}}
	case here.OS == "darwin":
		return [][]string{{"pbcopy"}}
	}
	if env("WAYLAND_DISPLAY") != "" {
		tools = append(tools, []string{"wl-copy"})
	}
	if env("DISPLAY") != "" {
		tools = append(tools, []string{"xclip", "-selection", "clipboard"}, []string{"xsel", "--clipboard", "--input"})
	}
	return tools
}
