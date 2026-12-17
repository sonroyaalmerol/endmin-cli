package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// installDaemon runs the daemon as a systemd user service, from login on.
func installDaemon(args []string) error {
	s, err := serviceFlags("install", args)
	if err != nil {
		return err
	}
	if err := s.startByItself(context.Background()); err != nil {
		return err
	}
	return s.takeOver(func() error {
		return runCommand("systemctl", "--user", "start", serviceName+".service")
	})
}

// possible says whether the system can start the daemon by itself.
func (s service) possible() bool {
	_, err := exec.LookPath("systemctl")
	return err == nil && os.Getenv("XDG_RUNTIME_DIR") != ""
}

func (s service) installed() bool {
	path, err := unitPath()
	if err != nil {
		return false
	}
	link := filepath.Join(filepath.Dir(path), "default.target.wants", serviceName+".service")
	_, err = os.Lstat(link)
	return err == nil
}

// startByItself has the daemon start with the machine from the next time on.
func (s service) startByItself(ctx context.Context) error {
	s, err := s.resolved()
	if err != nil {
		return err
	}
	path, err := unitPath()
	if err != nil {
		return err
	}
	unit := fmt.Sprintf(`[Unit]
Description=endmin daemon

[Service]
ExecStart=%s
Restart=always
RestartSec=1
Environment=GIT_OPTIONAL_LOCKS=0

[Install]
WantedBy=default.target
`, quoteArgs(s.args()))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(unit), 0o644); err != nil {
		return err
	}
	if err := runCommand("systemctl", "--user", "daemon-reload"); err != nil {
		return err
	}
	if err := runCommand("systemctl", "--user", "enable", serviceName+".service"); err != nil {
		return err
	}
	// Lingering starts it with the machine, not only at a login. Where the
	// user may not, a login still does.
	if out, err := exec.CommandContext(ctx, "loginctl", "enable-linger").CombinedOutput(); err != nil {
		if _, err := fmt.Fprintf(os.Stderr, "the daemon starts at login only: %s\n", strings.TrimSpace(string(out))); err != nil {
			return err
		}
	}
	return nil
}

func uninstallDaemon(args []string) error {
	if _, err := serviceFlags("uninstall", args); err != nil {
		return err
	}
	path, err := unitPath()
	if err != nil {
		return err
	}
	disableErr := runCommand("systemctl", "--user", "disable", "--now", serviceName+".service")
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.Join(disableErr, err)
	}
	return errors.Join(disableErr, runCommand("systemctl", "--user", "daemon-reload"))
}

func unitPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "systemd", "user", serviceName+".service"), nil
}
