package workflow

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/snry-agy/internal/mwp/ports"
)

var (
	runFilePattern   = regexp.MustCompile(`^(?:0[1-4]_[a-z]+/output/[^/]+\.md|task\.md|prior\.md|overrides\.md|recovery-\d+\.md)$`)
	scoutFilePattern = regexp.MustCompile(`^scout(?:-[0-9a-f-]{36})?\.md$`)
)

var (
	ResearchWebTools  = []string{"web_enable", "web_search", "fetch_content", "get_search_content", "source_check", "ollama_web_search", "ollama_web_fetch"}
	ResearchListTools = []string{"grep", "find", "ls"}
)

type EntryReader interface {
	CustomEntries(customType string) []json.RawMessage
}

func (s Store) StageReadProblem(cwd string, marker ports.Marker, input string) string {
	raw := strings.TrimPrefix(input, "@")
	candidate := ResolveInput(cwd, raw)
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return ErrReadNotExist
	}
	if ValidStage(marker.Stage) && resolved == canonicalPath(s.ContractPath(marker.Stage)) {
		return ""
	}
	if s.isRunFile(marker.ID, resolved) {
		return ""
	}
	if marker.Stage > 0 && s.insideProject(marker.ID, resolved) {
		return ""
	}
	if ValidStage(marker.Stage) && marker.Stage < StageExecute && s.external(marker.ID, resolved) {
		return ""
	}
	if marker.Stage == StageResearch {
		return ErrReadResearchBlocked
	}
	return ErrReadStageBlocked
}

func (s Store) StageListProblem(cwd string, marker ports.Marker, tool, input string) string {
	target := input
	if target == "" {
		target = cwd
	}
	resolved, err := filepath.EvalSymlinks(ResolveInput(cwd, target))
	if err != nil {
		return ErrReadNotExist
	}
	if !ValidStage(marker.Stage) || marker.Stage != StageResearch {
		return ErrListResearchBlocked
	}
	if !s.external(marker.ID, resolved) {
		return ErrListResearchBlocked
	}
	if tool == "grep" || tool == "find" {
		if project, ok := s.projectRoot(marker.ID); ok && withinDir(project, resolved) {
			return ErrListResearchBlocked
		}
		if withinDir(canonicalPath(s.Workspace()), resolved) {
			return ErrListResearchBlocked
		}
	}
	return ""
}

func (s Store) isRunFile(id, resolved string) bool {
	root := canonicalPath(s.RunDir(id))
	rel, ok := trimDirPrefix(resolved, root)
	if !ok {
		return false
	}
	return runFilePattern.MatchString(filepath.ToSlash(rel))
}

func (s Store) insideProject(id, resolved string) bool {
	project, ok := s.projectRoot(id)
	if !ok {
		return false
	}
	rel, ok := trimDirPrefix(resolved, project)
	if !ok {
		return false
	}
	slashed := filepath.ToSlash(rel)
	return slashed != "" && slashed != ".git" && !strings.HasPrefix(slashed, ".git/")
}

func (s Store) external(id, resolved string) bool {
	project, ok := s.projectRoot(id)
	if !ok {
		return false
	}
	if withinDir(resolved, project) {
		return false
	}
	if withinDir(resolved, canonicalPath(s.Workspace())) {
		return false
	}
	return true
}

func (s Store) projectRoot(id string) (string, bool) {
	raw, err := os.ReadFile(filepath.Join(s.RunDir(id), "cwd.txt"))
	if err != nil {
		return "", false
	}
	cwd := strings.TrimSpace(string(raw))
	if cwd == "" {
		return "", false
	}
	project, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return "", false
	}
	return project, true
}

func withinDir(path, dir string) bool {
	if path == dir {
		return true
	}
	_, ok := trimDirPrefix(path, dir)
	return ok
}

func ResolveInput(cwd, raw string) string {
	if raw == "" {
		return filepath.Clean(cwd)
	}
	if raw == "~" || strings.HasPrefix(raw, "~/") || strings.HasPrefix(raw, "~\\") {
		if home, err := os.UserHomeDir(); err == nil {
			raw = filepath.Join(home, strings.TrimLeft(raw[1:], `/\`))
		}
	}
	if filepath.IsAbs(raw) {
		return filepath.Clean(raw)
	}
	return filepath.Join(cwd, raw)
}

func canonicalPath(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return filepath.Clean(p)
}

func trimDirPrefix(path, dir string) (string, bool) {
	if dir == "/" {
		if !strings.HasPrefix(path, "/") || path == "/" {
			return "", false
		}
		return path[1:], true
	}
	prefix := dir + string(filepath.Separator)
	if !strings.HasPrefix(path, prefix) {
		return "", false
	}
	return path[len(prefix):], true
}

func StageMarker(sess EntryReader) (ports.Marker, bool) {
	entries := sess.CustomEntries(MarkerType)
	type rawMarker struct {
		ID      *string        `json:"id"`
		Stage   *int           `json:"stage"`
		Primary *ports.Current `json:"primary"`
	}
	for _, entrie := range slices.Backward(entries) {
		var m rawMarker
		if err := json.Unmarshal(entrie, &m); err != nil {
			continue
		}
		if m.ID != nil && ValidRunID(*m.ID) && m.Stage != nil && ValidStage(*m.Stage) {
			return ports.Marker{
				ID:      *m.ID,
				Stage:   *m.Stage,
				Primary: m.Primary,
			}, true
		}
	}
	return ports.Marker{}, false
}

func HasWorkerReceipt(sess EntryReader, id, stage string) bool {
	return len(workerArtifacts(sess, id, stage)) > 0
}

func (s Store) HasWorkerReceipt(sess EntryReader, id, stage string) bool {
	return HasWorkerReceipt(sess, id, stage)
}

func (s Store) ResearchInputs(sess EntryReader, id string) []string {
	output := s.StageOutput(id, StageResearch)
	seen := make(map[string]bool)
	out := []string{}
	for _, p := range workerArtifacts(sess, id, "discover") {
		file := filepath.Base(p)
		if !scoutFilePattern.MatchString(file) || p != filepath.Join(output, file) || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

func workerArtifacts(sess EntryReader, id, stage string) []string {
	type receiptData struct {
		RunID    *string `json:"runId"`
		Stage    *string `json:"stage"`
		Artifact *string `json:"artifact"`
		Model    *string `json:"model"`
	}
	var out []string
	for _, raw := range sess.CustomEntries(WorkerReceiptType) {
		var r receiptData
		if err := json.Unmarshal(raw, &r); err != nil {
			continue
		}
		if r.RunID != nil && *r.RunID == id && r.Stage != nil && *r.Stage == stage && r.Artifact != nil && r.Model != nil {
			out = append(out, *r.Artifact)
		}
	}
	return out
}
