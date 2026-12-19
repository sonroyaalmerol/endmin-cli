package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

// Sessions from before the daemon kept runs are files of blocks. They can
// still be resumed, and go on as a run of the daemon.

const (
	savedBlockLimit = 300
	inUseSuffix     = " (open)"
)

type savedBlock struct {
	Kind  string      `json:"kind"`
	Text  string      `json:"text,omitempty"`
	Level string      `json:"level,omitempty"`
	Model string      `json:"model,omitempty"`
	Tool  *ToolCall   `json:"tool,omitempty"`
	Plan  []PlanEntry `json:"plan,omitempty"`
}

type savedCheckpoint struct {
	Checkpoint core.Checkpoint `json:"checkpoint"`
	Model      string          `json:"model,omitempty"`
	Effort     string          `json:"effort,omitempty"`
	Pinned     string          `json:"pinned,omitempty"`
}

func (a *App) takePickPrompt() string {
	prompt := a.pickPrompt
	a.pickPrompt = ""
	return prompt
}

func (a *App) initialResume() Cmd {
	if a.opts.Run != "" {
		return a.restoreRunID(a.opts.Run)
	}
	if a.opts.Resume {
		a.openResumeSelector(false)
		return nil
	}
	if !a.opts.Continue {
		return nil
	}
	if live := a.liveRuns(a.opts.Cwd, false); len(live) > 0 {
		return a.attachRun(live[0].RunID)
	}
	if stored := a.storedRuns(a.opts.Cwd, false); len(stored) > 0 {
		return a.restoreRun(stored[0])
	}
	if a.opts.Sessions != nil {
		latest, err := a.opts.Sessions.Latest(a.opts.Cwd)
		if err != nil {
			a.notice("error", "resume: "+err.Error())
			return nil
		}
		if latest != nil {
			return a.resumeFrom(latest.Path)
		}
	}
	a.notice("info", "no previous session; starting new")
	return nil
}

// readSession reads a saved session and lets go of its file.
func readSession(store *settings.SessionStore, path string) (settings.SessionLog, error) {
	journal, log, err := store.Open(path)
	if err != nil {
		return log, err
	}
	return log, journal.Close(log.Clean)
}

func (a *App) resumeFrom(path string) Cmd {
	if a.opts.Sessions == nil {
		return nil
	}
	log, err := readSession(a.opts.Sessions, path)
	if err != nil {
		if errors.Is(err, settings.ErrSessionInUse) {
			err = errors.New("the session is open in another endmin-cli")
		}
		a.notice("error", "resume: "+err.Error())
		return nil
	}
	if cwd := log.Header.Cwd; cwd != "" {
		if info, err := os.Stat(cwd); err != nil || !info.IsDir() {
			a.notice("error", "the session's folder is gone: "+cwd)
			return nil
		}
	}
	var saved savedCheckpoint
	if len(log.Checkpoint) > 0 {
		if err := json.Unmarshal(log.Checkpoint, &saved); err != nil {
			a.notice("warning", "session checkpoint ignored: "+err.Error())
			saved = savedCheckpoint{}
		}
	}
	closeCmd := a.closeRunCmd()
	a.resetSession()
	a.tr.Clear()
	a.enter(log.Header.Cwd, log.Header.AddDirs)
	a.sessionName, a.pendingName = log.Header.Title, log.Header.Title
	// The --model of a frontend that was started to resume wins.
	a.pinned = a.opts.Pin
	a.opts.Pin = ""
	if a.pinned == "" {
		a.pinned = saved.Pinned
	}
	switch {
	case a.pinned != "":
		a.model, a.primary = a.pinned, a.pinned
	case saved.Model != "":
		a.model = saved.Model
		if a.primary == "" {
			a.primary = saved.Model
		}
	}
	if saved.Effort != "" {
		a.effort = saved.Effort
	}
	a.restoreBlocks(log.Blocks, path)
	a.workflow = core.NormalizeType(saved.Checkpoint.WorkflowType)
	return Batch(closeCmd, a.startTask(core.Task{
		Cwd: a.opts.Cwd, AddDirs: a.opts.AddDirs, Model: a.primary, Pin: a.pinned, Effort: a.effort,
		Resume: &core.Resume{
			SessionID: saved.Checkpoint.SessionID, Entries: saved.Checkpoint.Entries,
			Interrupted: log.Interrupted, WorkflowType: saved.Checkpoint.WorkflowType,
		},
	}), a.loadFiles())
}

