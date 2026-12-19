package service

import (
	"context"
	"os/exec"
)

func (s Daemon) Start() error {
	return runCommand("schtasks", "/Run", "/TN", serviceName)
}

func (s Daemon) Possible() bool { return true }

func (s Daemon) Installed() bool {
	return exec.Command("schtasks", "/Query", "/TN", serviceName).Run() == nil
}

// Enable has the daemon start from the next logon on.
func (s Daemon) Enable(context.Context) error {
	s, err := s.resolved()
	if err != nil {
		return err
	}
	return runCommand("schtasks", "/Create", "/F", "/TN", serviceName, "/SC", "ONLOGON", "/RL", "LIMITED", "/TR", quoteArgs(s.args()))
}

func (s Daemon) Uninstall() error {
	return runCommand("schtasks", "/Delete", "/F", "/TN", serviceName)
}
