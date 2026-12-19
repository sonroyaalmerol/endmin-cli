// Package desktop reaches what the user has beside the terminal: their
// browser and their clipboard.
package desktop

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os/exec"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/programs"
)

// ErrNoBrowser says this machine has no browser the user would see, as over
// ssh.
var ErrNoBrowser = errors.New("there is no browser to open here")

// OpenURL shows a web page in the user's browser. It returns once the system
// has taken the link, or the browser it started has ended.
func OpenURL(ctx context.Context, link string) error {
	argv, err := browser(programs.Here(), link)
	if err != nil {
		return err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	// The browser outlives endmin, and its messages stay off the screen.
	process.PrepareCmd(cmd)
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", argv[0], err)
	}
	return nil
}

func browser(here programs.Machine, link string) ([]string, error) {
	if u, err := url.Parse(link); err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" {
		return nil, fmt.Errorf("%q is no web page", link)
	}
	if here.OS == "linux" && here.Has("wslview") {
		return []string{"wslview", link}, nil
	}
	if !here.Desktop {
		return nil, ErrNoBrowser
	}
	switch here.OS {
	case "windows":
		return []string{"rundll32", "url.dll,FileProtocolHandler", link}, nil
	case "darwin":
		return []string{"open", link}, nil
	}
	if !here.Has("xdg-open") {
		return nil, ErrNoBrowser
	}
	return []string{"xdg-open", link}, nil
}
