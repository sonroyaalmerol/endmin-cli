package snapshots

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/borrow"
)

const (
	editsRef  = "refs/edits/"
	undoneRef = "refs/undone/"
)

// ErrNothing says there is no edit to undo, or to redo.
var ErrNothing = errors.New("snapshots: nothing to undo")

// Edit is what one tool call of a model changed, or several in a row.
type Edit struct {
	// Request tells the user's message the model worked on from others, and
	// Text is that message.
	Request string    `json:"request"`
	Text    string    `json:"text,omitempty"`
	At      time.Time `json:"at"`
	// Since is when the user last changed something before it, if they did.
	Since time.Time `json:"since,omitzero"`
	// Uncovered are files that changed too but are not recorded, being large or compiled.
	Uncovered []string  `json:"uncovered,omitempty"`
	Head      *headMove `json:"head,omitempty"`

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

// record keeps the snapshots before and after a tool call as an edit. It joins
// the edit before when nothing else changed between the two. What was undone
// can no longer be redone. Callers hold the lock.
func (r *Repo) record(ctx context.Context, before, after string, edit Edit) error {
	if before == after && edit.Head == nil && len(edit.Uncovered) == 0 {
		return nil
	}
	edit.Since = r.since()
	var refs base.TextBuffer
	name := fmt.Sprintf("%s%020d", editsRef, edit.At.UnixNano())
	last, err := r.list(ctx, editsRef, "--count=1", "--sort=-refname")
	if err != nil {
		return err
	}
	if len(last) == 1 && last[0].Request == edit.Request {
		at, err := r.git(ctx, nil, "rev-parse", "--verify", last[0].after)
		if err != nil {
			return err
		}
		if text(at) == before {
			name, before = last[0].ref, last[0].before
			edit.Since = last[0].Since
			edit.Head = last[0].Head.then(edit.Head)
			edit.Uncovered = union(last[0].Uncovered, edit.Uncovered)
		}
	}
	note, err := json.Marshal(edit)
	if err != nil {
		return err
	}
	parent, err := r.git(ctx, nil, "commit-tree", before, "-m", "before")
	if err != nil {
		return err
	}
	commit, err := r.git(ctx, note, "commit-tree", after, "-p", text(parent), "-F", "-")
	if err != nil {
		return err
	}
	undone, err := r.list(ctx, undoneRef)
	if err != nil {
		return err
	}
	for _, old := range undone {
		refs.Addf("delete %s\n", old.ref)
	}
	refs.Addf("update %s %s\n", name, text(commit))
	if _, err = r.git(ctx, []byte(refs.String()), "update-ref", "--stdin"); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(r.dir, sinceName)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func union(a, b []string) []string {
	out := append(slices.Clone(a), b...)
	slices.Sort(out)
	return slices.Compact(out)
}

// list are the edits under prefix, oldest first.
func (r *Repo) list(ctx context.Context, prefix string, options ...string) ([]Edit, error) {
	args := append([]string{"for-each-ref", "--sort=refname"}, options...)
	out, err := r.git(ctx, nil, append(args, "--format=%(refname)%00%(tree)%00%(parent)%00%(contents)%00%00", prefix)...)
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

// part is what a plan does in one repository.
type part struct {
	repo     *Repo
	redo     bool
	edits    []Edit
	now, end string
	changes  []Change
	kept     []string

	move    *headMove
	commits []string
	why     string // the commits stay
}

// version is the content of a file in a snapshot; mode 000000 is no file.
type version struct{ mode, id string }

type diffEntry struct {
	path     string
	from, to version
}

// plan works out how to undo edits, the latest first, or redo them, the
// earliest first. Callers hold the lock.
func (r *Repo) plan(ctx context.Context, edits []Edit, redo bool) (*part, error) {
	plan := &part{repo: r, redo: redo, edits: edits}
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
			return nil, err
		}
		for _, entry := range entries {
			if at, ok := target[entry.path]; !ok {
				first[entry.path] = entry.from
			} else if at != entry.from {
				kept[entry.path] = true
			}
			target[entry.path] = entry.to
		}
		if redo {
			plan.move = plan.move.then(edit.Head)
		} else {
			plan.move = edit.Head.then(plan.move)
		}
	}
	found, err := r.take(ctx)
	if err != nil {
		return nil, err
	}
	if err := r.others(found); err != nil {
		return nil, err
	}
	// A file that is ignored may be there again without take telling.
	var paths []byte
	for path := range first {
		paths = append(append(paths, path...), 0)
	}
	if err := r.update(ctx, paths, maxNamed, nil); err != nil {
		return nil, err
	}
	if plan.now, err = r.tree(ctx); err != nil {
		return nil, err
	}
	versions, err := r.versions(ctx, plan.now, first)
	if err != nil {
		return nil, err
	}
	var index base.TextBuffer
	for path, want := range first {
		if versions[path] != want {
			kept[path] = true
		}
		if to := target[path]; !kept[path] && to != versions[path] {
			index.Addf("%s %s\t%s\x00", to.mode, to.id, path)
		}
	}
	for path := range kept {
		plan.kept = append(plan.kept, path)
	}
	slices.Sort(plan.kept)
	plan.end = plan.now
	if files := index.String(); files != "" {
		if plan.end, err = r.combine(ctx, plan.now, files); err != nil {
			return nil, err
		}
	}
	if plan.move != nil {
		plan.commits, plan.why = r.commits(ctx, plan.move, redo)
	}
	plan.changes, err = r.changes(ctx, plan.now, plan.end)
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

// write puts the files of the plan in place, or only checks that it can. It
// changes nothing when a file changed since the plan was made.
func (p *part) write(ctx context.Context, check bool) error {
	if p.end == p.now {
		return nil
	}
	args := []string{"read-tree", "-m", "-u", p.now, p.end}
	if check {
		args = slices.Insert(args, 1, "--dry-run")
	}
	_, err := p.repo.git(ctx, nil, args...)
	return err
}

// done notes that the edits were undone, or redone.
func (p *part) done(ctx context.Context) error {
	from, to := editsRef, undoneRef
	if p.redo {
		from, to = to, from
	}
	var refs base.TextBuffer
	for _, edit := range p.edits {
		refs.Addf("create %s%s %s\ndelete %s\n", to, strings.TrimPrefix(edit.ref, from), edit.ref, edit.ref)
	}
	_, err := p.repo.git(ctx, []byte(refs.String()), "update-ref", "--stdin")
	return err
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
		recordFields := strings.Fields(strings.TrimPrefix(fields[i], ":"))
		if len(recordFields) != 5 {
			return nil, fmt.Errorf("snapshots: unexpected diff record %q", fields[i])
		}
		entries = append(entries, diffEntry{path: fields[i+1], from: version{recordFields[0], recordFields[2]}, to: version{recordFields[1], recordFields[3]}})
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
		if _, want := wanted[borrow.View(path)]; !want {
			continue
		}
		if parts := strings.Fields(string(info)); len(parts) == 3 {
			found[string(path)] = version{parts[0], parts[2]}
		}
	}
	return found, nil
}
