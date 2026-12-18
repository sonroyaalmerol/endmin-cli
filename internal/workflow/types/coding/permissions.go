package coding

import (
	"context"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/guidance"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	specpkg "github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/access"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/browser"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/design"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/glossary"
)

// Which tool each stage of a run may use is said here and nowhere else: the
// tools a stage offers and the check every call of a run passes both come
// from this table. A tool it does not name, which can only be one an agent has
// of its own, works only in Execute, where the user approves what it changes.

// gate is what the checks of a call know.
type gate struct {
	e      *Engine
	marker specpkg.Marker
}

var (
	research  = access.In(workflow.StageResearch)
	executing = access.In(workflow.StageExecute)
)

// EveryStage are tools no stage turns off: the user's skills, asking the user,
// and the list of steps the user sees.
var EveryStage = []string{guidance.ReadSkillName, workflow.AskUserTool, workflow.TodoTool, workflow.ReadMoreTool}

var stageAccess = access.Must(access.Rule[gate]{In: executing, Changes: access.Always},
	// A run is under way: another one does not start inside it.
	access.Rule[gate]{Tools: []string{ToolWorkflowStart}, Elsewhere: workflow.ErrRunUnderWay},
	// Reading is checked against what the stage may see.
	access.Rule[gate]{In: access.Every, Tools: []string{"read", "read_file"}, Check: checkRead},
	access.Rule[gate]{In: research | executing, Tools: []string{ToolDiscoverWorkerName}, Check: checkScout, Elsewhere: workflow.ErrWorkerResearchOnly},
	access.Rule[gate]{In: access.Every, Tools: ResearchListTools, Check: checkList},
	access.Rule[gate]{In: research | executing, Tools: ResearchWebTools},
	access.Rule[gate]{In: access.Every, Tools: []string{toolloop.GitInspectToolName}},
	access.Rule[gate]{In: executing, Tools: []string{ToolImplementWorkerName, ToolRefineWorkerName}, Check: checkImplementer, Elsewhere: workflow.ErrImplementWorkerStage, Changes: access.Always, Leaves: executing},
	// The primary model only writes the run's own files; workers write code.
	access.Rule[gate]{In: executing, Tools: []string{"edit", "write", "apply_patch"}, Check: checkWrite, Changes: access.Always, Leaves: executing},
	// The model of a stage runs commands and checks; what they change in the
	// project goes back, as the implementer changes code.
	access.Rule[gate]{In: executing, Tools: []string{"bash", toolloop.GoCheckToolName}, Changes: access.Always},
	// Looking and drawing change nothing in the project; saving does.
	access.Rule[gate]{In: access.Every, Tools: []string{design.Name}, Check: onlyExecuteChanges(writesDesign, workflow.ErrPreExecuteToolBlocked), Changes: writesDesign, Leaves: executing},
	access.Rule[gate]{In: access.Every, Tools: []string{glossary.Name}, Check: onlyExecuteChanges(glossary.Changes, "terms change in the Execute stage: preview works here, so plan the change and make it there"), Changes: glossary.Changes, Leaves: executing},
	access.Rule[gate]{In: access.Every, Tools: append(append([]string{
		ToolWorkflowRead, ToolWorkflowHandoffRead, ToolWorkflowLs, ToolWorkflowGrep, ToolMemoryRead, ToolMemoryWrite, browser.Name,
	}, codeTools...), append(EveryStage, ToolWorkflowCheck, ToolWorkflowEvidence, ToolWorkflowHandoff, ToolWorkflowControl)...)},
)

// changes says whether a call changes something, rather than only looks.
func changes(ev adapter.ToolCallEvent) bool {
	return stageAccess.Changes(access.Call{Tool: ev.ToolName, Input: ev.Input})
}

// StageTools are the tools a stage offers, of those the table names.
func StageTools(stage int) []string { return stageAccess.Offers(stage) }

// decide is what the table says of a call of a run.
func (e *Engine) decide(ctx context.Context, marker specpkg.Marker, ev adapter.ToolCallEvent) (*workflow.Block, map[string]any) {
	d := stageAccess.Decide(ctx, gate{e: e, marker: marker}, access.Call{Stage: marker.Stage, Tool: ev.ToolName, Input: ev.Input})
	switch {
	case d.OK():
		return nil, d.Input
	case d.Refused == "" || d.Refused == workflow.ErrPreExecuteToolBlocked:
		return e.preExecuteBlock(marker, ev.ToolName), nil
	case workflow.IsRefusal(d.Refused):
		return &workflow.Block{Block: true, Reason: e.refusal(marker, ev.ToolName, d.Refused)}, nil
	}
	return &workflow.Block{Block: true, Reason: d.Refused}, nil
}

func onlyExecuteChanges(changes func(map[string]any) bool, why string) access.Check[gate] {
	return func(_ context.Context, _ gate, call access.Call) (string, map[string]any) {
		if call.Stage != workflow.StageExecute && changes(call.Input) {
			return why, nil
		}
		return "", nil
	}
}

// path is the path a call names; none for the project, and ok false when it
// is no text.
func path(input map[string]any) (string, bool) {
	value, given := input["path"]
	if !given {
		return "", true
	}
	text, ok := value.(string)
	return text, ok
}

// checkRead: the file tools of the bridge all come as read, and one without
// a path, such as a search, is about the project.
func checkRead(_ context.Context, g gate, call access.Call) (string, map[string]any) {
	if call.Stage == workflow.StageExecute {
		return "", nil
	}
	target, ok := path(call.Input)
	if !ok {
		return workflow.ErrPreExecuteToolBlocked, nil
	}
	return g.e.store.StageReadProblem(g.e.host.Cwd(), g.marker, target), nil
}

func checkList(_ context.Context, g gate, call access.Call) (string, map[string]any) {
	if call.Stage == workflow.StageExecute {
		return "", nil
	}
	target, ok := path(call.Input)
	if !ok {
		return workflow.ErrPreExecuteToolBlocked, nil
	}
	if call.Stage == workflow.StageResearch {
		return g.e.store.StageListProblem(g.e.host.Cwd(), g.marker, call.Tool, target), nil
	}
	return g.e.store.StageReadProblem(g.e.host.Cwd(), g.marker, target), nil
}

func checkScout(_ context.Context, g gate, call access.Call) (string, map[string]any) {
	block, input := bindStageWorker(g.marker, call.Input)
	if block != nil {
		return block.Reason, nil
	}
	// Research has a budget of scout calls; Execute explores as it needs.
	if call.Stage == workflow.StageResearch {
		return g.e.reserveScoutCall(g.marker.ID), input
	}
	return "", input
}

func checkImplementer(_ context.Context, g gate, call access.Call) (string, map[string]any) {
	reserve := g.e.reserveImplementCall
	if call.Tool == ToolRefineWorkerName {
		reserve = g.e.reserveRefineCall
	}
	if reason := reserve(g.marker.ID); reason != "" {
		return reason, nil
	}
	input := cloneInput(call.Input)
	input["runId"] = g.marker.ID
	return "", input
}

func checkWrite(_ context.Context, g gate, call access.Call) (string, map[string]any) {
	target := ""
	text, ok := call.Input["path"].(string)
	if !ok {
		text, ok = call.Input["file_path"].(string)
	}
	if ok {
		target = workflow.ResolveInput(g.e.host.Cwd(), strings.TrimPrefix(text, "@"))
	}
	if strings.HasPrefix(target, g.e.store.RunDir(g.marker.ID)+"/") {
		return "", nil
	}
	return workflow.ErrExecuteDirectWrite, nil
}
