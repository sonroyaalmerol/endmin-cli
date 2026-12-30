// Package cli holds the subcommands that work on the agent directory without a
// daemon: config, mem, metrics and workflow.
package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

type Strings []string

func (s *Strings) String() string {
	return strings.Join(*s, ",")
}

func (s *Strings) Set(value string) error {
	*s = append(*s, value)
	return nil
}

func Flags(name string) (*flag.FlagSet, *string) {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	return flags, flags.String("agent-dir", "", "agent state directory")
}

// Parse reads flags and what follows them, which must be count arguments.
func Parse(flags *flag.FlagSet, args []string, count int, usage string) error {
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != count {
		return fmt.Errorf("%s: usage: %s", flags.Name(), usage)
	}
	return nil
}

func WithStore(value string, fn func(*settings.Store) error) (err error) {
	dir, err := AgentDir(value)
	if err != nil {
		return err
	}
	store, err := settings.Open(dir)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, store.Close())
	}()
	return fn(store)
}

func WriteTable(stdout io.Writer, header []string, rows [][]string) error {
	writer := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(writer, strings.Join(header, "\t")); err != nil {
		return err
	}
	for _, row := range rows {
		if _, err := fmt.Fprintln(writer, strings.Join(row, "\t")); err != nil {
			return err
		}
	}
	return writer.Flush()
}

func AgentDir(value string) (string, error) {
	dir := strings.TrimSpace(value)
	if dir == "" {
		def, err := core.DefaultAgentDir()
		if err != nil {
			return "", err
		}
		dir = def
	}
	return filepath.Abs(dir)
}