func (a *App) restoreBlocks(raws []json.RawMessage, path string) {
	if skipped := len(raws) - savedBlockLimit; skipped > 0 {
		a.tr.PushNotice("", fmt.Sprintf("… %d earlier blocks in %s", skipped, path))
		raws = raws[skipped:]
	}
	for _, raw := range raws {
		var saved savedBlock
		if err := json.Unmarshal(raw, &saved); err != nil {
			continue
		}
		a.tr.SetModelContext(saved.Model, a.primary)
		switch saved.Kind {
		case "user":
			a.tr.PushUser(saved.Text)
		case "assistant":
			a.tr.PushAssistant(saved.Text)
		case "thinking":
			a.tr.AppendThinking(saved.Text)
		case "tool":
			if saved.Tool != nil {
				a.tr.ApplyTool(*saved.Tool, time.Time{})
			}
		case "plan":
			a.tr.ApplyPlan(saved.Plan)
		default:
			if name, ok := strings.CutPrefix(saved.Text, "── Stage: "); ok {
				a.tr.PushBanner(name)
			} else {
				a.tr.PushNotice(saved.Level, saved.Text)
			}
		}
		a.tr.FinishTurn()
	}
	a.tr.EndUnfinished(a.currentTime())
	a.tr.SetModelContext(a.model, a.primary)
}

func (a *App) resetSession() {
	a.closeDone()
	a.ctx, a.cancel = context.WithCancel(a.parent)
	a.gen++
	a.forgetRun()
	a.pick, a.askSpec = pickState{}, askHooks{}
	a.overlay.Clear()
	a.permPrompt, a.prompts, a.uiActive = nil, nil, nil
	a.stage = ""
	a.statuses, a.widgets = map[string]string{}, map[string][]string{}
	a.resetWorkflow()
	a.sessionName, a.pendingName = "", ""
	a.resetAccounts()
	a.invalidateSkills()
}

func (a *App) resetAccounts() {
	var errs []error
	for _, provider := range slices.Sorted(maps.Keys(a.accountChoice)) {
		if err := a.useBackendAccount(provider, ""); err != nil {
			errs = append(errs, err)
		}
	}
	a.accountChoice = map[string]string{}
	if err := errors.Join(errs...); err != nil {
		a.notice(levelError, accountsPrefix+err.Error())
	}
}

func (a *App) openResumeSelector(all bool) {
	var infos []settings.SessionInfo
	if a.opts.Sessions != nil {
		var err error
		if infos, err = a.opts.Sessions.List(a.opts.Cwd, all); err != nil {
			a.notice("error", "resume: "+err.Error())
			return
		}
	}
	live, stored := a.liveRuns(a.opts.Cwd, all), a.storedRuns(a.opts.Cwd, all)
	items := make([]DialogItem, 0, len(live)+len(stored)+len(infos))
	for _, state := range live {
		items = append(items, DialogItem{ID: liveRunPrefix + state.RunID, Label: liveRunLabel(state)})
	}
	for _, run := range stored {
		items = append(items, DialogItem{ID: storedRunPrefix + run.ID, Label: storedRunLabel(run)})
	}
	for _, info := range infos {
		label := sessionLabel(info)
		if info.InUse {
			label += inUseSuffix
		}
		items = append(items, DialogItem{ID: info.Path, Label: label})
	}
	if len(items) == 0 && !all {
		a.notice("info", "no sessions")
		return
	}
	title := "Resume session"
	if all {
		title += " " + everywhere
	}
	a.overlay.Clear()
	a.overlay.Push(NewSelector(dialogResume, title, items, true))
}

const everywhere = "(all folders)"

func (a *App) toggleResumeScope() {
	if sel := a.topSelector(); sel != nil {
		a.openResumeSelector(!strings.HasSuffix(sel.Title(), everywhere))
	}
}

func sessionLabel(info settings.SessionInfo) string {
	title := strings.TrimSpace(info.Title)
	if title == "" {
		title = "untitled"
	}
	return strings.Join([]string{title, relativeTime(info.Modified), info.Cwd}, " · ")
}

func relativeTime(at time.Time) string {
	if at.IsZero() {
		return "unknown"
	}
	elapsed := time.Since(at)
	switch {
	case elapsed < time.Minute:
		return "just now"
	case elapsed < time.Hour:
		return fmt.Sprintf("%dm ago", int(elapsed.Minutes()))
	case elapsed < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(elapsed.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(elapsed.Hours()/24))
	}
}

type queueRestoredMsg struct{ queue core.Queue }

func (a *App) applyQueue(q core.Queue) {
	a.pending = nil
	for _, text := range q.Steering {
		a.pending = append(a.pending, pendingInput{text: text, kind: pendingSteer})
	}
	for _, text := range q.FollowUp {
		a.pending = append(a.pending, pendingInput{text: text, kind: pendingFollow})
	}
}

// restoreQueue gives what was not sent yet back to the composer.
func (a *App) restoreQueue(q core.Queue) {
	a.pending = nil
	if text := q.Text(); text != "" {
		a.effect(view.Draft, "before", text)
	}
}

func (a *App) clearQueueCmd() Cmd {
	run, ctx := a.run, a.ctx
	if run == nil {
		var q core.Queue
		for _, item := range a.pending {
			q.FollowUp = append(q.FollowUp, item.text)
		}
		return func() Msg { return queueRestoredMsg{queue: q} }
	}
	return func() Msg {
		q, err := run.ClearQueue(ctx)
		if err != nil {
			return actionErrMsg{op: "restore queue", err: err}
		}
		return queueRestoredMsg{queue: q}
	}
}
