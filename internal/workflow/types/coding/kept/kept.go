// Package kept records which files of the project a run's implementer
// changed, and judges them against what stage and plan allow.
package kept

import (
	"context"
	"fmt"
	"maps"
	slashpath "path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	projectfiles "github.com/sonroyaalmerol/endmin-cli/internal/workflow/changes"
)

const (
	// UnplannedNote is where a run keeps the files the implementer changed
	// that its plan does not name.
	UnplannedNote = "unplanned.txt"
	// baselineNote is what the project's uncommitted files held before the
	// implementer first ran, so changes from before the run are not its own.
	baselineNote = "baseline.txt"
	// touchedNote is the files the run's implementer passes changed, so what
	// another agent changes in the same tree between passes is not the run's.
	// A run begun before the note existed has none and counts every change.
	touchedNote = workflow.TouchedNote

	putBackFmt        = "\n\nThese changes of yours were put back, as in Execute the implementer changes the project: %s. Send what is to change to implement_worker."
	unplannedFmt      = "\n\nThe implementer changed files the plan does not name: %s. Before Execute hands off, say under ## Deviations why each was changed, or have refine_worker undo it."
	BaselineFailedFmt = "\n\nWhat the project held before the implementer ran could not be noted (%v), so files changed before the run may be counted as its changes."
	touchedFailedFmt  = "\n\nWhat the implementer changed could not be noted (%v), so files changed meanwhile outside the run may be counted as its changes."
	unexplainedFmt    = "Not saved: the handoff does not explain changes outside the plan. Name each of these files, or a directory that holds them such as `internal/ui/`, under ## Deviations with why it changed, or undo it with refine_worker first: %s"
)

type Striker interface {
	ByProducts(ctx context.Context, command string, files []string) ([]bool, error)
	Planned(ctx context.Context, plan string, files []string) ([]bool, error)
}

type Keeper struct {
	Host  spec.Host
	Store workflow.Store
}

