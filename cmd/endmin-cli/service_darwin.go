package main

import (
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
	path, err := plistPath()
	if err != nil {
		return err
	}
	var items strings.Builder
	for _, arg := range s.args() {
		items.WriteString("\t\t<string>")
		if err := xml.EscapeText(&items, []byte(arg)); err != nil {
			return err
		}
		items.WriteString("</string>\n")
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
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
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
	if err := os.WriteFile(path, []byte(plist), 0o644); err != nil {
		return err
	}
	_ = runCommand("launchctl", "bootout", domain()+"/"+launchLabel)
	return runCommand("launchctl", "bootstrap", domain(), path)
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
