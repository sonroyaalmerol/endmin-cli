package app

import (
	"cmp"
	"fmt"

	"github.com/sonroyaalmerol/endmin-cli/core"
)

// The workflow type decides which tools and rules a session works under, so
// the footer always names it: the one the session runs, or before the first
// message the one it will start in.

const (
	dialogWorkflow      = "workflow"
	workflowTitle       = "Switch to which workflow?"
	workflowMark        = "◆ "
	workflowPickedFmt   = "The next message starts in the %s workflow."
	switchWorkflowSlash = "/" + core.CmdSwitchWorkflow
	switchWorkflowDesc  = "switch between workflows, such as coding and ops"
	secretsSlash        = "/" + core.CmdSecrets
	secretsDesc         = "review what is hidden from the models and change it"
	instructionsSlash   = "/" + core.CmdInstructions
	instructionsDesc    = "edit your standing instructions, or whether this repository's own are followed"
	memorySlash         = "/" + core.CmdMemory
	memoryDesc          = "see what the models remember, and remove it"
	skillsSlash         = "/" + core.CmdSkills
	skillsDesc          = "add skills from GitHub, update or remove them"
	undoSlash           = "/" + core.CmdUndo
	undoDesc            = "undo the file changes made for your last message"
	redoSlash           = "/" + core.CmdRedo
	redoDesc            = "bring back what /undo undid"
	changesSlash        = "/" + core.CmdChanges
	changesDesc         = "show the file changes made for your last message"
	awaySlash           = "/" + core.CmdAway
	awayDesc            = "leave: the model answers for you until you run it again"
	gitInitSlash        = "/" + core.CmdGitInit
	gitInitDesc         = "make this folder a Git repository, with the history recorded so far"
	opsWorkflow         = "ops"
)

// workflowUpdateData mirrors core.WorkflowInfo.
type workflowUpdateData = core.WorkflowInfo

// applyWorkflow drops the status lines and widgets of the type before.
func (a *App) applyWorkflow(info workflowUpdateData) {
	if info.Name != a.widgetsOf {
		a.statuses = map[string]string{}
		a.widgets = map[string][]string{}
	}
	a.widgetsOf = info.Name
}

// resetWorkflow returns to the type a new session starts in.
func (a *App) resetWorkflow() {
	a.workflowPick = ""
}

// workflowName is the type the run works in, or else the one the next
// session starts in.
func (a *App) workflowName() string {
	if a.run != nil {
		if name := a.activity().Workflow; name != "" {
			return name
		}
	}
	return cmp.Or(a.workflowPick, core.NormalizeType(a.settingValue("default.workflow")))
}

// stage is the stage the run is at, when its type has stages.
func (a *App) stage() string {
	if a.run == nil {
		return ""
	}
	return a.activity().Stage
}

// pickWorkflow chooses the type of the session not started yet, by name or
// from a list.
func (a *App) pickWorkflow(name string) Cmd {
	if name == "" {
		types := core.Types()
		items := make([]DialogItem, 0, len(types))
		for _, t := range types {
			items = append(items, DialogItem{ID: t.Name, Label: core.TypeLabel(t, a.workflowName())})
		}
		sel := NewSelector(dialogWorkflow, questionTitle, items, false)
		sel.SetBody(workflowTitle)
		sel.SetNumbered(true)
		a.overlay.Push(sel)
		sel.SetCursorID(a.workflowName())
		return nil
	}
	t, err := core.LookupType(name)
	if err != nil {
		a.notice("error", err.Error())
		return nil
	}
	a.workflowPick = t.Name
	a.notice("info", fmt.Sprintf(workflowPickedFmt, t.Title))
	return nil
}

// workflowTitleOf is how the type named name is shown to people.
func workflowTitleOf(name string) string {
	if t, err := core.LookupType(name); err == nil {
		return t.Title
	}
	return name
}
