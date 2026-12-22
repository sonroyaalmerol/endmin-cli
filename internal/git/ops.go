package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	literalPathspecs = "--literal-pathspecs"
	revParse         = "rev-parse"
	quietFlag        = "--quiet"
	cachedFlag       = "--cached"
	showCmd          = "show"
	noColorFlag      = "--no-color"
)

// Entry is one file of git status: X is its state in the index, Y in the
// working tree, as git status --porcelain writes them; From is where a
// renamed file came from.
type Entry struct {
	X, Y byte
	Path string
	From string
}

// Paths are the files the entry changes: a rename changes where it came from
// as well.
func (e Entry) Paths() []string {
	if e.From == "" {
		return []string{e.Path}
	}
	return []string{e.Path, e.From}
}

// FileStat is how many lines a diff adds to and takes from a file.
type FileStat struct {
	Path           string
	Added, Deleted int
	Binary         bool
}

// DiffOptions say what a diff compares: the working tree with the index, by
// default; the index with HEAD, with Cached; the working tree with a commit,
// with From.
type DiffOptions struct {
	From   string
	Cached bool
	Paths  []string
	// Relative names files from Dir and leaves out those outside it.
	Relative bool
}

// Commit is one commit of a log.
type Commit struct {
	Hash, Subject string
	// Refs are the branches and tags at it.
	Refs []string
}

// Toplevel is the root of the working tree that holds Dir.
func (g *Git) Toplevel(ctx context.Context) (string, error) {
	if !g.cli {
		return g.goToplevel()
	}
	out, err := g.text(ctx, revParse, "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrNoRepository, err)
	}
	return out, nil
}

// CommonDir is the Git directory the working tree holding Dir shares with
// its other worktrees, absolute.
func (g *Git) CommonDir(ctx context.Context) (string, error) {
	if !g.cli {
		return g.goCommonDir()
	}
	if out, err := g.text(ctx, revParse, "--path-format=absolute", "--git-common-dir"); err == nil && filepath.IsAbs(firstLine(out)) {
		return filepath.Clean(firstLine(out)), nil
	}
	// git before 2.31 knows no --path-format and answers from Dir.
	out, err := g.text(ctx, revParse, "--git-common-dir")
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrNoRepository, err)
	}
	dir := firstLine(out)
	if dir == "" {
		return "", ErrNoRepository
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(g.Dir, dir)
	}
	return filepath.Clean(dir), nil
}

// Remote is the URL of a remote, or empty when there is none.
func (g *Git) Remote(ctx context.Context, name string) string {
	if !g.cli {
		return g.goRemote(name)
	}
	out, err := g.text(ctx, "remote", "get-url", "--", name)
	if err != nil {
		return ""
	}
	return out
}

// firstLine trims space around the text and the line, unlike base.FirstLine.
func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(line)
}

// Head is the commit HEAD names.
func (g *Git) Head(ctx context.Context) (string, error) {
	if !g.cli {
		return g.goHead()
	}
	return g.text(ctx, revParse, "--verify", "HEAD^{commit}")
}

func commitRevision(ref string) string {
	if strings.Contains(ref, "..") {
		return ref
	}
	return ref + "^{commit}"
}

func (g *Git) ResolveCommit(ctx context.Context, rev string) (string, error) {
	if rev == "" || strings.HasPrefix(rev, "-") || strings.Contains(rev, ":") {
		return "", fmt.Errorf("git: %q is not a commit", rev)
	}
	if !g.cli {
		return g.goResolveCommit(rev)
	}
	return g.text(ctx, revParse, "--verify", quietFlag, commitRevision(rev))
}

// Branch is the name of the branch HEAD is on, or HEAD when it is on none.
func (g *Git) Branch(ctx context.Context) (string, error) {
	if !g.cli {
		return g.goBranch()
	}
	return g.text(ctx, revParse, "--abbrev-ref", "HEAD")
}

