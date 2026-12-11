package workflow

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

const ToolDiscoverWorker = "discover_worker"

var mutatingTools = []string{"bash", "write", "edit", "edit_file", "write_file", "apply_patch"}

type guidanceError struct {
	sentinel error
	text     string
}

func (e *guidanceError) Error() string { return e.text }

func (e *guidanceError) Unwrap() error { return e.sentinel }

func StageName(stage int) string {
	if !ValidStage(stage) {
		return "this stage"
	}
	return Stages[stage].Label
}

func SortedTools(allowed []string) []string {
	out := slices.Clone(allowed)
	slices.Sort(out)
	return slices.Compact(out)
}

func render(reason, stage string, allowed []string, next string) string {
	head := strings.TrimSuffix(strings.TrimSpace(reason), ".")
	if head == "" {
		head = "That call is not allowed here"
	}
	text := fmt.Sprintf("%s. In %s use: %s.", head, stage, strings.Join(SortedTools(allowed), ", "))
	if next != "" {
		text += " Next: " + next + "."
	}
	return text
}

func Guidance(sentinel error, stage, reason string, allowed []string, next string) error {
	if sentinel == nil {
		sentinel = errors.New("refused")
	}
	return &guidanceError{sentinel: sentinel, text: render(reason, stage, allowed, next)}
}

func RefusalText(reason, stage string, allowed []string, next string) string {
	return render(reason, stage, allowed, next)
}

var refusalReasons = []string{ErrReadResearchBlocked, ErrReadStageBlocked, ErrListResearchBlocked, ErrPreExecuteToolBlocked}

func IsRefusal(reason string) bool {
	return slices.ContainsFunc(refusalReasons, func(sentinel string) bool {
		return strings.HasPrefix(reason, sentinel)
	})
}

func NextStep(tool string, stage int, allowed []string) string {
	if slices.Contains(mutatingTools, tool) {
		return NextExecuteWrites
	}
	switch stage {
	case StageResearch:
		if slices.Contains(allowed, ToolDiscoverWorker) {
			return NextDiscover
		}
		return NextResearchOutside
	case StageDesign, StagePlan:
		return NextResearchHandoff
	}
	return NextResearchHandoff
}

func NextRunFiles(runID string) string {
	if runID == "" {
		return NextResearchHandoff
	}
	return fmt.Sprintf(NextRunFilesFmt, runID)
}
