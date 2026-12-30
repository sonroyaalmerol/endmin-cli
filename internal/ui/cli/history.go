package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/core"
)

const historyEventsUsage = "endmin history events [--type <name>]... [--grep <regexp>] [--offset <n>] [--limit <n>] [--bytes <n>] [--count <field>] [--sum <field>]... [--agent-dir <path>] <session-id>"

const historyUsage = `history commands:
  endmin history sessions [--all] [--cwd <path>] [--agent-dir <path>]
  ` + historyEventsUsage + `
  endmin history runs [--agent-dir <path>]
  endmin history read [--agent-dir <path>] <path>

history reads what past sessions and workflow runs kept without changing it
(--agent-dir, ENDMIN_DIR or ~/.endmin-cli). sessions lists the current project
unless all; events pages one session's events by type, pattern and offset; read
lists a directory or prints a file inside a workflow run.`

func History(args []string) error {
	if len(args) == 0 {
		return errors.New(historyUsage)
	}
	switch args[0] {
	case "sessions":
		return runHistorySessions(args[1:])
	case "events":
		return runHistoryEvents(args[1:])
	case "runs":
		return runHistoryRuns(args[1:])
	case "read":
		return runHistoryRead(args[1:])
	case "help", "-h", "--help":
		return errors.New(historyUsage)
	}
	return fmt.Errorf("history: unknown subcommand %q\n%s", args[0], historyUsage)
}

func runHistorySessions(args []string) error {
	flags, agentDir := Flags("history sessions")
	all := flags.Bool("all", false, "list sessions of every project")
	cwd := flags.String("cwd", "", "project directory, defaults to the current directory")
	if err := Parse(flags, args, 0, "endmin history sessions [--all] [--cwd <path>] [--agent-dir <path>]"); err != nil {
		return err
	}
	q := core.HistoryQuery{Action: "sessions", All: *all}
	if !*all {
		var err error
		if q.Cwd, err = resolvedCwd(*cwd); err != nil {
			return err
		}
	}
	return writeHistory(*agentDir, q)
}

func runHistoryEvents(args []string) error {
	flags, agentDir := Flags("history events")
	var types Strings
	flags.Var(&types, "type", "event type to include; repeat for more")
	grep := flags.String("grep", "", "regular expression the event type or data must match")
	offset := flags.Int("offset", 0, "how many matching events to skip")
	limit := flags.Int("limit", 0, "how many matching events to return")
	bytes := flags.Int("bytes", 0, "most data bytes each event prints")
	count := flags.String("count", "", "group matching events by type or by a dotted JSON data field path")
	var sum Strings
	flags.Var(&sum, "sum", "dotted JSON data field path of a number to add up in each count group; repeat for more")
	if err := Parse(flags, args, 1, historyEventsUsage); err != nil {
		return err
	}
	return writeHistory(*agentDir, core.HistoryQuery{
		Action: "events", Session: flags.Arg(0), Types: types, Grep: *grep, Offset: *offset, Limit: *limit,
		Bytes: *bytes, Count: *count, Sum: sum,
	})
}

func runHistoryRuns(args []string) error {
	flags, agentDir := Flags("history runs")
	if err := Parse(flags, args, 0, "endmin history runs [--agent-dir <path>]"); err != nil {
		return err
	}
	return writeHistory(*agentDir, core.HistoryQuery{Action: "runs"})
}

func runHistoryRead(args []string) error {
	flags, agentDir := Flags("history read")
	if err := Parse(flags, args, 1, "endmin history read [--agent-dir <path>] <path>"); err != nil {
		return err
	}
	return writeHistory(*agentDir, core.HistoryQuery{Action: "read", Path: flags.Arg(0)})
}

func resolvedCwd(value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return os.Getwd()
	}
	return filepath.Abs(trimmed)
}

func writeHistory(agentDir string, q core.HistoryQuery) error {
	dir, err := AgentDir(agentDir)
	if err != nil {
		return err
	}
	text, err := core.RenderHistory(dir, q)
	if err != nil {
		return err
	}
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	_, err = fmt.Fprint(os.Stdout, text)
	return err
}
