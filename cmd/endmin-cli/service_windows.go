package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
)

// installDaemon runs the daemon from logon on, as a scheduled task.
func installDaemon(args []string) error {
	s, err := serviceFlags("install", args)
	if err != nil {
		return err
	}
	if err := s.startByItself(context.Background()); err != nil {
		return err
	}
	return s.takeOver(func() error { return runCommand("schtasks", "/Run", "/TN", serviceName) })
}

func (s service) possible() bool { return true }

func (s service) installed() bool {
	return exec.Command("schtasks", "/Query", "/TN", serviceName).Run() == nil
}

// startByItself has the daemon start from the next logon on.
func (s service) startByItself(context.Context) error {
	s, err := s.resolved()
	if err != nil {
		return err
	}
	return runCommand("schtasks", "/Create", "/F", "/TN", serviceName, "/SC", "ONLOGON", "/RL", "LIMITED", "/TR", quoteArgs(s.args()))
}

func uninstallDaemon(args []string) error {
	if _, err := serviceFlags("uninstall", args); err != nil {
		return err
	}
	if err := stopDaemon(args); err != nil {
		fmt.Fprintln(os.Stderr, "no daemon to stop:", err)
	}
	return runCommand("schtasks", "/Delete", "/F", "/TN", serviceName)
}
