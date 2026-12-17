package main

import (
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// serviceName names the daemon to the system's service manager.
const serviceName = "endmin"

type service struct {
	exe      string
	agentDir string
}

func serviceFlags(name string, args []string) (service, error) {
	flags := flag.NewFlagSet("endmin-cli daemon "+name, flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	dir := flags.String("agent-dir", "", "agent state directory")
	if err := flags.Parse(args); err != nil {
		return service{}, err
	}
	agentDir, err := resolveAgentDir(*dir)
	if err != nil {
		return service{}, err
	}
	exe, err := os.Executable()
	if err != nil {
		return service{}, err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return service{exe: exe, agentDir: agentDir}, nil
}

func (s service) args() []string {
	return []string{s.exe, "daemon", "--agent-dir", s.agentDir}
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
