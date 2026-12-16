package coding

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/design"
	"path/filepath"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/frontend"
)

// ViolationFrontend is a handoff of frontend work that skips what it must do.
const ViolationFrontend = spec.ViolationCode("frontend")

// frontendProject is the project of a run and the run's task.
func (e *Engine) frontendProject(marker spec.Marker) (frontend.Project, string) {
	task, err := e.store.ReadFile(filepath.Join(e.store.RunDir(marker.ID), "task.md"))
	if err != nil {
		return frontend.Project{}, ""
	}
	cwd, err := e.runCwd(marker.ID)
	if err != nil || strings.TrimSpace(cwd) == "" {
		return frontend.Project{}, ""
	}
	return frontend.Scan(strings.TrimSpace(cwd)), string(task)
}

// frontendAdvice is what a stage is told when its run is about a frontend.
func (e *Engine) frontendAdvice(marker spec.Marker) []string {
	if marker.Stage == workflow.StageExecute {
		e.look.Seen() // what an earlier run left unseen is not this one's
	}
	project, task := e.frontendProject(marker)
	var advice []string
	for _, text := range []string{project.Guidance(task), design.Guidance(task)} {
		if text != "" {
			advice = append(advice, text)
		}
	}
	return advice
}

// frontendGate sends a handoff back when new UI would skip its design, once
// when the plan for it leaves components out, and once when the reviewer did
// not look at the UI that changed.
func (e *Engine) frontendGate(marker spec.Marker, outcome workflow.Outcome, markdown string) []spec.Violation {
	switch {
	case marker.Stage == workflow.StageResearch && outcome == workflow.OutcomeFast:
		if project, task := e.frontendProject(marker); project.Fresh(task) {
			return []spec.Violation{{Code: ViolationFrontend, Detail: "New UI or a redesign is not a fast change: its component library has to be designed and planned first. Use outcome advance."}}
		}
	case marker.Stage == workflow.StagePlan && outcome == workflow.OutcomeAdvance:
		if !e.firstAsk(marker.ID) {
			return nil
		}
		project, task := e.frontendProject(marker)
		if !project.Fresh(task) {
			return nil
		}
		missing := project.Unplanned(markdown)
		if len(missing) == 0 {
			return nil
		}
		return []spec.Violation{{Code: ViolationFrontend, Detail: "The plan does not say what happens with these components: " + strings.Join(missing, ", ") +
			". New UI starts with its component library: name each one in the step that builds it, as provided by a library or component that exists, or as not needed with a reason particular to this project."}}
	case marker.Stage == workflow.StageExecute && outcome == workflow.OutcomeDone:
		if err := e.look.Check(); err != nil {
			return []spec.Violation{{Code: ViolationFrontend, Detail: "You review the result, so look at it yourself: " + strings.ReplaceAll(err.Error(), "\n", "; ") + "."}}
		}
	}
	return nil
}

// firstAsk says whether the plan of a run is checked for the first time, as
// it is sent back for its components only once.
func (e *Engine) firstAsk(runID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.plansChecked == nil {
		e.plansChecked = map[string]bool{}
	}
	first := !e.plansChecked[runID]
	e.plansChecked[runID] = true
	return first
}
