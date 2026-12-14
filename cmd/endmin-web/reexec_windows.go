//go:build windows

package main

// runWithRestart runs the server and restarts it in process when the server
// asks for a restart. Windows cannot replace the running image with
// syscall.Exec, so the shutdown path fully releases the listener and the core,
// and the next run() builds a fresh flag set from the same arguments.
func runWithRestart(args []string) error {
	for {
		err := run(args)
		if !isRestart(err) {
			return err
		}
	}
}
