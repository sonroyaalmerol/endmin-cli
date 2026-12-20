package coding

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	slashpath "path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/access"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

// What a stage changes is checked by its result, not by the commands: no
// reading of a command can tell a check from an edit, but the files after it
// can. A fixed rule finds what may be wrong, and the classifier only strikes
// out what plainly is not.

const (
	// unplannedNote is where a run keeps the files the implementer changed
	// that its plan does not name.
	unplannedNote = "unplanned.txt"
	// baselineNote is what the project's uncommitted files held before the
	// implementer first ran, so changes from before the run are not its own.
	baselineNote = "baseline.txt"
	// touchedNote is the files the run's implementer passes changed, so what
	// another agent changes in the same tree between passes is not the run's.
	// A run begun before the note existed has none and counts every change.
	touchedNote = "touched.txt"

	putBackFmt        = "\n\nThese changes of yours were put back, as in Execute the implementer changes the project: %s. Send what is to change to implement_worker."
	unplannedFmt      = "\n\nThe implementer changed files the plan does not name: %s. Before Execute hands off, say under ## Deviations why each was changed, or have refine_worker undo it."
	baselineFailedFmt = "\n\nWhat the project held before the implementer ran could not be noted (%v), so files changed before the run may be counted as its changes."
	touchedFailedFmt  = "\n\nWhat the implementer changed could not be noted (%v), so files changed meanwhile outside the run may be counted as its changes."
	unexplainedFmt    = "Not saved: the handoff does not explain changes outside the plan. Name each of these files, or a directory that holds them such as `internal/ui/`, under ## Deviations with why it changed, or undo it with refine_worker first: %s"
)

// Changed puts back what a call of the stage's model changed and may not
// keep, and says so.
func (e *Engine) Changed(ctx context.Context, ev adapter.ToolCallEvent, files []string) ([]string, string) {
	marker, gated := e.gatedMarker()
	if !gated || len(files) == 0 || stageAccess.Leaves(access.Call{Stage: marker.Stage, Tool: ev.ToolName, Input: ev.Input}) {
		return nil, ""
	}
	back := slices.Clone(files)
	if e.cfg.Strike != nil {
		if struck, err := e.cfg.Strike.ByProducts(ctx, scopeCallEntry(ev), files); err == nil {
			back = back[:0]
			for i, file := range files {
				if !struck[i] {
					back = append(back, file)
				}
			}
		}
	}
	if len(back) == 0 {
		return nil, ""
	}
	return back, fmt.Sprintf(putBackFmt, e.relative(back))
}

func (e *Engine) relative(files []string) string {
	out := make([]string, len(files))
	for i, file := range files {
		out[i] = file
		if rel, err := filepath.Rel(e.host.Cwd(), file); err == nil && !strings.HasPrefix(rel, "..") {
			out[i] = filepath.ToSlash(rel)
		}
	}
	return strings.Join(out, ", ")
}

// checkPlanned notes the files the implementer changed that the plan does
// not name, and says which.
func (e *Engine) checkPlanned(ctx context.Context, run string) string {
	plan, err := e.store.ReadFile(e.store.ArtifactPath(run, workflow.StagePlan))
	if err != nil {
		// A fast run has its plan in the research handoff.
		if plan, err = e.store.ReadFile(e.store.ArtifactPath(run, workflow.StageResearch)); err != nil {
			return ""
		}
	}
	changed, err := e.changedFiles(ctx)
	if err != nil {
		return ""
	}
	known := e.unplanned(run)
	before := e.baseline(run)
	var found []string
	for _, file := range changed {
		if print, ok := before[file]; ok && print == e.fingerprint(file) {
			continue
		}
		if !named(string(plan), file) && !slices.Contains(known, file) {
			found = append(found, file)
		}
	}
	if len(found) > 0 && e.cfg.Strike != nil {
		if struck, err := e.cfg.Strike.Planned(ctx, string(plan), found); err == nil {
			found = slices.DeleteFunc(found, func(file string) bool { return struck[slices.Index(found, file)] })
		}
	}
	if len(found) == 0 {
		return ""
	}
	all := append(known, found...)
	if _, err := e.store.WriteNote(run, unplannedNote, strings.Join(all, "\n")+"\n"); err != nil {
		return ""
	}
	return fmt.Sprintf(unplannedFmt, strings.Join(found, ", "))
}

// recordBaseline notes, once a run, what the files that differ from the last
// commit hold before the implementer first changes anything.
func (e *Engine) recordBaseline(ctx context.Context, run string) error {
	if _, err := e.store.ReadFile(filepath.Join(e.store.RunDir(run), baselineNote)); err == nil {
		return nil
	}
	changed, err := e.changedFiles(ctx)
	if err != nil {
		return err
	}
	var lines base.TextBuffer
	for _, file := range changed {
		lines.Addf("%s\t%s\n", e.fingerprint(file), file)
	}
	_, err = e.store.WriteNote(run, baselineNote, lines.String())
	return err
}

// passWatch is what the uncommitted files held before an implementer pass.
type passWatch struct {
	e      *Engine
	run    string
	before map[string]string
}

// beginRun notes what the project holds before the run changes it: its
// baseline and, with a new baseline, an empty touched note. A run whose
// baseline came first had passes the note would miss, and keeps none.
func (e *Engine) beginRun(ctx context.Context, run string) error {
	if _, err := e.store.ReadFile(filepath.Join(e.store.RunDir(run), baselineNote)); err == nil {
		return nil
	}
	if err := e.recordBaseline(ctx, run); err != nil {
		return err
	}
	_, err := e.store.WriteNote(run, touchedNote, "")
	return err
}

