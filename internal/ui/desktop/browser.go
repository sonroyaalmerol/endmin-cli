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
	return openURL(ctx, programs.Here(), link, runDetached)
}

func openURL(ctx context.Context, here programs.Machine, link string, run func(argv []string) error) error {
	argv, err := browser(here, link)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := run(argv); err != nil {
		return fmt.Errorf("%s: %w", argv[0], err)
	}
	return nil
}

func runDetached(argv []string) error {
	cmd := exec.Command(argv[0], argv[1:]...)
	process.PrepareCmd(cmd)
	return cmd.Run()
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
