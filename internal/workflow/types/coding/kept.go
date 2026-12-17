package coding

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/access"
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

	putBackFmt        = "\n\nThese changes of yours were put back, as in Execute the implementer changes the project: %s. Send what is to change to implement_worker."
	unplannedFmt      = "\n\nThe implementer changed files the plan does not name: %s. Before Execute hands off, say under ## Deviations why each was changed, or have refine_worker undo it."
	baselineFailedFmt = "\n\nWhat the project held before the implementer ran could not be noted (%v), so files changed before the run may be counted as its changes."
	unexplainedFmt    = "Not saved: the handoff does not explain changes outside the plan. Name each of these files under ## Deviations with why it changed, or undo it with refine_worker first: %s"
)

// Changed puts back what a call of the stage's model changed and may not
// keep, and says so.
func (e *Engine) Changed(ctx context.Context, ev ToolCallEvent, files []string) ([]string, string) {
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

func (e *Engine) unplanned(run string) []string {
	data, err := e.store.ReadFile(filepath.Join(e.store.RunDir(run), unplannedNote))
	if err != nil {
		return nil
	}
	return strings.Fields(string(data))
}

// unexplained says what an Execute handoff leaves unexplained of the changes
// outside the plan.
func (e *Engine) unexplained(marker Marker, markdown string) string {
	if marker.Stage != workflow.StageExecute {
		return ""
	}
	deviations := section(markdown, "Deviations")
	var missing []string
	for _, file := range e.unplanned(marker.ID) {
		if !named(deviations, file) {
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
	status, err := e.runner.Run(ctx, "git", []string{"status", "--porcelain", "-z", "--untracked-files=all"}, RunOpts{Cwd: e.host.Cwd(), Timeout: 10 * time.Second, MaxBuffer: 1 << 20}, nil)
	if err != nil || status.Code != 0 {
		return nil, fmt.Errorf("git status: %v %s", err, status.Stderr)
	}
	var files []string
	records := strings.Split(status.Stdout, "\x00")
	for i := 0; i < len(records); i++ {
		record := records[i]
		if len(record) < 4 {
			continue
		}
		files = append(files, record[3:])
		// A rename names the file it was, too.
		if record[0] == 'R' || record[0] == 'C' {
			i++
		}
	}
	return files, nil
}
