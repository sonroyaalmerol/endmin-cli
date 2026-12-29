package guard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

type outsideAsker struct {
	answer string
	ok     bool
	asked  []risk.Level
	titles []string
}

func (a *outsideAsker) Select(ctx context.Context, title string, options []string) (string, bool) {
	a.asked = append(a.asked, risk.Of(ctx))
	a.titles = append(a.titles, title)
	return a.answer, a.ok
}

func writeOutsideFile(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("notes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestOutsideAsksOnceForAFolderAndAccessKind(t *testing.T) {
	folder := testkit.OutsideTempDir(t)
	notes := writeOutsideFile(t, filepath.Join(folder, "notes.md"))
	other := writeOutsideFile(t, filepath.Join(folder, "more.md"))
	asker := &outsideAsker{answer: outsideYes, ok: true}
	outside := AskOutside(asker, "")
	for _, path := range []string{notes, other} {
		if err := outside(context.Background(), path, ReadAccess); err != nil {
			t.Fatalf("read of %s = %v, want allowed", path, err)
		}
	}
	if len(asker.asked) != 1 {
		t.Fatalf("reads of one folder asked %d times, want 1", len(asker.asked))
	}
	if err := outside(context.Background(), notes, WriteAccess); err != nil {
		t.Fatalf("write of %s = %v, want allowed", notes, err)
	}
	if len(asker.asked) != 2 {
		t.Fatalf("a write to a folder read before asked %d times in all, want 2: a write is asked apart from a read", len(asker.asked))
	}
	if asker.asked[1] != risk.High {
		t.Fatalf("write asked at %v, want high", asker.asked[1])
	}
}

func TestOutsideAsksToMountAFolderApartFromReadingIt(t *testing.T) {
	folder := testkit.OutsideTempDir(t)
	asker := &outsideAsker{answer: outsideYes, ok: true}
	outside := AskOutside(asker, "")
	for _, mode := range []Access{ReadAccess, MountReadAccess, MountWriteAccess} {
		if err := outside(context.Background(), folder, mode); err != nil {
			t.Fatalf("access %v of %s = %v, want allowed", mode, folder, err)
		}
	}
	if want := []risk.Level{risk.Medium, risk.High, risk.High}; !slices.Equal(asker.asked, want) {
		t.Fatalf("asked at %v, want %v: a mount opens every file, so a read grant must not cover it", asker.asked, want)
	}
	if strings.Contains(asker.titles[0], mountNote) {
		t.Fatalf("read asked %q, want no mount warning: one read opens one file", asker.titles[0])
	}
	if !strings.Contains(asker.titles[1], mountNote) {
		t.Fatalf("read mount asked %q, want the warning %q", asker.titles[1], mountNote)
	}
	if !strings.Contains(asker.titles[2], mountNote) {
		t.Fatalf("write mount asked %q, want the warning %q", asker.titles[2], mountNote)
	}
}

func TestOutsideReadAsksAtMediumRisk(t *testing.T) {
	notes := writeOutsideFile(t, filepath.Join(testkit.OutsideTempDir(t), "notes.md"))
	asker := &outsideAsker{answer: outsideYes, ok: true}
	if err := AskOutside(asker, "")(context.Background(), notes, ReadAccess); err != nil {
		t.Fatal(err)
	}
	if len(asker.asked) != 1 || asker.asked[0] != risk.Medium {
		t.Fatalf("read asked %v, want one question at medium risk", asker.asked)
	}
}

func TestOutsideRefusesSecretsWithoutAsking(t *testing.T) {
	key := writeOutsideFile(t, filepath.Join(testkit.OutsideTempDir(t), ".ssh", "id_rsa"))
	asker := &outsideAsker{answer: outsideYes, ok: true}
	if err := AskOutside(asker, "")(context.Background(), key, ReadAccess); err == nil {
		t.Fatalf("read of secret %s was allowed, want a refusal", key)
	}
	if len(asker.asked) != 0 {
		t.Fatalf("a secret path asked the user %d times, want 0", len(asker.asked))
	}
}

func TestOutsideRefusesTheAgentDirectoryWithoutAsking(t *testing.T) {
	agentDir := testkit.OutsideTempDir(t)
	config := writeOutsideFile(t, filepath.Join(agentDir, "workflows", "plan.toml"))
	asker := &outsideAsker{answer: outsideYes, ok: true}
	if err := AskOutside(asker, agentDir)(context.Background(), config, ReadAccess); err == nil {
		t.Fatalf("read of %s inside the agent directory was allowed, want a refusal", config)
	}
	if len(asker.asked) != 0 {
		t.Fatalf("an agent directory path asked the user %d times, want 0", len(asker.asked))
	}
}

func TestOutsideRefusesWhenNoOneAnswers(t *testing.T) {
	notes := writeOutsideFile(t, filepath.Join(testkit.OutsideTempDir(t), "notes.md"))
	asker := &outsideAsker{}
	err := AskOutside(asker, "")(context.Background(), notes, ReadAccess)
	if !errors.Is(err, ErrOutsideDenied) {
		t.Fatalf("read with no answer = %v, want ErrOutsideDenied", err)
	}
}

func TestOutsideSecondCallerAsksAgainWhenOnlyTheFirstWasCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		folder := testkit.OutsideTempDir(t)
		notes := writeOutsideFile(t, filepath.Join(folder, "notes.md"))
		more := writeOutsideFile(t, filepath.Join(folder, "more.md"))
		firstCtx, cancelFirst := context.WithCancel(context.Background())
		release := make(chan struct{})
		asker := &blockingAsker{release: release, answer: outsideYes}
		outside := AskOutside(asker, "")
		first := make(chan error, 1)
		go func() {
			first <- outside(firstCtx, notes, ReadAccess)
		}()
		synctest.Wait()
		second := make(chan error, 1)
		go func() {
			second <- outside(context.Background(), more, ReadAccess)
		}()
		synctest.Wait()
		cancelFirst()
		synctest.Wait()
		if err := <-first; !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled first read = %v, want context.Canceled", err)
		}
		close(release)
		synctest.Wait()
		if err := <-second; err != nil {
			t.Fatalf("second read after the first was cancelled = %v, want allowed", err)
		}
		if got := asker.count(); got != 2 {
			t.Fatalf("folder asked %d times, want 2: the cancelled question does not answer for the second caller", got)
		}
	})
}