func (k Keeper) PutBack(ctx context.Context, strike Striker, command string, files []string) ([]string, string) {
	back := slices.Clone(files)
	if strike != nil {
		if struck, err := strike.ByProducts(ctx, command, files); err == nil {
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
	return back, fmt.Sprintf(putBackFmt, k.relative(back))
}

func (k Keeper) relative(files []string) string {
	out := make([]string, len(files))
	for i, file := range files {
		out[i] = file
		if rel, err := filepath.Rel(k.Host.Cwd(), file); err == nil && !strings.HasPrefix(rel, "..") {
			out[i] = filepath.ToSlash(rel)
		}
	}
	return strings.Join(out, ", ")
}

// CheckPlanned notes the files the implementer changed that the plan does
// not name, and says which.
func (k Keeper) CheckPlanned(ctx context.Context, strike Striker, run string) string {
	plan, err := k.Store.ReadFile(k.Store.ArtifactPath(run, workflow.StagePlan))
	if err != nil {
		// A fast run has its plan in the research handoff.
		if plan, err = k.Store.ReadFile(k.Store.ArtifactPath(run, workflow.StageResearch)); err != nil {
			return ""
		}
	}
	changed, err := k.ChangedFiles(ctx)
	if err != nil {
		return ""
	}
	known := k.Unplanned(run)
	before := k.Baseline(run)
	var found []string
	for _, file := range changed {
		if print, ok := before[file]; ok && print == k.Fingerprint(file) {
			continue
		}
		if !named(string(plan), file) && !slices.Contains(known, file) {
			found = append(found, file)
		}
	}
	if len(found) > 0 && strike != nil {
		if struck, err := strike.Planned(ctx, string(plan), found); err == nil {
			found = slices.DeleteFunc(found, func(file string) bool { return struck[slices.Index(found, file)] })
		}
	}
	if len(found) == 0 {
		return ""
	}
	all := append(known, found...)
	if _, err := k.Store.WriteNote(run, UnplannedNote, strings.Join(all, "\n")+"\n"); err != nil {
		return ""
	}
	return fmt.Sprintf(unplannedFmt, strings.Join(found, ", "))
}

// RecordBaseline notes, once a run, what the files that differ from the last
// commit hold before the implementer first changes anything.
func (k Keeper) RecordBaseline(ctx context.Context, run string) error {
	if _, err := k.Store.ReadFile(filepath.Join(k.Store.RunDir(run), baselineNote)); err == nil {
		return nil
	}
	changed, err := k.ChangedFiles(ctx)
	if err != nil {
		return err
	}
	var lines base.TextBuffer
	for _, file := range changed {
		lines.Addf("%s\t%s\n", k.Fingerprint(file), file)
	}
	_, err = k.Store.WriteNote(run, baselineNote, lines.String())
	return err
}

// Pass is what the uncommitted files held before an implementer pass.
type Pass struct {
	k      Keeper
	run    string
	before map[string]string
}

// BeginRun notes what the project holds before the run changes it: its
// baseline and, with a new baseline, an empty touched note. A run whose
// baseline came first had passes the note would miss, and keeps none.
func (k Keeper) BeginRun(ctx context.Context, run string) error {
	if _, err := k.Store.ReadFile(filepath.Join(k.Store.RunDir(run), baselineNote)); err == nil {
		return nil
	}
	if err := k.RecordBaseline(ctx, run); err != nil {
		return err
	}
	_, err := k.Store.WriteNote(run, touchedNote, "")
	return err
}

// Watch notes what the uncommitted files hold before a pass of a run
// that keeps a touched note.
func (k Keeper) Watch(ctx context.Context, run string) Pass {
	if run == "" || k.Touched(run) == nil {
		return Pass{}
	}
	before, err := k.changedPrints(ctx)
	if err != nil {
		return Pass{}
	}
	return Pass{k: k, run: run, before: before}
}

// Done adds the files the pass changed to the run's touched note.
func (w Pass) Done(ctx context.Context) []string {
	changed, err := w.Finish(ctx)
	if err != nil {
		w.k.Host.Notify(spec.LevelWarning, strings.TrimSpace(fmt.Sprintf(touchedFailedFmt, err)))
	}
	return changed
}

func (w Pass) Snapshot(ctx context.Context) projectfiles.Snapshot {
	if w.run == "" {
		return projectfiles.Snapshot{}
	}
	head, err := git.Open(w.k.Host.Cwd()).Head(ctx)
	if err != nil {
		return projectfiles.Snapshot{Prints: w.before}
	}
	return projectfiles.Snapshot{Head: head, Prints: w.before}
}

func (w Pass) Finish(ctx context.Context) (changed []string, err error) {
	if w.run == "" {
		return
	}
	after, err := w.k.changedPrints(ctx)
	if err != nil {
		return
	}
	touched := w.k.Touched(w.run)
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
	return changed, w.k.writeTouched(w.run, touched)
}

// Touched are the files the run's passes changed, or nil when it has no note.
func (k Keeper) Touched(run string) map[string]bool {
	data, err := k.Store.ReadFile(filepath.Join(k.Store.RunDir(run), touchedNote))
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
func (k Keeper) changedPrints(ctx context.Context) (map[string]string, error) {
	return projectfiles.Uncommitted(ctx, k.Host.Cwd())
}

func (k Keeper) Baseline(run string) map[string]string {
	data, err := k.Store.ReadFile(filepath.Join(k.Store.RunDir(run), baselineNote))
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

// Fingerprint is what a file of the project holds, or "-" for none.
func (k Keeper) Fingerprint(file string) string {
	return projectfiles.Print(k.Host.Cwd(), file)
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

func (k Keeper) Unplanned(run string) []string {
	data, err := k.Store.ReadFile(filepath.Join(k.Store.RunDir(run), UnplannedNote))
	if err != nil {
		return nil
	}
	return strings.Fields(string(data))
}

// Unexplained says what an Execute handoff leaves unexplained of the changes
// outside the plan. A blocked handoff explains nothing: it is the way out
// when the run cannot go on.
func (k Keeper) Unexplained(marker spec.Marker, outcome workflow.Outcome, markdown string) string {
	if marker.Stage != workflow.StageExecute || outcome == workflow.OutcomeBlocked {
		return ""
	}
	deviations := Section(markdown, "Deviations")
	var missing []string
	for _, file := range k.Unplanned(marker.ID) {
		if !named(deviations, file) && !namedDir(deviations, file) {
			missing = append(missing, file)
		}
	}
	if len(missing) == 0 {
		return ""
	}
	return fmt.Sprintf(unexplainedFmt, strings.Join(missing, ", "))
}

// Section is the text under a ## heading.
func Section(markdown, heading string) string {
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

// ChangedFiles are the files of the project that differ from its last commit,
// by their path in it.
func (k Keeper) ChangedFiles(ctx context.Context) ([]string, error) {
	entries, err := git.Open(k.Host.Cwd()).Status(ctx)
	if err != nil {
		return nil, err
	}
	files := make([]string, 0, len(entries))
	for _, entry := range entries {
		files = append(files, entry.Paths()...)
	}
	return files, nil
}

// AddTouched counts files a called workflow changed as the run's own, so
// they are committed with it and taken back with it. A run that has not
// reached Execute has no touched note, and Execute counts what it finds.
func (k Keeper) AddTouched(run string, files []string) error {
	touched := k.Touched(run)
	if touched == nil || len(files) == 0 {
		return nil
	}
	for _, file := range files {
		touched[file] = true
	}
	return k.writeTouched(run, touched)
}

func (k Keeper) writeTouched(run string, touched map[string]bool) error {
	var lines base.TextBuffer
	for _, file := range slices.Sorted(maps.Keys(touched)) {
		lines.Addf("%s\n", file)
	}
	_, err := k.Store.WriteNote(run, touchedNote, lines.String())
	return err
}
