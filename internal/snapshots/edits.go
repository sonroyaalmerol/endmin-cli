package snapshots

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

const (
	editsRef  = "refs/edits/"
	undoneRef = "refs/undone/"
)

// ErrNothing says there is no edit to undo, or to redo.
var ErrNothing = errors.New("snapshots: nothing to undo")

// Edit is what one turn of a model changed.
type Edit struct {
	// Request tells the user's message the turn worked on from others, and
	// Text is that message.
	Request string    `json:"request"`
	Text    string    `json:"text,omitempty"`
	At      time.Time `json:"at"`

	ref           string
	before, after string
}

// Change is one file that differs between two snapshots.
type Change struct {
	Path string
	// Status is A for a new file, D for a deleted and M for a changed one.
	Status  byte
	Added   int
	Removed int
	Binary  bool
}

// Record keeps the snapshots before and after a turn as an edit, unless they
// are the same. What was undone before can no longer be redone.
func (r *Repo) Record(ctx context.Context, before, after string, edit Edit) (recorded bool, err error) {
	if before == after {
		return false, nil
	}
	note, err := json.Marshal(edit)
	if err != nil {
		return false, err
	}
	unlock, err := r.lock()
	if err != nil {
		return false, err
	}
	defer base.JoinErr(&err, unlock)
	parent, err := r.git(ctx, nil, "commit-tree", before, "-m", "before")
	if err != nil {
		return false, err
	}
	commit, err := r.git(ctx, note, "commit-tree", after, "-p", text(parent), "-F", "-")
	if err != nil {
		return false, err
	}
	undone, err := r.list(ctx, undoneRef)
	if err != nil {
		return false, err
	}
	var refs base.TextBuffer
	for _, old := range undone {
		refs.Addf("delete %s\n", old.ref)
	}
	refs.Addf("create %s%020d %s\n", editsRef, edit.At.UnixNano(), text(commit))
	_, err = r.git(ctx, []byte(refs.String()), "update-ref", "--stdin")
	return err == nil, err
}

// list are the edits under prefix, oldest first.
func (r *Repo) list(ctx context.Context, prefix string) ([]Edit, error) {
	out, err := r.git(ctx, nil, "for-each-ref", "--sort=refname", "--format=%(refname)%00%(tree)%00%(parent)%00%(contents)%00%00", prefix)
	if err != nil {
		return nil, err
	}
	var edits []Edit
	for record := range bytes.SplitSeq(out, []byte{0, 0}) {
		fields := strings.SplitN(strings.TrimSpace(string(record)), "\x00", 4)
		if len(fields) != 4 {
			continue
		}
		edit := Edit{}
		if err := json.Unmarshal([]byte(fields[3]), &edit); err != nil {
			return nil, fmt.Errorf("snapshots: %s: %w", fields[0], err)
		}
		edit.ref, edit.after, edit.before = fields[0], fields[1], fields[2]+"^{tree}"
		edits = append(edits, edit)
	}
	return edits, nil
}

// Plan is what undoing, or redoing, the edits of one request would do.
type Plan struct {
	Edit Edit
	// Changes are the files it puts back, and Kept those it leaves alone
	// because they changed since.
	Changes []Change
	Kept    []string

	redo     bool
	edits    []Edit
	now, end string
}

// Undo plans to take back the changes of the latest request that made some.
// Nothing happens until Apply.
func (r *Repo) Undo(ctx context.Context) (Plan, error) { return r.plan(ctx, false) }

// Redo plans to bring back what was undone last.
func (r *Repo) Redo(ctx context.Context) (Plan, error) { return r.plan(ctx, true) }

// version is the content of a file in a snapshot; mode 000000 is no file.
type version struct{ mode, id string }

type diffEntry struct {
	path     string
	from, to version
}

