//go:build !unix && !windows

package main

// runWithRestart runs the server and restarts it in process when the server
// asks for a restart, because this platform has no way to replace the running
// image.
func runWithRestart(args []string) error {
	for {
		err := run(args)
		if !isRestart(err) {
			return err
		}
	}
}