// Status is every file that differs from HEAD or is not tracked, within
// paths if any are given; ignored files are left out.
func (g *Git) Status(ctx context.Context, paths ...string) ([]Entry, error) {
	if !g.cli {
		return g.goStatus(paths)
	}
	out, err := g.run(ctx, append([]string{"status", "--porcelain=v1", "-z", "--untracked-files=all", "--"}, paths...)...)
	if err != nil {
		return nil, err
	}
	var entries []Entry
	records := bytes.Split(out, []byte{0})
	for i := 0; i < len(records); i++ {
		record := records[i]
		if len(record) < 4 {
			continue
		}
		entry := Entry{X: record[0], Y: record[1], Path: string(record[3:])}
		if (entry.X == 'R' || entry.X == 'C') && i+1 < len(records) {
			i++
			entry.From = string(records[i])
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// Untracked are the files within paths that are neither tracked nor ignored.
func (g *Git) Untracked(ctx context.Context, paths ...string) ([]string, error) {
	if !g.cli {
		return g.goUntracked(paths)
	}
	out, err := g.run(ctx, append([]string{literalPathspecs, "ls-files", "--others", "--exclude-standard", "-z", "--"}, paths...)...)
	return split(out), err
}

// Files are the tracked files and those neither tracked nor ignored.
func (g *Git) Files(ctx context.Context) ([]string, error) {
	if !g.cli {
		return g.goFiles()
	}
	out, err := g.run(ctx, "ls-files", cachedFlag, "--others", "--exclude-standard", "-z")
	return split(out), err
}

// Diff is the unified diff opts describe.
func (g *Git) Diff(ctx context.Context, opts DiffOptions) (string, error) {
	if !g.cli {
		return g.goDiff(opts)
	}
	out, err := g.run(ctx, diffArgs(opts, noColorFlag)...)
	return string(out), err
}

// DiffStat is how many lines the diff opts describe changes, by file.
func (g *Git) DiffStat(ctx context.Context, opts DiffOptions) ([]FileStat, error) {
	if !g.cli {
		return g.goDiffStat(opts)
	}
	out, err := g.run(ctx, diffArgs(opts, "--numstat", "-z")...)
	if err != nil {
		return nil, err
	}
	return parseNumstat(out), nil
}

func parseNumstat(out []byte) []FileStat {
	var stats []FileStat
	for _, record := range split(out) {
		fields := strings.SplitN(record, "\t", 3)
		if len(fields) != 3 {
			continue
		}
		added, addErr := strconv.Atoi(fields[0])
		deleted, delErr := strconv.Atoi(fields[1])
		stats = append(stats, FileStat{Path: fields[2], Added: added, Deleted: deleted, Binary: addErr != nil || delErr != nil})
	}
	return stats
}

func diffArgs(opts DiffOptions, extra ...string) []string {
	args := append([]string{literalPathspecs, "diff", "--no-ext-diff", "--no-textconv", "--no-renames"}, extra...)
	if opts.Cached {
		args = append(args, cachedFlag)
	}
	if opts.Relative {
		args = append(args, "--relative")
	}
	if opts.From != "" {
		args = append(args, opts.From)
	}
	return append(append(args, "--"), opts.Paths...)
}

// Log is up to n commits from ref, or from HEAD, newest first.
func (g *Git) Log(ctx context.Context, ref string, n int) ([]Commit, error) {
	if ref == "" {
		ref = "HEAD"
	}
	if !g.cli {
		return g.goLog(ref, n)
	}
	out, err := g.run(ctx, "log", "-n", strconv.Itoa(n), "--format=%H%x00%s%x00%D%x00", ref, "--")
	if err != nil {
		return nil, err
	}
	var commits []Commit
	fields := strings.Split(string(out), "\x00")
	for i := 0; i+2 < len(fields); i += 3 {
		commit := Commit{Hash: strings.TrimSpace(fields[i]), Subject: fields[i+1]}
		for ref := range strings.SplitSeq(fields[i+2], ", ") {
			if ref = strings.TrimPrefix(strings.TrimSpace(ref), "HEAD -> "); ref != "" {
				commit.Refs = append(commit.Refs, strings.TrimPrefix(ref, "tag: "))
			}
		}
		commits = append(commits, commit)
	}
	return commits, nil
}

// Show describes one commit: who made it, when, its message, and its diff
// within paths, or with stat only a summary of what it changed.
func (g *Git) Show(ctx context.Context, ref string, stat bool, paths ...string) (string, error) {
	if ref == "" {
		ref = "HEAD"
	}
	if !g.cli {
		return g.goShow(ref, stat, paths)
	}
	args := []string{literalPathspecs, showCmd, "--no-ext-diff", "--no-textconv", noColorFlag}
	if stat {
		args = append(args, "--stat")
	}
	out, err := g.run(ctx, append(append(args, ref, "--"), paths...)...)
	return string(out), err
}

func (g *Git) ShowStat(ctx context.Context, ref string, paths ...string) (string, []FileStat, error) {
	if ref == "" {
		ref = "HEAD"
	}
	if !g.cli {
		return g.goShowStat(ref, paths)
	}
	header, err := g.run(ctx, append([]string{literalPathspecs, showCmd, "--no-patch", noColorFlag, ref, "--"}, paths...)...)
	if err != nil {
		return "", nil, err
	}
	out, err := g.run(ctx, append([]string{literalPathspecs, showCmd, "--numstat", "-z", "--format=", "--no-renames", commitRevision(ref), "--"}, paths...)...)
	if err != nil {
		return "", nil, err
	}
	text := strings.TrimRight(string(header), "\n")
	if text != "" {
		text += "\n\n"
	}
	return text, parseNumstat(out), nil
}

// FileAt is a file, by its path from Dir, as the commit rev has it.
func (g *Git) FileAt(ctx context.Context, rev, name string) ([]byte, error) {
	if strings.HasPrefix(rev, "-") {
		return nil, fmt.Errorf("git: %q is not a revision", rev)
	}
	if !g.cli {
		return g.goFileAt(rev, name)
	}
	return g.run(ctx, showCmd, rev+":./"+filepath.ToSlash(name))
}

// Add stages paths as they are in the working tree, gone ones included.
func (g *Git) Add(ctx context.Context, paths ...string) error {
	if !g.cli {
		return g.goAdd(paths)
	}
	// A path gone from the working tree whose removal is already staged,
	// such as the source of a git mv, matches nothing git add looks at.
	var present, gone []string
	for _, path := range paths {
		if _, err := os.Lstat(filepath.Join(g.Dir, filepath.FromSlash(path))); errors.Is(err, os.ErrNotExist) {
			gone = append(gone, path)
		} else {
			present = append(present, path)
		}
	}
	if len(gone) > 0 {
		if _, err := g.run(ctx, append([]string{literalPathspecs, "rm", cachedFlag, quietFlag, "--ignore-unmatch", "--"}, gone...)...); err != nil {
			return err
		}
	}
	if len(present) == 0 {
		return nil
	}
	_, err := g.run(ctx, append([]string{literalPathspecs, "add", "--all", "--"}, present...)...)
	return err
}

// Commit commits paths as they are in the working tree, and nothing else
// that is staged, and returns the new commit.
func (g *Git) Commit(ctx context.Context, message string, paths ...string) (string, error) {
	if !g.cli {
		return g.goCommit(message, paths)
	}
	if err := g.Add(ctx, paths...); err != nil {
		return "", err
	}
	args := append([]string{literalPathspecs, "commit", quietFlag, "--no-verify", "--message", message, "--"}, paths...)
	if !g.Named(ctx) {
		args = append([]string{"-c", "user.name=" + UnnamedAuthor, "-c", "user.email=" + unnamedEmail}, args...)
	}
	if _, err := g.run(ctx, args...); err != nil {
		return "", err
	}
	return g.Head(ctx)
}

// UnnamedAuthor is who commits where Git was never told the user's name.
const (
	UnnamedAuthor = "endmin"
	unnamedEmail  = "endmin@localhost"
)

// Named says whether Git knows whose commits it makes here.
func (g *Git) Named(ctx context.Context) bool {
	if g.cli {
		_, err := g.run(ctx, "var", "GIT_AUTHOR_IDENT")
		return err == nil
	}
	repo, _, err := g.repo()
	return err == nil && g.signature(repo).Email != unnamedEmail
}

// Init makes Dir a Git repository.
func (g *Git) Init(ctx context.Context) error {
	if !g.cli {
		return g.goInit()
	}
	_, err := g.run(ctx, "init", quietFlag)
	return err
}

func split(out []byte) []string {
	var files []string
	for name := range bytes.SplitSeq(out, []byte{0}) {
		if len(name) > 0 {
			files = append(files, string(name))
		}
	}
	return files
}
