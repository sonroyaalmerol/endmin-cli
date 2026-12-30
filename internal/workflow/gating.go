package workflow

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

var (
	runFilePattern       = regexp.MustCompile(`^(?:\d\d_[a-z0-9_-]+/output/[^/]+\.md|task\.md|overrides\.md|earlier-run\.md|fast-stop\.md|recovery-\d+\.md)$`)
	implementFilePattern = regexp.MustCompile(`^implement(?:-[0-9a-f-]{36})?\.md$`)
	scoutFilePattern     = regexp.MustCompile(`^scout(?:-[0-9a-f-]{36})?\.md$`)
)

// researching says whether the stage is coding's Research, which reads more
// widely than the stages after it.
func (s Store) researching(marker spec.Marker) bool {
	return s.stages() == Coding && marker.Stage == StageResearch
}

// missing is a refusal without its pointer to mem_handoff_get for a workflow
// other than coding: that tool knows coding's stages only.
func (s Store) missing(text string) string {
	if head, _, ok := strings.Cut(text, ", or "); ok && s.stages() != Coding {
		return head + "."
	}
	return text
}

type EntryReader interface {
	CustomEntries(customType string) []json.RawMessage
}

func (s Store) StageReadProblem(cwd string, marker spec.Marker, input string) string {
	raw := strings.TrimPrefix(input, "@")
	candidate := ResolveInput(cwd, raw)
	if s.virtual(candidate) {
		if s.virtualDir(candidate) {
			return s.virtualListProblem(marker, candidate)
		}
		return s.virtualReadProblem(marker, candidate)
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return s.missingText(marker, candidate)
	}
	if s.stages().Valid(marker.Stage) && resolved == fspath.ResolveLenient(s.ContractPath(marker.Stage)) {
		return ""
	}
	if s.isRunFile(marker.ID, resolved) {
		return ""
	}
	if s.insideProject(marker.ID, resolved) {
		return ""
	}
	if s.stages().Valid(marker.Stage) && !s.stages().Stages[marker.Stage].Builds && s.external(marker.ID, resolved) {
		return ""
	}
	if s.researching(marker) {
		return ErrReadResearchBlocked
	}
	return ErrReadStageBlocked
}

func (s Store) StageListProblem(cwd string, marker spec.Marker, tool, input string) string {
	target := input
	if target == "" {
		target = cwd
	}
	target = ResolveInput(cwd, target)
	if s.virtual(target) {
		return s.virtualListProblem(marker, target)
	}
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil {
		return s.missingText(marker, target)
	}
	if !s.researching(marker) {
		return ErrReadStageBlocked
	}
	if s.insideProject(marker.ID, resolved) {
		return ""
	}
	if !s.external(marker.ID, resolved) {
		return ErrListResearchBlocked
	}
	if tool == "grep" || tool == "find" {
		if project, ok := s.projectRoot(marker.ID); ok && fspath.Within(resolved, project) {
			return ErrListResearchBlocked
		}
		if fspath.Within(resolved, fspath.ResolveLenient(s.Workspace())) {
			return ErrListResearchBlocked
		}
	}
	return ""
}

func (s Store) VirtualReadProblem(cwd string, marker spec.Marker, path string) string {
	if err := s.ready(); err != nil {
		return err.Error()
	}
	raw := strings.TrimPrefix(strings.TrimSpace(path), "@")
	candidate := ResolveInput(cwd, raw)
	if !s.virtual(candidate) {
		return s.missing(ErrReadNotExist)
	}
	return s.virtualReadProblem(marker, candidate)
}

func (s Store) missingText(marker spec.Marker, candidate string) string {
	project, ok := s.projectRoot(marker.ID)
	if !ok {
		return s.missing(ErrReadNotExist)
	}
	resolved := fspath.ResolveLenient(candidate)
	if resolved == project {
		resolved = filepath.Join(project, ".")
	}
	rel, inside := fspath.Rel(project, resolved)
	if !inside || rel == "" {
		return s.missing(ErrReadNotExist)
	}
	slashed := filepath.ToSlash(rel)
	text := fmt.Sprintf(s.missing(ErrRunNotExistFmt), slashed)
	if s.researching(marker) {
		text = fmt.Sprintf(ErrWorkspaceNotExistFmt, slashed)
	}
	dir, names := fspath.Nearest(resolved, func(dir string) bool { return fspath.Within(project, dir) })
	if names == "" {
		return text
	}
	rel, _ = fspath.Rel(project, dir)
	return text + " " + fmt.Sprintf(fspath.NearestFmt, cmp.Or(rel, "."), names)
}

func (s Store) virtual(candidate string) bool {
	return s.FS != nil && s.FS.Contains(candidate)
}

func (s Store) virtualDir(candidate string) bool {
	key, ok := s.virtualRel(candidate)
	if !ok {
		return false
	}
	info, err := s.virtualStat(key)
	return err == nil && info.IsDir()
}

func (s Store) virtualReadProblem(marker spec.Marker, candidate string) string {
	key, ok := s.virtualRel(candidate)
	if !ok {
		return s.missing(ErrReadNotExist)
	}
	if _, err := s.virtualStat(key); err != nil {
		return s.missing(ErrReadNotExist)
	}
	if s.stages().Valid(marker.Stage) {
		if contract, ok := s.virtualRel(s.ContractPath(marker.Stage)); ok && key == contract {
			return ""
		}
	}
	if s.isRunKey(marker.ID, key) {
		return ""
	}
	if s.virtualRunKey(marker.ID, key) {
		return s.missing(ErrReadRunBookkeeping)
	}
	if s.researching(marker) {
		return ErrReadResearchBlocked
	}
	return ErrReadStageBlocked
}

