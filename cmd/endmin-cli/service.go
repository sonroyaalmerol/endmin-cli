package main

import (
	"context"
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/daemon/client"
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
	return service{agentDir: agentDir}.resolved()
}

// resolved is s with the program it runs.
func (s service) resolved() (service, error) {
	exe, err := os.Executable()
	if err != nil {
		return service{}, err
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	s.exe = exe
	return s, nil
}

// takeOver has the system's daemon start in place of the one running now,
// whose runs go on in it.
func (s service) takeOver(start func() error) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := os.Stat(socketPath(s.agentDir)); err == nil {
		if err := client.Stop(ctx, dialer(s.agentDir)); err != nil && !errors.Is(err, syscall.ECONNREFUSED) {
			return err
		}
	}
	return start()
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
