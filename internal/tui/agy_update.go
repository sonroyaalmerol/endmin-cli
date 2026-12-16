package tui

import (
	"fmt"
	"os/exec"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

// agyUpdateMsg is what came of /update-agy.
type agyUpdateMsg struct {
	out settings.AgyUpdate
	err error
	// ran says the package manager was run for it already.
	ran bool
}

// updateAgyCommand installs agy, or updates the one there is.
func (a *ui) updateAgyCommand(ran bool) tea.Cmd {
	svc, ctx := a.opts.Config, a.ctx
	if svc == nil {
		return a.configUnavailable()
	}
	if !ran {
		a.notice("info", "installing or updating agy…")
	}
	return tea.Batch(a.commitCmd(), func() tea.Msg {
		out, err := svc.AgyUpdateNow(ctx)
		return agyUpdateMsg{out: out, err: err, ran: ran}
	})
}

func (a *ui) agyUpdated(msg agyUpdateMsg) tea.Cmd {
	out := msg.out
	command := strings.Join(out.Command, " ")
	switch {
	case msg.err != nil:
		a.notice("error", "agy: "+msg.err.Error())
	case out.Package != "" && msg.ran:
		a.notice("success", "agy is at "+out.Before)
		return tea.Batch(a.commitCmd(), a.loadModels())
	case out.Package != "" && command == "":
		a.notice("info", fmt.Sprintf("agy %s came with the package %s; update it the way you installed that", out.Before, out.Package))
	case out.Package != "":
		if strings.Contains(command, " -Syu ") {
			command += "\n\nIt updates the rest of the system too, as Arch does not support updating one package alone."
		}
		a.choose(fmt.Sprintf("agy %s came with the package %s, so only the package manager can update it. Run this in the terminal?\n\n%s", out.Before, out.Package, command),
			[]DialogItem{{ID: "run", Label: "Run it"}, {ID: "no", Label: "Not now"}}, false, func(item DialogItem) tea.Cmd {
				if item.ID != "run" {
					return nil
				}
				// The terminal is its own meanwhile, for a password or a
				// question.
				cmd := exec.Command(out.Command[0], out.Command[1:]...)
				return tea.ExecProcess(cmd, func(err error) tea.Msg {
					if err != nil {
						return agyUpdateMsg{err: fmt.Errorf("%s: %w", out.Command[0], err)}
					}
					return agyPackageMsg{}
				})
			})
		return nil
	case out.Installed:
		text := fmt.Sprintf("installed agy %s at %s", out.After, out.Path)
		if out.Restart {
			text += "; restart endmin to use it"
		}
		a.notice("success", text+". Sign in with /login")
		return tea.Batch(a.commitCmd(), a.loadModels())
	case out.Before == out.After:
		a.notice("success", "agy "+out.After+" is already the latest")
	default:
		a.notice("success", fmt.Sprintf("updated agy from %s to %s; new sessions use it", out.Before, out.After))
		return tea.Batch(a.commitCmd(), a.loadModels())
	}
	return a.commitCmd()
}

// agyPackageMsg says the package manager is done with agy.
type agyPackageMsg struct{}
