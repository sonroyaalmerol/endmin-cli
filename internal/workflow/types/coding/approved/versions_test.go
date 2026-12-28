package approved

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

type project struct {
	t     *testing.T
	root  string
	run   string
	store workflow.Store
}

func newProject(t *testing.T) project {
	t.Helper()
	p := project{t: t, root: t.TempDir(), store: workflow.New(t.TempDir(), nil)}
	t.Cleanup(func() {
		if err := p.store.Close(); err != nil {
			t.Error(err)
		}
	})
	run, _, err := p.store.CreateRun(workflow.CreateRunOpts{Cwd: p.root})
	if err != nil {
		t.Fatal(err)
	}
	p.run = run
	return p
}

func (p project) write(name, text string) {
	p.t.Helper()
	if err := os.WriteFile(filepath.Join(p.root, name), []byte(text), 0o600); err != nil {
		p.t.Fatal(err)
	}
}

func (p project) read(name string) Versions {
	p.t.Helper()
	versions, err := Read(p.root, []string{name})
	if err != nil {
		p.t.Fatal(err)
	}
	return versions
}

func (p project) approve(name string) {
	p.t.Helper()
	if err := p.read(name).Keep(p.store, p.run, Reviewed); err != nil {
		p.t.Fatal(err)
	}
}

func (p project) since(name string) (string, []string) {
	p.t.Helper()
	diff, unseen, err := p.read(name).Diff(p.store, p.run, Reviewed, []string{name})
	if err != nil {
		p.t.Fatal(err)
	}
	return diff, unseen
}

func TestAnApprovedFileIsDiffedAgainstWhatWasApproved(t *testing.T) {
	p := newProject(t)
	p.write("a.go", "one\n")
	p.approve("a.go")
	p.write("a.go", "one\ntwo\n")
	diff, unseen := p.since("a.go")
	if len(unseen) != 0 || !strings.Contains(diff, "+two") || strings.Contains(diff, "+one") {
		t.Fatalf("diff = %q, unseen = %v; want only the line added after approval", diff, unseen)
	}
}

func TestADeletedApprovedFileIsDiffedAsRemoved(t *testing.T) {
	p := newProject(t)
	p.write("a.go", "one\n")
	p.approve("a.go")
	if err := os.Remove(filepath.Join(p.root, "a.go")); err != nil {
		t.Fatal(err)
	}
	diff, unseen := p.since("a.go")
	if len(unseen) != 0 || !strings.Contains(diff, "deleted file") || !strings.Contains(diff, "-one") {
		t.Fatalf("diff = %q, unseen = %v; want the approved content removed", diff, unseen)
	}
}

func TestAFileNoReviewApprovedIsLeftToTheFullDiff(t *testing.T) {
	p := newProject(t)
	p.write("a.go", "one\n")
	diff, unseen := p.since("a.go")
	if diff != "" || !slices.Equal(unseen, []string{"a.go"}) {
		t.Fatalf("diff = %q, unseen = %v; want a.go unseen", diff, unseen)
	}
}

func TestOnlyAFileWithinTheSizeLimitIsKept(t *testing.T) {
	p := newProject(t)
	p.write("fits", strings.Repeat("x", maxVersionBytes))
	p.approve("fits")
	p.write("big", strings.Repeat("x", maxVersionBytes+1))
	p.approve("big")
	_, fits := p.since("fits")
	_, big := p.since("big")
	if len(fits) != 0 || !slices.Equal(big, []string{"big"}) {
		t.Fatalf("unseen at the limit = %v, over it = %v; want only the file over it unseen", fits, big)
	}
}

func TestReviewIncludesAnExecutableBitChange(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no Unix executable bits")
	}
	p := newProject(t)
	p.write("run", "echo ok")
	p.approve("run")
	if err := os.Chmod(filepath.Join(p.root, "run"), 0700); err != nil {
		t.Fatal(err)
	}
	diff, unseen := p.since("run")
	if len(unseen) != 0 || !strings.Contains(diff, "100755") {
		t.Fatalf("mode change missing from %q", diff)
	}
}
func TestOversizedApprovalInvalidatesAnEarlierSnapshot(t *testing.T) {
	p := newProject(t)
	p.write("file", "old")
	p.approve("file")
	p.write("file", strings.Repeat("x", maxVersionBytes+1))
	p.approve("file")
	p.write("file", "old")
	if _, unseen := p.since("file"); !slices.Equal(unseen, []string{"file"}) {
		t.Fatal("used the superseded snapshot")
	}
}

func TestCurrentApprovalsExpireOnChange(t *testing.T) {
	p := newProject(t)
	p.write("x.go", "version one")
	p.approve("x.go")
	current, err := p.read("x.go").Current(p.store, p.run)
	if err != nil || !current["x.go"] {
		t.Fatal(current, err)
	}
	p.write("x.go", "version two")
	current, err = p.read("x.go").Current(p.store, p.run)
	if err != nil || current["x.go"] {
		t.Fatal(current, err)
	}
}
