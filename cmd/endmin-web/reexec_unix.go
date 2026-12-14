//go:build unix

package main

import (
	"fmt"
	"os"
	"syscall"
)

// runWithRestart runs the server and replaces the process image when the
// server asks for a restart. Unix can re-exec in place, so the restart keeps
// the same pid and terminal.
func runWithRestart(args []string) error {
	err := run(args)
	if !isRestart(err) {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		restartFailed(err)
	}
	if err := syscall.Exec(exe, os.Args, os.Environ()); err != nil {
		restartFailed(err)
	}
	return errRestart
}

func restartFailed(err error) {
	if _, writeErr := fmt.Fprintln(os.Stderr, err); writeErr != nil {
		os.Exit(2)
	}
	os.Exit(1)
}
