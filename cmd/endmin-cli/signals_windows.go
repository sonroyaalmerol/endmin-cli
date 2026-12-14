//go:build windows

package main

import "os"

// serveSignals are the signals that stop the JSON-RPC server. Windows only
// delivers os.Interrupt (Ctrl-C / Ctrl-Break); there is no SIGTERM or SIGHUP.
func serveSignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}

// tuiSignals are the signals that stop the terminal UI. Ctrl-C stays with the
// UI as an in-app cancel, so shutdown relies on its own key bindings.
func tuiSignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}

// bridgeSignals stop the bridge subcommand.
func bridgeSignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}
