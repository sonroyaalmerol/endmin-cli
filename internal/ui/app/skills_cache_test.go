package app

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
)

type skillReads struct{ n int }

func newSkillsApp(t testing.TB, now *time.Time) (*App, *skillReads) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	a := New(ctx, Options{
		Cwd:    "/work/one",
		Home:   "/home/tester",
		Files:  func(context.Context, string) ([]string, error) { return nil, nil },
		Branch: func(context.Context, string) string { return "main" },
	})
	t.Cleanup(a.closeDone)
	reads := &skillReads{}
	a.now = func() time.Time { return *now }
	a.skillsRead = func(string, string) []core.SkillCommand {
		reads.n++
		return []core.SkillCommand{{Name: "pdf", Description: "read PDFs"}}
	}
	return a, reads
}

func TestCommandsReadSkillsOnceAcrossPaint(t *testing.T) {
	now := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	a, reads := newSkillsApp(t, &now)
	a.paint()
	a.paint()
	a.commands()
	a.paint()
	if reads.n != 1 {
		t.Fatalf("skills were read %d times across repeated paint and commands calls, want 1", reads.n)
	}
	if !slices.ContainsFunc(a.commands(), func(c command) bool { return c.name == "/pdf" && c.desc == "skill: read PDFs" }) {
		t.Fatalf("commands = %+v, want the cached /pdf skill command", a.commands())
	}
}

func TestCommandsCacheEmptySkillList(t *testing.T) {
	now := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	a, reads := newSkillsApp(t, &now)
	a.skillsRead = func(string, string) []core.SkillCommand {
		reads.n++
		return nil
	}
	a.commands()
	a.paint()
	if reads.n != 1 {
		t.Fatalf("an empty skill list was read %d times, want 1", reads.n)
	}
}

func TestCommandsRefreshSkillsAtRefreshInterval(t *testing.T) {
	now := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	a, reads := newSkillsApp(t, &now)
	a.commands()
	now = now.Add(skillRefresh - time.Nanosecond)
	a.commands()
	if reads.n != 1 {
		t.Fatalf("skills were read %d times before %s passed, want 1", reads.n, skillRefresh)
	}
	now = now.Add(time.Nanosecond)
	a.commands()
	if reads.n != 2 {
		t.Fatalf("skills were read %d times at %s, want 2", reads.n, skillRefresh)
	}
}

func TestCommandsRefreshSkillsWhenAgentDirOrCwdChanges(t *testing.T) {
	now := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	a, reads := newSkillsApp(t, &now)
	a.commands()
	a.opts.Cwd = "/work/two"
	a.commands()
	if reads.n != 2 {
		t.Fatalf("skills were read %d times after changing Cwd, want 2", reads.n)
	}
	a.opts.AgentDir = "/work/agent"
	a.commands()
	if reads.n != 3 {
		t.Fatalf("skills were read %d times after changing AgentDir, want 3", reads.n)
	}
}

func TestEnterInvalidatesSkills(t *testing.T) {
	now := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	a, reads := newSkillsApp(t, &now)
	a.commands()
	a.enter(a.opts.Cwd, nil)
	a.commands()
	if reads.n != 2 {
		t.Fatalf("skills were read %d times after enter, want 2", reads.n)
	}
}

func TestResetSessionInvalidatesSkills(t *testing.T) {
	now := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	a, reads := newSkillsApp(t, &now)
	a.commands()
	a.resetSession()
	a.commands()
	if reads.n != 2 {
		t.Fatalf("skills were read %d times after resetSession, want 2", reads.n)
	}
}

func TestSettingsCommandInvalidatesSkills(t *testing.T) {
	now := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	a, reads := newSkillsApp(t, &now)
	a.commands()
	a.submit("/settings", false, core.Attached{})
	a.commands()
	if reads.n != 2 {
		t.Fatalf("skills were read %d times after /settings, want 2", reads.n)
	}
}

func TestSkillsCommandInvalidatesSkills(t *testing.T) {
	now := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	a, reads := newSkillsApp(t, &now)
	a.run = newFakeRun()
	a.commands()
	a.submit("/skills", false, core.Attached{})
	a.commands()
	if reads.n != 2 {
		t.Fatalf("skills were read %d times after /skills, want 2", reads.n)
	}
}