// watchPass notes what the uncommitted files hold before a pass of a run
// that keeps a touched note.
func (e *Engine) watchPass(ctx context.Context, run string) passWatch {
	if run == "" || e.touched(run) == nil {
		return passWatch{}
	}
	before, err := e.changedPrints(ctx)
	if err != nil {
		return passWatch{}
	}
	return passWatch{e: e, run: run, before: before}
}

// done adds the files the pass changed to the run's touched note.
func (w passWatch) done(ctx context.Context) (changed []string) {
	if w.e == nil {
		return
	}
	after, err := w.e.changedPrints(ctx)
	if err != nil {
		return
	}
	touched := w.e.touched(w.run)
	if touched == nil {
		touched = map[string]bool{}
	}
	for file, print := range after {
		if w.before[file] != print {
			changed = append(changed, file)
			touched[file] = true
		}
	}
	for file := range w.before {
		if _, ok := after[file]; !ok {
			changed = append(changed, file)
		}
	}
	slices.Sort(changed)
	files := slices.Sorted(maps.Keys(touched))
	var lines base.TextBuffer
	for _, file := range files {
		lines.Addf("%s\n", file)
	}
	if _, err := w.e.store.WriteNote(w.run, touchedNote, lines.String()); err != nil {
		w.e.host.Notify(spec.LevelWarning, strings.TrimSpace(fmt.Sprintf(touchedFailedFmt, err)))
	}
	return changed
}

// touched are the files the run's passes changed, or nil when it has no note.
func (e *Engine) touched(run string) map[string]bool {
	data, err := e.store.ReadFile(filepath.Join(e.store.RunDir(run), touchedNote))
	if err != nil {
		return nil
	}
	out := map[string]bool{}
	for line := range strings.SplitSeq(string(data), "\n") {
		if line != "" {
			out[line] = true
		}
	}
	return out
}

// changedPrints is what each uncommitted file of the project holds.
func (e *Engine) changedPrints(ctx context.Context) (map[string]string, error) {
	changed, err := e.changedFiles(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(changed))
	for _, file := range changed {
		out[file] = e.fingerprint(file)
	}
	return out, nil
}

func (e *Engine) baseline(run string) map[string]string {
	data, err := e.store.ReadFile(filepath.Join(e.store.RunDir(run), baselineNote))
	if err != nil {
		return nil
	}
	out := map[string]string{}
	for line := range strings.SplitSeq(string(data), "\n") {
		if print, file, ok := strings.Cut(line, "\t"); ok {
			out[file] = print
		}
	}
	return out
}

// fingerprint is what a file of the project holds, or "-" for none.
func (e *Engine) fingerprint(file string) string {
	data, err := os.ReadFile(filepath.Join(e.host.Cwd(), filepath.FromSlash(file)))
	if err != nil {
		return "-"
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// named says whether a plan names a file, by its path or its name.
func named(plan, file string) bool {
	return strings.Contains(plan, file) || strings.Contains(plan, filepath.Base(file))
}

// namedDir says whether text names a directory that holds file, written as a
// path of its own that ends in a slash, such as `internal/ui/`.
func namedDir(text, file string) bool {
	for dir := slashpath.Dir(file); dir != "." && dir != "/"; dir = slashpath.Dir(dir) {
		for at := 0; ; {
			i := strings.Index(text[at:], dir+"/")
			if i < 0 {
				break
			}
			start, end := at+i, at+i+len(dir)+1
			if (start == 0 || strings.ContainsRune(" \t\n`(,", rune(text[start-1]))) &&
				(end == len(text) || strings.ContainsRune(" \t\n`),.;:*", rune(text[end]))) {
				return true
			}
			at = end
		}
	}
	return false
}

func (e *Engine) unplanned(run string) []string {
	data, err := e.store.ReadFile(filepath.Join(e.store.RunDir(run), unplannedNote))
	if err != nil {
		return nil
	}
	return strings.Fields(string(data))
}

// unexplained says what an Execute handoff leaves unexplained of the changes
// outside the plan. A blocked handoff explains nothing: it is the way out
// when the run cannot go on.
func (e *Engine) unexplained(marker spec.Marker, outcome workflow.Outcome, markdown string) string {
	if marker.Stage != workflow.StageExecute || outcome == workflow.OutcomeBlocked {
		return ""
	}
	deviations := section(markdown, "Deviations")
	var missing []string
	for _, file := range e.unplanned(marker.ID) {
		if !named(deviations, file) && !namedDir(deviations, file) {
			missing = append(missing, file)
		}
	}
	if len(missing) == 0 {
		return ""
	}
	return fmt.Sprintf(unexplainedFmt, strings.Join(missing, ", "))
}

// section is the text under a ## heading.
func section(markdown, heading string) string {
	var out []string
	in := false
	for line := range strings.SplitSeq(markdown, "\n") {
		if title, ok := strings.CutPrefix(strings.TrimSpace(line), "## "); ok {
			in = strings.EqualFold(strings.TrimSpace(title), heading)
			continue
		}
		if in {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// changedFiles are the files of the project that differ from its last commit,
// by their path in it.
func (e *Engine) changedFiles(ctx context.Context) ([]string, error) {
	entries, err := git.Open(e.host.Cwd()).Status(ctx)
	if err != nil {
		return nil, err
	}
	files := make([]string, 0, len(entries))
	for _, entry := range entries {
		files = append(files, entry.Path)
	}
	return files, nil
}
