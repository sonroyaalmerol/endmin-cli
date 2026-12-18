package workflow

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

var (
	runFilePattern   = regexp.MustCompile(`^(?:0[1-4]_[a-z]+/output/[^/]+\.md|task\.md|overrides\.md|fast-stop\.md|recovery-\d+\.md)$`)
	scoutFilePattern = regexp.MustCompile(`^scout(?:-[0-9a-f-]{36})?\.md$`)
)

type EntryReader interface {
	CustomEntries(customType string) []json.RawMessage
}

func (s Store) StageReadProblem(cwd string, marker spec.Marker, input string) string {
	raw := strings.TrimPrefix(input, "@")
	candidate := ResolveInput(cwd, raw)
	if s.virtual(candidate) {
		return s.virtualReadProblem(marker, candidate)
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return s.missingText(marker, candidate)
	}
	if ValidStage(marker.Stage) && resolved == base.ResolveLenient(s.ContractPath(marker.Stage)) {
		return ""
	}
	if s.isRunFile(marker.ID, resolved) {
		return ""
	}
	if s.insideProject(marker.ID, resolved) {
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
	if !ValidStage(marker.Stage) || marker.Stage != StageResearch {
		return ErrReadStageBlocked
	}
	if s.insideProject(marker.ID, resolved) {
		return ""
	}
	if !s.external(marker.ID, resolved) {
		return ErrListResearchBlocked
	}
	if tool == "grep" || tool == "find" {
		if project, ok := s.projectRoot(marker.ID); ok && withinDir(project, resolved) {
			return ErrListResearchBlocked
		}
		if withinDir(base.ResolveLenient(s.Workspace()), resolved) {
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
		return ErrReadNotExist
	}
	return s.virtualReadProblem(marker, candidate)
}

func (s Store) missingText(marker spec.Marker, candidate string) string {
	project, ok := s.projectRoot(marker.ID)
	if !ok {
		return ErrReadNotExist
	}
	resolved := base.ResolveLenient(candidate)
	if resolved == project {
		resolved = filepath.Join(project, ".")
	}
	rel, inside := trimDirPrefix(resolved, project)
	if !inside {
		return ErrReadNotExist
	}
	slashed := filepath.ToSlash(rel)
	if marker.Stage == StageResearch {
		return fmt.Sprintf(ErrWorkspaceNotExistFmt, slashed)
	}
	return fmt.Sprintf(ErrRunNotExistFmt, slashed)
}

func (s Store) virtual(candidate string) bool {
	return s.FS != nil && s.FS.Contains(candidate)
}

func (s Store) virtualReadProblem(marker spec.Marker, candidate string) string {
	key, ok := s.virtualRel(candidate)
	if !ok {
		return ErrReadNotExist
	}
	if _, err := s.virtualStat(key); err != nil {
		return ErrReadNotExist
	}
	if ValidStage(marker.Stage) {
		if contract, ok := s.virtualRel(s.ContractPath(marker.Stage)); ok && key == contract {
			return ""
		}
	}
	if s.isRunKey(marker.ID, key) {
		return ""
	}
	if s.virtualRunKey(marker.ID, key) {
		return ErrReadRunBookkeeping
	}
	if marker.Stage == StageResearch {
		return ErrReadResearchBlocked
	}
	return ErrReadStageBlocked
}

func (s Store) virtualListProblem(marker spec.Marker, candidate string) string {
	key, ok := s.virtualRel(candidate)
	if !ok {
		return ErrReadNotExist
	}
	if _, err := s.virtualStat(key); err != nil {
		return ErrReadNotExist
	}
	if s.virtualRunKey(marker.ID, key) || s.virtualStagesKey(key) {
		return ""
	}
	if marker.Stage == StageResearch {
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
	root := base.ResolveLenient(s.RunDir(id))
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
	if resolved == project {
		return true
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
	if withinDir(resolved, base.ResolveLenient(s.Workspace())) {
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

// trimDirPrefix returns path relative to dir and reports whether path is a
// strict descendant of dir. It is the portable replacement for a string prefix
// test: filepath.Rel knows the volume and separator of the host, so a Windows
// path with a drive letter and a root directory such as `C:\` both behave.
func trimDirPrefix(path, dir string) (string, bool) {
	if filepath.VolumeName(path) != filepath.VolumeName(dir) {
		return "", false
	}
	rel, err := filepath.Rel(dir, path)
	if err != nil || rel == "." || filepath.IsAbs(rel) {
		return "", false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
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
		ID      *string       `json:"id"`
		Stage   *int          `json:"stage"`
		Primary *spec.Current `json:"primary"`
	}
	for _, entrie := range slices.Backward(entries) {
		var m rawMarker
		if err := json.Unmarshal(entrie, &m); err != nil {
			continue
		}
		if m.ID != nil && ValidRunID(*m.ID) && m.Stage != nil && ValidStage(*m.Stage) {
			return spec.Marker{
				ID:      *m.ID,
				Stage:   *m.Stage,
				Primary: m.Primary,
			}, true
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
	output := s.StageOutput(id, StageResearch)
	seen := make(map[string]bool)
	out := []string{}
	for _, p := range workerArtifacts(sess, id, string(spec.StageDiscover)) {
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