func (r *Repo) plan(ctx context.Context, redo bool) (plan Plan, err error) {
	unlock, err := r.lock()
	if err != nil {
		return Plan{}, err
	}
	defer base.JoinErr(&err, unlock)
	prefix := editsRef
	if redo {
		prefix = undoneRef
	}
	edits, err := r.list(ctx, prefix)
	if err != nil {
		return Plan{}, err
	}
	if len(edits) == 0 {
		return Plan{}, ErrNothing
	}
	// The latest edit is undone first, the one undone last is redone first.
	if !redo {
		slices.Reverse(edits)
	}
	end := slices.IndexFunc(edits, func(e Edit) bool { return e.Request != edits[0].Request })
	if end > 0 {
		edits = edits[:end]
	}
	plan = Plan{Edit: edits[0], redo: redo, edits: edits}
	if plan.now, err = r.take(ctx); err != nil {
		return Plan{}, err
	}
	// Each file goes back step by step for as long as it is what the step
	// left; once it is not, someone else changed it and it stays as it is.
	first, target := map[string]version{}, map[string]version{}
	kept := map[string]bool{}
	for _, edit := range edits {
		from, to := edit.after, edit.before
		if redo {
			from, to = to, from
		}
		entries, err := r.diff(ctx, from, to)
		if err != nil {
			return Plan{}, err
		}
		for _, entry := range entries {
			if at, ok := target[entry.path]; !ok {
				first[entry.path] = entry.from
			} else if at != entry.from {
				kept[entry.path] = true
			}
			target[entry.path] = entry.to
		}
	}
	now, err := r.versions(ctx, plan.now, first)
	if err != nil {
		return Plan{}, err
	}
	var index base.TextBuffer
	for path, want := range first {
		if now[path] != want {
			kept[path] = true
		}
		if to := target[path]; !kept[path] && to != now[path] {
			index.Addf("%s %s\t%s\x00", to.mode, to.id, path)
		}
	}
	for path := range kept {
		plan.Kept = append(plan.Kept, path)
	}
	slices.Sort(plan.Kept)
	plan.end = plan.now
	if files := index.String(); files != "" {
		if plan.end, err = r.combine(ctx, plan.now, files); err != nil {
			return Plan{}, err
		}
	}
	plan.Changes, err = r.changes(ctx, plan.now, plan.end)
	return plan, err
}

// combine is the snapshot tree with the files of an --index-info list.
func (r *Repo) combine(ctx context.Context, tree, files string) (string, error) {
	// An index of its own: the other one describes the working tree.
	scratch := *r
	scratch.index = filepath.Join(r.dir, "index-plan")
	if _, err := scratch.git(ctx, nil, "read-tree", tree); err != nil {
		return "", err
	}
	if _, err := scratch.git(ctx, []byte(files), "update-index", "-z", "--index-info"); err != nil {
		return "", err
	}
	out, err := scratch.git(ctx, nil, "write-tree")
	return text(out), err
}

// Apply carries out a plan, all of it or nothing: it fails when a file it
// would change was changed since the plan was made.
func (r *Repo) Apply(ctx context.Context, plan Plan) (err error) {
	unlock, err := r.lock()
	if err != nil {
		return err
	}
	defer base.JoinErr(&err, unlock)
	if plan.end != plan.now {
		if _, err := r.git(ctx, nil, "read-tree", "-m", "-u", plan.now, plan.end); err != nil {
			return err
		}
	}
	from, to := editsRef, undoneRef
	if plan.redo {
		from, to = to, from
	}
	var refs base.TextBuffer
	for _, edit := range plan.edits {
		refs.Addf("create %s%s %s\ndelete %s\n", to, strings.TrimPrefix(edit.ref, from), edit.ref, edit.ref)
	}
	_, err = r.git(ctx, []byte(refs.String()), "update-ref", "--stdin")
	return err
}

// Changes are the files that differ from snapshot before to after.
func (r *Repo) Changes(ctx context.Context, before, after string) ([]Change, error) {
	return r.changes(ctx, before, after)
}

