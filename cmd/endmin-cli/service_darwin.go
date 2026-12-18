package main

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const launchLabel = "dev.endmin.daemon"

// installDaemon runs the daemon as a launchd agent, from login on.
func installDaemon(args []string) error {
	s, err := serviceFlags("install", args)
	if err != nil {
		return err
	}
	if err := s.startByItself(context.Background()); err != nil {
		return err
	}
	path, err := plistPath()
	if err != nil {
		return err
	}
	return s.takeOver(func() error {
		if err := runCommand("launchctl", "bootout", domain()+"/"+launchLabel); err != nil {
			if _, err := fmt.Fprintln(os.Stderr, "nothing to replace"); err != nil {
				return err
			}
		}
		return runCommand("launchctl", "bootstrap", domain(), path)
	})
}

func (s service) possible() bool { return true }

func (s service) installed() bool {
	path, err := plistPath()
	if err != nil {
		return false
	}
	_, err = os.Stat(path)
	return err == nil
}

// startByItself has launchd start the daemon from the next login on.
func (s service) startByItself(context.Context) error {
	s, err := s.resolved()
	if err != nil {
		return err
	}
	path, err := plistPath()
	if err != nil {
		return err
	}
	var items strings.Builder
	for _, arg := range s.args() {
		if _, err := items.WriteString("\t\t<string>"); err != nil {
			return err
		}
		if err := xml.EscapeText(&items, []byte(arg)); err != nil {
			return err
		}
		if _, err := items.WriteString("</string>\n"); err != nil {
			return err
		}
	}
	logPath := filepath.Join(s.agentDir, "daemon.log")
	var logEscaped strings.Builder
	if err := xml.EscapeText(&logEscaped, []byte(logPath)); err != nil {
		return err
	}
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>%s</string>
	<key>ProgramArguments</key>
	<array>
%s	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>StandardOutPath</key>
	<string>%s</string>
	<key>StandardErrorPath</key>
	<string>%s</string>
</dict>
</plist>
`, launchLabel, items.String(), logEscaped.String(), logEscaped.String())
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(plist), 0o644)
}

func uninstallDaemon(args []string) error {
	if _, err := serviceFlags("uninstall", args); err != nil {
		return err
	}
	path, err := plistPath()
	if err != nil {
		return err
	}
	bootErr := runCommand("launchctl", "bootout", domain()+"/"+launchLabel)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.Join(bootErr, err)
	}
	return bootErr
}

func domain() string { return "gui/" + strconv.Itoa(os.Getuid()) }

func plistPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", launchLabel+".plist"), nil
}
