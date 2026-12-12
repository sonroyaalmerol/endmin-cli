package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

const configUsage = `config commands:
  endmin-cli config ls [--agent-dir <path>]
  endmin-cli config get [--agent-dir <path>] <key>
  endmin-cli config set [--agent-dir <path>] <key> <value>
  endmin-cli config unset [--agent-dir <path>] <key>
  endmin-cli config secret ls [--agent-dir <path>]
  endmin-cli config secret set [--agent-dir <path>] <name>
  endmin-cli config secret rm [--agent-dir <path>] <name>
  endmin-cli config models export [--agent-dir <path>] [file|-]
  endmin-cli config models import [--agent-dir <path>] <file|->
  endmin-cli config import [--force] [--agent-dir <path>]

The settings live in <agent-dir>/settings.db (--agent-dir, ENDMIN_DIR or ~/.endmin-cli).
config set writes a value to the db; the apply column tells whether a running process needs a restart.
secret set reads the value from stdin and never prints it back.
config import copies the legacy model config, keys/ files and environment overrides into the db.`

func runConfig(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New(configUsage)
	}
	switch args[0] {
	case "ls":
		return runConfigLs(args[1:], stdout)
	case "get":
		return runConfigGet(args[1:], stdout)
	case "set":
		return runConfigSet(args[1:], stdout)
	case "unset":
		return runConfigUnset(args[1:], stdout)
	case "secret":
		return runConfigSecret(args[1:], stdin, stdout)
	case "models":
		return runConfigModels(args[1:], stdin, stdout)
	case "import":
		return runConfigImport(args[1:], stdout)
	case "help", "-h", "--help":
		return errors.New(configUsage)
	}
	return fmt.Errorf("config: unknown subcommand %q\n%s", args[0], configUsage)
}

func configFlags(name string) (*flag.FlagSet, *string) {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	return flags, flags.String("agent-dir", "", "agent state directory")
}

func withConfigStore(value string, fn func(*settings.Store) error) (err error) {
	dir, err := resolveAgentDir(value)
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

func runConfigLs(args []string, stdout io.Writer) error {
	flags, agentDir := configFlags("config ls")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("config ls: usage: endmin-cli config ls [--agent-dir <path>]")
	}
	return withConfigStore(*agentDir, func(store *settings.Store) error {
		entries, err := store.Entries()
		if err != nil {
			return err
		}
		if err := writeTable(stdout, []string{"KEY", "VALUE", "SOURCE", "APPLY"}, entryRows(entries)); err != nil {
			return err
		}
		statuses, err := store.SecretStatuses()
		if err != nil {
			return err
		}
		if len(statuses) == 0 {
			return nil
		}
		rows := make([][]string, 0, len(statuses))
		for _, name := range slices.Sorted(maps.Keys(statuses)) {
			rows = append(rows, []string{name, statuses[name]})
		}
		if _, err := fmt.Fprintln(stdout); err != nil {
			return err
		}
		return writeTable(stdout, []string{"SECRET", "STATUS"}, rows)
	})
}

func entryRows(entries []settings.Entry) [][]string {
	rows := make([][]string, 0, len(entries))
	for _, entry := range entries {
		rows = append(rows, []string{entry.Key, displayValue(entry.Value), entry.Source.String(), entry.Apply.String()})
	}
	return rows
}

func writeTable(stdout io.Writer, header []string, rows [][]string) error {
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

func displayValue(value string) string {
	return strings.ReplaceAll(value, "\n", " ")
}

func runConfigGet(args []string, stdout io.Writer) error {
	flags, agentDir := configFlags("config get")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 1 {
		return errors.New("config get: usage: endmin-cli config get [--agent-dir <path>] <key>")
	}
	key := flags.Arg(0)
	return withConfigStore(*agentDir, func(store *settings.Store) error {
		entry, err := store.Get(key)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "%s (%s)\n", displayValue(entry.Value), entry.Source)
		return err
	})
}

func runConfigSet(args []string, stdout io.Writer) error {
	flags, agentDir := configFlags("config set")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 2 {
		return errors.New("config set: usage: endmin-cli config set [--agent-dir <path>] <key> <value>")
	}
	key, value := flags.Arg(0), flags.Arg(1)
	return withConfigStore(*agentDir, func(store *settings.Store) error {
		if err := store.Set(key, value); err != nil {
			return err
		}
		entry, err := store.Get(key)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(stdout, "%s = %s (%s)\n", entry.Key, displayValue(entry.Value), entry.Source); err != nil {
			return err
		}
		if entry.Apply == settings.ApplyRestart {
			_, err = fmt.Fprintln(stdout, "restart required")
		}
		return err
	})
}

func runConfigUnset(args []string, stdout io.Writer) error {
	flags, agentDir := configFlags("config unset")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 1 {
		return errors.New("config unset: usage: endmin-cli config unset [--agent-dir <path>] <key>")
	}
	key := flags.Arg(0)
	return withConfigStore(*agentDir, func(store *settings.Store) error {
		if err := store.Unset(key); err != nil {
			return err
		}
		entry, err := store.Get(key)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "%s = %s (%s)\n", entry.Key, displayValue(entry.Value), entry.Source)
		return err
	})
}