func TestOutsideSharesOnePendingQuestionForConcurrentReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		folder := testkit.OutsideTempDir(t)
		notes := writeOutsideFile(t, filepath.Join(folder, "notes.md"))
		more := writeOutsideFile(t, filepath.Join(folder, "more.md"))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		release := make(chan struct{})
		asker := &blockingAsker{release: release, answer: outsideYes}
		outside := AskOutside(asker, "")
		first := make(chan error, 1)
		go func() {
			first <- outside(ctx, notes, ReadAccess)
		}()
		synctest.Wait()
		second := make(chan error, 1)
		go func() {
			second <- outside(ctx, more, ReadAccess)
		}()
		synctest.Wait()
		if got := asker.count(); got != 1 {
			t.Fatalf("a second read of the folder while the first waits asked %d times in all, want 1 shared question", got)
		}
		close(release)
		synctest.Wait()
		if err := <-first; err != nil {
			t.Fatalf("first read = %v, want allowed", err)
		}
		if err := <-second; err != nil {
			t.Fatalf("second read = %v, want allowed", err)
		}
	})
}

type blockingAsker struct {
	mu      sync.Mutex
	asked   int
	release chan struct{}
	answer  string
}

func (a *blockingAsker) Select(ctx context.Context, title string, options []string) (string, bool) {
	a.mu.Lock()
	a.asked++
	a.mu.Unlock()
	select {
	case <-a.release:
	case <-ctx.Done():
	}
	return a.answer, true
}

func (a *blockingAsker) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.asked
}
