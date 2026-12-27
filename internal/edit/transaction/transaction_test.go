package transaction

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

var errDiskFull = errors.New("disk full")

type project struct {
	t    *testing.T
	root string
}

func newProject(t *testing.T, names ...string) project {
	t.Helper()
	p := project{t: t, root: t.TempDir()}
	for _, name := range names {
		p.put(name, "old "+name+"\n")
	}
	return p
}

func (p project) put(name, content string) {
	p.t.Helper()
	if err := os.WriteFile(filepath.Join(p.root, name), []byte(content), 0o640); err != nil {
		p.t.Fatal(err)
	}
}

func (p project) expect(name, want string) {
	p.t.Helper()
	content, err := os.ReadFile(filepath.Join(p.root, name))
	if err != nil {
		p.t.Fatal(err)
	}
	if string(content) != want {
		p.t.Errorf("%s = %q, want %q", name, content, want)
	}
}

func (p project) edited(names ...string) []*File {
	p.t.Helper()
	files := make([]*File, 0, len(names))
	for _, name := range names {
		file, err := Open(filepath.Join(p.root, name), name)
		if err != nil {
			p.t.Fatal(err)
		}
		file.After = strings.Replace(file.Before, "old", "new", 1)
		files = append(files, file)
	}
	return files
}

func expectStatuses(t *testing.T, err error, want ...Status) *Failure {
	t.Helper()
	var failure *Failure
	if !errors.As(err, &failure) {
		t.Fatalf("err = %v, want a *Failure that says what became of each file", err)
	}
	var got []Status
	for _, file := range failure.Files {
		got = append(got, file.Status)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("statuses = %q, want %q", got, want)
	}
	return failure
}

func beforeWrite(name string, act func() error) writeFile {
	acted := false
	return func(path string, content []byte, mode fs.FileMode) error {
		if filepath.Base(path) == name && !acted {
			acted = true
			if err := act(); err != nil {
				return err
			}
		}
		return fileio.WriteAtomic(path, content, mode)
	}
}

func TestApplyWritesEveryFileAndKeepsLineEndingsAndMode(t *testing.T) {
	p := newProject(t, "a.txt")
	p.put("crlf.txt", "old\r\nline\r\n")
	info, err := os.Stat(filepath.Join(p.root, "crlf.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if err := Apply(t.Context(), p.edited("a.txt", "crlf.txt")); err != nil {
		t.Fatal(err)
	}
	p.expect("a.txt", "new a.txt\n")
	p.expect("crlf.txt", "new\r\nline\r\n")
	after, err := os.Stat(filepath.Join(p.root, "crlf.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if after.Mode() != info.Mode() {
		t.Errorf("mode = %v, want %v kept", after.Mode(), info.Mode())
	}
}

func TestAFailedWriteRestoresTheFilesWrittenBeforeIt(t *testing.T) {
	p := newProject(t, "a", "b", "c")
	err := apply(t.Context(), p.edited("a", "b", "c"), beforeWrite("b", func() error { return errDiskFull }))
	if !errors.Is(err, errDiskFull) {
		t.Errorf("err = %v, want the cause of the failure", err)
	}
	expectStatuses(t, err, Restored, Restored, Untouched)
	for _, name := range []string{"a", "b", "c"} {
		p.expect(name, "old "+name+"\n")
	}
}

func TestAWriteThatFailsAfterReplacingTheFileIsRestoredToo(t *testing.T) {
	p := newProject(t, "a", "b")
	failed := false
	err := apply(t.Context(), p.edited("a", "b"), func(path string, content []byte, mode fs.FileMode) error {
		err := fileio.WriteAtomic(path, content, mode)
		if filepath.Base(path) == "b" && !failed {
			failed = true
			return errors.Join(err, errDiskFull)
		}
		return err
	})
	expectStatuses(t, err, Restored, Restored)
	p.expect("b", "old b\n")
}

func TestRollbackLeavesAConcurrentUserChangeAlone(t *testing.T) {
	p := newProject(t, "a", "b")
	err := apply(t.Context(), p.edited("a", "b"), beforeWrite("b", func() error {
		p.put("a", "the user's\n")
		return errDiskFull
	}))
	expectStatuses(t, err, Kept, Restored)
	p.expect("a", "the user's\n")
}

func TestRollbackDoesNotBringBackAFileTheUserRemoved(t *testing.T) {
	p := newProject(t, "a", "b")
	removed := filepath.Join(p.root, "a")
	err := apply(t.Context(), p.edited("a", "b"), beforeWrite("b", func() error {
		return errors.Join(os.Remove(removed), errDiskFull)
	}))
	expectStatuses(t, err, Kept, Restored)
	if _, err := os.Stat(removed); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stat = %v, want the removed file to stay removed", err)
	}
}

func TestAUserChangeBetweenTwoWritesStopsTheTransaction(t *testing.T) {
	p := newProject(t, "a", "b")
	err := apply(t.Context(), p.edited("a", "b"), beforeWrite("a", func() error {
		p.put("b", "the user's\n")
		return nil
	}))
	if !errors.Is(err, ErrChanged) {
		t.Errorf("err = %v, want ErrChanged", err)
	}
	expectStatuses(t, err, Restored, Untouched)
	p.expect("a", "old a\n")
	p.expect("b", "the user's\n")
}

func TestAChangeBeforeTheFirstWriteWritesNothing(t *testing.T) {
	p := newProject(t, "a", "b")
	files := p.edited("a", "b")
	p.put("b", "the user's\n")
	err := apply(t.Context(), files, func(path string, _ []byte, _ fs.FileMode) error {
		t.Errorf("wrote %s, want every file checked before the first write", path)
		return nil
	})
	expectStatuses(t, err, Untouched, Untouched)
	if !strings.Contains(err.Error(), "No file was written") {
		t.Errorf("err = %q, want it to say that no file was written", err)
	}
}

func TestAFileThatCannotBeRestoredIsReported(t *testing.T) {
	p := newProject(t, "a", "b")
	broken := false
	err := apply(t.Context(), p.edited("a", "b"), func(path string, content []byte, mode fs.FileMode) error {
		broken = broken || filepath.Base(path) == "b"
		if broken {
			return errDiskFull
		}
		return fileio.WriteAtomic(path, content, mode)
	})
	failure := expectStatuses(t, err, Unrestored, Restored)
	if !errors.Is(failure.Files[0].Err, errDiskFull) || !strings.Contains(err.Error(), "a: NOT restored") {
		t.Errorf("err = %q, want it to name a as not restored and say why", err)
	}
	p.expect("a", "new a\n")
}

func TestCancellationBetweenTwoWritesRollsBack(t *testing.T) {
	p := newProject(t, "a", "b")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := apply(ctx, p.edited("a", "b"), beforeWrite("a", func() error {
		cancel()
		return nil
	}))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	expectStatuses(t, err, Restored, Untouched)
	p.expect("a", "old a\n")
}

func TestAFileGivenTwiceIsRefused(t *testing.T) {
	p := newProject(t, "a")
	if err := Apply(t.Context(), p.edited("a", "a")); !errors.Is(err, ErrRepeated) {
		t.Fatalf("err = %v, want ErrRepeated", err)
	}
	p.expect("a", "old a\n")
}