func (r *Repo) changes(ctx context.Context, before, after string) ([]Change, error) {
	entries, err := r.diff(ctx, before, after)
	if err != nil || len(entries) == 0 {
		return nil, err
	}
	out, err := r.git(ctx, nil, "diff-tree", "-r", "-z", "--no-renames", "--numstat", before, after)
	if err != nil {
		return nil, err
	}
	type count struct {
		added, removed int
		binary         bool
	}
	lines := make(map[string]count, len(entries))
	for record := range bytes.SplitSeq(out, []byte{0}) {
		counts, path, ok := cutLast(string(record))
		if !ok {
			continue
		}
		// Git has "-" for both of a binary file.
		added, removed, _ := strings.Cut(counts, "\t")
		plus, plusErr := strconv.Atoi(added)
		minus, minusErr := strconv.Atoi(removed)
		lines[path] = count{plus, minus, plusErr != nil || minusErr != nil}
	}
	changes := make([]Change, 0, len(entries))
	for _, entry := range entries {
		status := byte('M')
		switch {
		case entry.from.mode == noFile:
			status = 'A'
		case entry.to.mode == noFile:
			status = 'D'
		}
		n := lines[entry.path]
		changes = append(changes, Change{Path: entry.path, Status: status, Added: n.added, Removed: n.removed, Binary: n.binary})
	}
	return changes, nil
}

// cutLast splits a --numstat record, "1\t2\tpath", before the path.
func cutLast(record string) (counts, path string, ok bool) {
	first := strings.IndexByte(record, '\t')
	if first < 0 {
		return "", "", false
	}
	second := strings.IndexByte(record[first+1:], '\t')
	if second < 0 {
		return "", "", false
	}
	second += first + 1
	return record[:second], record[second+1:], true
}

const noFile = "000000"

func (r *Repo) diff(ctx context.Context, from, to string) ([]diffEntry, error) {
	out, err := r.git(ctx, nil, "diff-tree", "-r", "-z", "--no-renames", "--raw", "--no-abbrev", from, to)
	if err != nil {
		return nil, err
	}
	// ":100644 100644 <id> <id> M" and the path, each ended by a NUL.
	fields := strings.Split(string(out), "\x00")
	entries := make([]diffEntry, 0, len(fields)/2)
	for i := 0; i+1 < len(fields); i += 2 {
		info := strings.Fields(strings.TrimPrefix(fields[i], ":"))
		if len(info) != 5 {
			return nil, fmt.Errorf("snapshots: unexpected diff record %q", fields[i])
		}
		entries = append(entries, diffEntry{path: fields[i+1], from: version{info[0], info[2]}, to: version{info[1], info[3]}})
	}
	return entries, nil
}

// versions are the versions in tree of the files that wanted names; those not
// in tree get the same version a diff gives a file that is not there.
func (r *Repo) versions(ctx context.Context, tree string, wanted map[string]version) (map[string]version, error) {
	out, err := r.git(ctx, nil, "ls-tree", "-r", "-z", "--full-tree", tree)
	if err != nil {
		return nil, err
	}
	found := make(map[string]version, len(wanted))
	for path, v := range wanted {
		found[path] = version{noFile, strings.Repeat("0", len(v.id))}
	}
	for record := range bytes.SplitSeq(out, []byte{0}) {
		info, path, ok := bytes.Cut(record, []byte{'\t'})
		if !ok {
			continue
		}
		if _, want := wanted[base.View(path)]; !want {
			continue
		}
		if parts := strings.Fields(string(info)); len(parts) == 3 {
			found[string(path)] = version{parts[0], parts[2]}
		}
	}
	return found, nil
}

// Diff is the text of what the latest request changed, as git diff shows it.
func (r *Repo) Diff(ctx context.Context) (edit Edit, diff string, err error) {
	edits, err := r.list(ctx, editsRef)
	if err != nil {
		return Edit{}, "", err
	}
	if len(edits) == 0 {
		return Edit{}, "", ErrNothing
	}
	last := edits[len(edits)-1]
	first := slices.IndexFunc(edits, func(e Edit) bool { return e.Request == last.Request })
	out, err := r.git(ctx, nil, "diff-tree", "-r", "-p", "--no-ext-diff", "--no-textconv", "--no-color", "--find-renames", edits[first].before, last.after)
	return last, string(out), err
}
