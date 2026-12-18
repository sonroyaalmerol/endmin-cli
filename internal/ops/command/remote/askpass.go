package remote

import (
	"fmt"
	"io"
	"os"
)

const (
	// AskpassSubcommand is the endmin-cli subcommand ssh runs as its askpass
	// program.
	AskpassSubcommand = "askpass"
	// AskpassEnv carries the password from the executor to the askpass
	// program through ssh's environment, never its arguments.
	AskpassEnv = "ENDMIN_ASKPASS"
)

// RunAskpass is the askpass program: it prints the password the executor
// put in its environment, for ssh to read. ssh passes the prompt as the only
// argument; it is not needed.
func RunAskpass(out io.Writer) error {
	password, ok := os.LookupEnv(AskpassEnv)
	if !ok {
		return fmt.Errorf("askpass: %s is not set; this program is run by ssh for endmin-cli", AskpassEnv)
	}
	_, err := fmt.Fprintln(out, password)
	return err
}
