// Package editor opens a draft in the user's external editor.
package editor

import (
	"errors"
	"os"
	"os/exec"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/argv"
)

type Result struct {
	Text string
	Err  error
}

func Edit(text string) tea.Cmd {
	file, err := os.CreateTemp("", "endmin-*.md")
	if err != nil {
		return func() tea.Msg { return Result{Err: err} }
	}
	path := file.Name()
	_, writeErr := file.WriteString(text)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		failure := errors.Join(err, os.Remove(path))
		return func() tea.Msg { return Result{Err: failure} }
	}
	args := Command()
	cmd := exec.Command(args[0], append(args[1:], path)...)
	return tea.ExecProcess(cmd, func(runErr error) tea.Msg {
		var contents []byte
		if runErr == nil {
			contents, runErr = os.ReadFile(path)
		}
		return Result{Text: string(contents), Err: errors.Join(runErr, os.Remove(path))}
	})
}

func Command() []string {
	for _, key := range []string{"VISUAL", "EDITOR"} {
		if value := strings.TrimSpace(os.Getenv(key)); value != "" {
			if args := argv.Split(value); len(args) > 0 {
				return args
			}
		}
	}
	return []string{defaultEditorCommand}
}
