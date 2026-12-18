package app

import (
	"fmt"
	"strings"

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
func (a *App) updateAgyCommand(ran bool) Cmd {
	svc, ctx := a.opts.Config, a.ctx
	if svc == nil {
		return a.configUnavailable()
	}
	if !ran {
		a.notice("info", "installing or updating agy…")
	}
	return Batch(func() Msg {
		out, err := svc.AgyUpdateNow(ctx)
		return agyUpdateMsg{out: out, err: err, ran: ran}
	})
}

func (a *App) agyUpdated(msg agyUpdateMsg) Cmd {
	out := msg.out
	command := strings.Join(out.Command, " ")
	switch {
	case msg.err != nil:
		a.notice("error", "agy: "+msg.err.Error())
	case out.Package != "" && command == "":
		a.notice("info", fmt.Sprintf("agy %s came with the package %s; update it the way you installed that", out.Before, out.Package))
	case out.Package != "":
		if strings.Contains(command, " -Syu ") {
			command += "\n\nIt updates the rest of the system too, as Arch does not support updating one package alone."
		}
		a.notice("info", fmt.Sprintf("agy %s came with the package %s, so only the package manager can update it. Run this on the daemon's machine, then /reload:\n\n%s", out.Before, out.Package, command))
		return nil
	case out.Installed:
		text := fmt.Sprintf("installed agy %s at %s", out.After, out.Path)
		if out.Restart {
			text += "; restart endmin to use it"
		}
		a.notice("success", text+". Sign in with /login")
		return a.loadModels()
	case out.Before == out.After:
		a.notice("success", "agy "+out.After+" is already the latest")
	default:
		a.notice("success", fmt.Sprintf("updated agy from %s to %s; new sessions use it", out.Before, out.After))
		return a.loadModels()
	}
	return nil
}
