package app

import (
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/memory/hindsight"
)

const (
	hindsightUsage = "usage: /hindsight [list|on <id>|off <id>|warn <id>|refuse <id>|rm <id>]"
	hindsightHint  = 80
)

func (a *App) hindsightCommand(arg string) Cmd {
	if a.opts.AgentDir == "" {
		a.notice("warning", "hindsight rules are unavailable in this session")
		return nil
	}
	repo, err := memory.ResolveRepoID(a.ctx, a.opts.Cwd)
	if err != nil {
		repo = memory.RepoIdentity{}
	}
	engine, err := hindsight.Open(a.opts.AgentDir, repo.ID)
	if err != nil {
		a.notice("warning", err.Error())
		return nil
	}
	fields := strings.Fields(arg)
	if len(fields) == 0 || len(fields) == 1 && fields[0] == "list" {
		rules := engine.Rules()
		if len(rules) == 0 {
			a.notice("info", "no hindsight rules yet")
			return nil
		}
		rows := make([]blockRow, 0, len(rules))
		for _, rule := range rules {
			value := fmt.Sprintf("%s %s %s %d/%d – %s",
				rule.Tool, rule.Action, onOff(rule.Enabled), rule.Hits, rule.Helped, base.ClipRunes(rule.Hint, hindsightHint))
			rows = append(rows, blockRow{label: rule.ID, value: strings.TrimSpace(value), good: rule.Enabled})
		}
		a.tr.PushTable("Hindsight rules", rows)
		return nil
	}
	if len(fields) != 2 {
		a.notice("warning", hindsightUsage)
		return nil
	}
	id, verb := fields[1], fields[0]
	switch verb {
	case "on", "off", "warn", "refuse":
		action := ""
		if verb == "warn" || verb == "refuse" {
			action = verb
		}
		if err := engine.Set(id, verb != "off", action); err != nil {
			a.notice("warning", err.Error())
			return nil
		}
		done := "enabled"
		switch verb {
		case "off":
			done = "disabled"
		case "warn", "refuse":
			done = "set to " + verb
		}
		a.notice("info", "hindsight rule "+id+" "+done)
	case "rm":
		if err := engine.Delete(id); err != nil {
			a.notice("warning", err.Error())
			return nil
		}
		a.notice("info", "hindsight rule "+id+" removed")
	default:
		a.notice("warning", hindsightUsage)
	}
	return nil
}
