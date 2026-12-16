package tui

import (
	"fmt"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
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

// applyWorkflow records the type the session runs. The stage, status lines
// and widgets belonged to the type before it.
func (a *ui) applyWorkflow(info workflowUpdateData) {
	if info.Name != a.workflow {
		a.stage = ""
		a.statuses = map[string]string{}
		a.widgets = map[string][]string{}
	}
	a.workflow = info.Name
}

// resetWorkflow returns to the type a new session starts in.
func (a *ui) resetWorkflow() {
	a.workflowPick = ""
	a.workflow = core.NormalizeType(a.settingValue("default.workflow"))
}

// pickWorkflow chooses the type of the session not started yet, by name or
// from a list.
func (a *ui) pickWorkflow(name string) tea.Cmd {
	if name == "" {
		types := core.Types()
		items := make([]DialogItem, 0, len(types))
		for _, t := range types {
			items = append(items, DialogItem{ID: t.Name, Label: core.TypeLabel(t, a.workflow)})
		}
		sel := NewSelector(&a.st, dialogWorkflow, questionTitle, items, false)
		sel.SetBody(workflowTitle)
		sel.SetNumbered(true)
		sel.SetHint(QuestionHint)
		a.overlay.Push(sel)
		sel.SetCursorID(a.workflow)
		return nil
	}
	t, err := core.LookupType(name)
	if err != nil {
		a.notice("error", err.Error())
		return a.commitCmd()
	}
	a.workflow, a.workflowPick = t.Name, t.Name
	a.notice("info", fmt.Sprintf(workflowPickedFmt, t.Title))
	return a.commitCmd()
}

// workflowTitleOf is how the type named name is shown to people.
func workflowTitleOf(name string) string {
	if t, err := core.LookupType(name); err == nil {
		return t.Title
	}
	return name
}

// workflowBadge names the workflow type. Ops works on live systems, so it
// stands out from the others.
func (f footerState) workflowBadge(st Styles) string {
	if f.workflow == "" {
		return ""
	}
	return f.workflowStyle(st).Bold(true).Render(workflowMark + workflowTitleOf(f.workflow))
}

func (f footerState) workflowStyle(st Styles) lipgloss.Style {
	if f.workflow == opsWorkflow {
		return st.Footer.Warning
	}
	return st.Base.Accent
}
