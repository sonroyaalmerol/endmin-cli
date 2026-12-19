// Package service registers the daemon with the operating system.
package service

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// serviceName names the daemon to the system's service manager.
const serviceName = "endmin"

type Daemon struct {
	exe      string
	AgentDir string
}

// resolved is s with the program it runs.
func (s Daemon) resolved() (Daemon, error) {
	exe, err := os.Executable()
	if err != nil {
		return Daemon{}, err
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	s.exe = exe
	return s, nil
}

func (s Daemon) args() []string {
	return []string{s.exe, "daemon", "--agent-dir", s.AgentDir}
}

func runCommand(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	return cmd.Run()
}

func quoteArgs(args []string) string {
	out := make([]string, len(args))
	for i, arg := range args {
		if strings.ContainsAny(arg, " \t\"'\\") {
			arg = `"` + strings.ReplaceAll(strings.ReplaceAll(arg, `\`, `\\`), `"`, `\"`) + `"`
		}
		out[i] = arg
	}
	return strings.Join(out, " ")
}
