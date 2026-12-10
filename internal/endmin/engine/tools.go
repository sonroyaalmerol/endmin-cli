package engine

import "slices"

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