func (s Store) virtualListProblem(marker spec.Marker, candidate string) string {
	key, ok := s.virtualRel(candidate)
	if !ok {
		return s.missing(ErrReadNotExist)
	}
	if _, err := s.virtualStat(key); err != nil {
		return s.missing(ErrReadNotExist)
	}
	if s.virtualRunKey(marker.ID, key) || s.virtualStagesKey(key) {
		return ""
	}
	if s.researching(marker) {
		return ErrListResearchBlocked
	}
	return ErrReadStageBlocked
}

func (s Store) virtualStagesKey(key string) bool {
	return key == "stages" || strings.HasPrefix(key, "stages/")
}

func (s Store) virtualRunKey(id, key string) bool {
	if !ValidRunID(id) {
		return false
	}
	root := "runs/" + id
	return key == root || strings.HasPrefix(key, root+"/")
}

func (s Store) virtualStat(key string) (fs.FileInfo, error) {
	if key == "" {
		key = "."
	}
	return s.FS.Stat(key)
}

func (s Store) virtualRel(path string) (string, bool) {
	if s.FS == nil {
		return "", false
	}
	return s.FS.Rel(path)
}

func (s Store) isRunKey(id, key string) bool {
	rel, ok := strings.CutPrefix(key, "runs/"+id+"/")
	if !ok || !ValidRunID(id) {
		return false
	}
	return runFilePattern.MatchString(rel)
}

func (s Store) isRunFile(id, resolved string) bool {
	root := fspath.ResolveLenient(s.RunDir(id))
	rel, ok := fspath.Rel(root, resolved)
	if !ok || rel == "" {
		return false
	}
	return runFilePattern.MatchString(filepath.ToSlash(rel))
}

func (s Store) insideProject(id, resolved string) bool {
	project, ok := s.projectRoot(id)
	if !ok {
		return false
	}
	if resolved == project {
		return true
	}
	rel, ok := fspath.Rel(project, resolved)
	if !ok || rel == "" {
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
	if fspath.Within(project, resolved) {
		return false
	}
	if fspath.Within(fspath.ResolveLenient(s.Workspace()), resolved) {
		return false
	}
	return true
}

func (s Store) projectRoot(id string) (string, bool) {
	raw, err := s.ReadFile(filepath.Join(s.RunDir(id), "cwd.txt"))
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

func ResolveInput(cwd, raw string) string {
	if raw == "" {
		return filepath.Clean(cwd)
	}
	raw = fspath.ExpandHome(raw)
	if filepath.IsAbs(raw) {
		return filepath.Clean(raw)
	}
	return filepath.Join(cwd, raw)
}

// MarkerSource is a session that keeps its stage marker decoded, so that
// asking for it, as every tool call does, decodes nothing.
type MarkerSource interface {
	StageMarker() (spec.Marker, bool)
}

func StageMarker(sess EntryReader) (spec.Marker, bool) {
	if source, ok := sess.(MarkerSource); ok {
		return source.StageMarker()
	}
	return MarkerOf(sess.CustomEntries(MarkerType))
}

// MarkerOf is the newest valid stage marker of the marker entries.
func MarkerOf(entries []json.RawMessage) (spec.Marker, bool) {
	type rawMarker struct {
		ID       *string       `json:"id"`
		Stage    *int          `json:"stage"`
		Workflow string        `json:"workflow"`
		Primary  *spec.Current `json:"primary"`
	}
	for _, entrie := range slices.Backward(entries) {
		var m rawMarker
		if err := json.Unmarshal(entrie, &m); err != nil {
			continue
		}
		if m.ID == nil || !ValidRunID(*m.ID) || m.Stage == nil {
			continue
		}
		stage, valid := *m.Stage, *m.Stage >= 0
		if m.Workflow == "" {
			stage = Coding.Current(stage)
			valid = Coding.Valid(stage)
		}
		if valid {
			return spec.Marker{ID: *m.ID, Stage: stage, Workflow: m.Workflow, Primary: m.Primary}, true
		}
	}
	return spec.Marker{}, false
}

func HasWorkerReceipt(sess EntryReader, id, stage string) bool {
	return len(workerArtifacts(sess, id, stage)) > 0
}

func (s Store) HasWorkerReceipt(sess EntryReader, id, stage string) bool {
	return HasWorkerReceipt(sess, id, stage)
}

func (s Store) ResearchInputs(sess EntryReader, id string) []string {
	return s.workerInputs(sess, id, StageResearch, spec.StageDiscover, scoutFilePattern)
}

func (s Store) ReviewInputs(sess EntryReader, id string) []string {
	return s.workerInputs(sess, id, StageExecute, spec.StageImplement, implementFilePattern)
}

func (s Store) workerInputs(sess EntryReader, id string, stage int, role spec.StageID, pattern *regexp.Regexp) []string {
	output := s.StageOutput(id, stage)
	seen := make(map[string]bool)
	out := []string{}
	for _, p := range workerArtifacts(sess, id, string(role)) {
		file := filepath.Base(p)
		if !pattern.MatchString(file) || p != filepath.Join(output, file) || seen[p] {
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
