package engine

import (
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

var (
	NativeTools       = []string{"read", "edit", "write", "bash", "ls", "grep", "find", "read_file", "glob_files", "grep_search"}
	ResearchWebTools  = []string{"web_enable", "web_search", "fetch_content", "get_search_content", "source_check", "ollama_web_search", "ollama_web_fetch"}
	ResearchListTools = []string{"grep", "find", "ls", "glob_files", "grep_search"}
)

func ToolSets(desc Description) (all, active []string) {
	all = slices.Clone(NativeTools)
	active = slices.Clone(NativeTools)
	for _, spec := range desc.Tools {
		if !slices.Contains(all, spec.Name) {
			all = append(all, spec.Name)
		}
		if spec.DefaultActive == nil || *spec.DefaultActive {
			if !slices.Contains(active, spec.Name) {
				active = append(active, spec.Name)
			}
		}
	}
	for _, name := range ResearchWebTools {
		if !slices.Contains(all, name) {
			all = append(all, name)
		}
	}
	for _, name := range ResearchListTools {
		if !slices.Contains(all, name) {
			all = append(all, name)
		}
	}
	return all, active
}

func StageTools(stage int) []string {
	switch stage {
	case workflow.StageResearch:
		wanted := []string{"read", "read_file", worker.ToolDiscoverWorkerName, ToolWorkflowRead, ToolWorkflowLs, ToolWorkflowGrep}
		wanted = append(wanted, ResearchListTools...)
		wanted = append(wanted, ResearchWebTools...)
		return wanted
	case workflow.StageDesign, workflow.StagePlan:
		wanted := []string{"read", "read_file", ToolWorkflowRead, ToolWorkflowLs, ToolWorkflowGrep}
		wanted = append(wanted, ResearchListTools...)
		return wanted
	case workflow.StageExecute:
		return []string{"bash", "read", "read_file", "glob_files", "grep_search", "ls", "grep", "find", worker.ToolImplementWorkerName, worker.ToolRefineWorkerName, ToolWorkflowRead, ToolWorkflowLs, ToolWorkflowGrep}
	}
	return nil
}
