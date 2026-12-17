package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// installDaemon runs the daemon as a systemd user service, from login on.
func installDaemon(args []string) error {
	s, err := serviceFlags("install", args)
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
	return runCommand("systemctl", "--user", "enable", "--now", serviceName+".service")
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