func runConfigSecret(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("config secret: usage: endmin-cli config secret ls|set <name>|rm <name>")
	}
	flags, agentDir := configFlags("config secret")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	rest := flags.Args()
	switch args[0] {
	case "ls":
		if len(rest) != 0 {
			return errors.New("config secret ls: usage: endmin-cli config secret ls [--agent-dir <path>]")
		}
		return withConfigStore(*agentDir, func(store *settings.Store) error {
			statuses, err := store.SecretStatuses()
			if err != nil {
				return err
			}
			rows := make([][]string, 0, len(statuses))
			for _, name := range slices.Sorted(maps.Keys(statuses)) {
				rows = append(rows, []string{name, statuses[name]})
			}
			return writeTable(stdout, []string{"SECRET", "STATUS"}, rows)
		})
	case "set":
		if len(rest) != 1 {
			return errors.New("config secret set: usage: endmin-cli config secret set [--agent-dir <path>] <name>")
		}
		name := rest[0]
		value, err := io.ReadAll(stdin)
		if err != nil {
			return fmt.Errorf("config secret set: read stdin: %w", err)
		}
		return withConfigStore(*agentDir, func(store *settings.Store) error {
			if err := store.SetSecret(name, strings.TrimSpace(string(value))); err != nil {
				return err
			}
			_, hint := store.SecretStatus(name)
			_, err := fmt.Fprintf(stdout, "%s %s\n", name, hint)
			return err
		})
	case "rm":
		if len(rest) != 1 {
			return errors.New("config secret rm: usage: endmin-cli config secret rm [--agent-dir <path>] <name>")
		}
		name := rest[0]
		return withConfigStore(*agentDir, func(store *settings.Store) error {
			if err := store.DeleteSecret(name); err != nil {
				return err
			}
			_, err := fmt.Fprintf(stdout, "%s removed\n", name)
			return err
		})
	case "help", "-h", "--help":
		return errors.New("config secret: usage: endmin-cli config secret ls|set <name>|rm <name>")
	}
	return fmt.Errorf("config secret: unknown subcommand %q", args[0])
}

func runConfigModels(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("config models: usage: endmin-cli config models export|import [--agent-dir <path>] [file|-]")
	}
	flags, agentDir := configFlags("config models")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	rest := flags.Args()
	switch args[0] {
	case "export":
		if len(rest) > 1 {
			return errors.New("config models export: usage: endmin-cli config models export [--agent-dir <path>] [file|-]")
		}
		target := "-"
		if len(rest) == 1 {
			target = rest[0]
		}
		return withConfigStore(*agentDir, func(store *settings.Store) error {
			doc, err := store.ModelConfigDoc()
			if err != nil {
				return err
			}
			if strings.TrimSpace(string(doc)) == "" {
				doc = []byte("{}\n")
			}
			if target == "-" {
				_, err := stdout.Write(doc)
				return err
			}
			if err := os.WriteFile(target, doc, 0o600); err != nil {
				return fmt.Errorf("config models export: %s: %w", target, err)
			}
			return nil
		})
	case "import":
		if len(rest) != 1 {
			return errors.New("config models import: usage: endmin-cli config models import [--agent-dir <path>] <file|->")
		}
		source := rest[0]
		var raw []byte
		if source == "-" {
			data, err := io.ReadAll(stdin)
			if err != nil {
				return fmt.Errorf("config models import: read stdin: %w", err)
			}
			raw = data
		} else {
			data, err := os.ReadFile(filepath.Clean(source))
			if err != nil {
				return fmt.Errorf("config models import: %w", err)
			}
			raw = data
		}
		return withConfigStore(*agentDir, func(store *settings.Store) error {
			if err := store.SetModelConfig(raw); err != nil {
				return err
			}
			_, err := fmt.Fprintln(stdout, "model config imported")
			return err
		})
	case "help", "-h", "--help":
		return errors.New("config models: usage: endmin-cli config models export|import [--agent-dir <path>] [file|-]")
	}
	return fmt.Errorf("config models: unknown subcommand %q", args[0])
}

func runConfigImport(args []string, stdout io.Writer) (err error) {
	flags, agentDir := configFlags("config import")
	force := flags.Bool("force", false, "overwrite existing settings")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("config import: usage: endmin-cli config import [--force] [--agent-dir <path>]")
	}
	dir, err := resolveAgentDir(*agentDir)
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
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	report, err := store.MigrateLegacy(context.Background(), settings.Legacy{AgentDir: dir, Env: os.Getenv, Logger: logger}, *force)
	if err != nil {
		return err
	}
	for _, item := range report.Imported {
		if _, err := fmt.Fprintf(stdout, "imported %s\n", item); err != nil {
			return err
		}
	}
	for _, item := range report.Skipped {
		if _, err := fmt.Fprintf(stdout, "skipped %s\n", item); err != nil {
			return err
		}
	}
	return nil
}
