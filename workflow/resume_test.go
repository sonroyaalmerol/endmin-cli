package workflow

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/acptest"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	endminworkflow "github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

const (
	resumeRun     = "run-AbCdEf"
	resumeSession = "session-resume-1"
)

func waitEvents(t *testing.T, log *eventLog, kind EventType, base int) {
	t.Helper()
	acptest.WaitFor(t, 10*time.Second, func() bool { return log.count(kind) > base }, string(kind))
}

func resumeFixture(t *testing.T, log *eventLog, prepare func(*acptest.Host), mutate func(*Options)) *hostFixture {
	t.Helper()
	fakeHost := acptest.NewHost()
	if prepare != nil {
		prepare(fakeHost)
	}
	return newFixtureWith(t, fakeHost, func(opts *Options) {
		if log != nil {
			opts.Events = log.sink
		}
		if mutate != nil {
			mutate(opts)
		}
	})
}

func resumeStore(t *testing.T, f *hostFixture) endminworkflow.Store {
	t.Helper()
	store, err := endminworkflow.Open(f.host.opts.AgentDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func seedResumeRun(t *testing.T, store endminworkflow.Store, state endminworkflow.State) {
	t.Helper()
	if state.Outcome != "" {
		runDir := store.RunDir(resumeRun)
		if err := store.WriteFile(filepath.Join(runDir, "task.md"), []byte("Ship the parser rewrite\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		artifact := store.ArtifactPath(resumeRun, state.Stage)
		if err := store.WriteFile(artifact, []byte(validHandoff), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := store.WriteFile(artifact+".outcome", []byte(string(state.Outcome)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SaveState(resumeRun, state); err != nil {
		t.Fatal(err)
	}
}

func knownResumeHost(fakeHost *acptest.Host) {
	fakeHost.SetScript(acptest.Script{Delay: 5 * time.Millisecond, KnownSessions: []string{resumeSession}})
}

func waitState(t *testing.T, store endminworkflow.Store, check func(endminworkflow.State) bool) endminworkflow.State {
	t.Helper()
	var got endminworkflow.State
	acptest.WaitFor(t, 10*time.Second, func() bool {
		state, err := store.ReadState(resumeRun)
		if err != nil {
			return false
		}
		got = state
		return check(state)
	}, "the workflow state")
	return got
}

func TestResumeSameSessionIdle(t *testing.T) {
	log := &eventLog{}
	f := resumeFixture(t, log, knownResumeHost, func(opts *Options) {
		opts.Resume = &Resume{SessionID: resumeSession, Entries: stageEntries(endmin.StageResearch)}
	})
	store := resumeStore(t, f)
	seedResumeRun(t, store, endminworkflow.State{SessionID: resumeSession, Stage: endmin.StageResearch, Attempt: 1})
	if got := f.host.SessionID(); got != resumeSession {
		t.Fatalf("session = %q, want %q", got, resumeSession)
	}
	if got := len(f.fake.Resumes()); got != 1 {
		t.Fatalf("resume calls = %d, want 1", got)
	}
	base := log.count(EventUIStatus)
	if err := f.host.Resume(); err != nil {
		t.Fatal(err)
	}
	waitEvents(t, log, EventUIStatus, base)
	if prompts := f.fake.Prompts(); len(prompts) != 0 {
		t.Fatalf("prompts = %v, want none", acptest.PromptTexts(prompts))
	}
	snapshot := f.host.Snapshot()
	if snapshot.SessionID != resumeSession || snapshot.Stage != endmin.StageResearch || !snapshot.Live {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	if len(snapshot.Entries) != 1 || snapshot.Entries[0].Type != endmin.MarkerType {
		t.Fatalf("snapshot entries = %+v", snapshot.Entries)
	}
}

func TestResumeInterruptedSameSession(t *testing.T) {
	f := resumeFixture(t, nil, knownResumeHost, func(opts *Options) {
		opts.Resume = &Resume{SessionID: resumeSession, Entries: stageEntries(endmin.StageResearch), Interrupted: true}
	})
	store := resumeStore(t, f)
	seedResumeRun(t, store, endminworkflow.State{SessionID: resumeSession, Stage: endmin.StageResearch, Attempt: 1})
	if err := f.host.Resume(); err != nil {
		t.Fatal(err)
	}
	acptest.WaitFor(t, 10*time.Second, func() bool {
		for _, prompt := range acptest.PromptTexts(f.fake.Prompts()) {
			if prompt == continuationPrompt {
				return true
			}
		}
		return false
	}, "the continuation prompt")
	count := 0
	for _, prompt := range acptest.PromptTexts(f.fake.Prompts()) {
		if prompt == continuationPrompt {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("continuation prompts = %d, want 1", count)
	}
	if got := f.host.SessionID(); got != resumeSession {
		t.Fatalf("session = %q, want %q", got, resumeSession)
	}
}

func TestResumeDisabledRestartsStage(t *testing.T) {
	log := &eventLog{}
	f := resumeFixture(t, log, func(fakeHost *acptest.Host) {
		fakeHost.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
		fakeHost.DisableResume()
	}, func(opts *Options) {
		opts.Resume = &Resume{SessionID: resumeSession, Entries: stageEntries(endmin.StageResearch)}
	})
	if got := f.host.SessionID(); got == resumeSession {
		t.Fatal("the host must not reattach when resume is unavailable")
	}
	store := resumeStore(t, f)
	seedResumeRun(t, store, endminworkflow.State{SessionID: resumeSession, Stage: endmin.StageResearch})
	notices := log.count(EventUINotify)
	if err := f.host.Resume(); err != nil {
		t.Fatal(err)
	}
	acptest.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.Prompts()) > 0 }, "the kickoff prompt")
	state := waitState(t, store, func(state endminworkflow.State) bool {
		return state.SessionID == f.host.SessionID() && state.Attempt == 1
	})
	if state.Stage != endmin.StageResearch {
		t.Fatalf("stage = %d, want research", state.Stage)
	}
	prompts := acptest.PromptTexts(f.fake.Prompts())
	if !strings.Contains(prompts[0], "Endmin Research (") {
		t.Fatalf("prompts = %q, want the research kickoff", prompts)
	}
	acptest.WaitFor(t, 10*time.Second, func() bool { return log.count(EventUINotify) > notices }, "the reattach warning")
}

func TestResumeCompletedRun(t *testing.T) {
	log := &eventLog{}
	f := resumeFixture(t, log, knownResumeHost, func(opts *Options) {
		opts.Resume = &Resume{SessionID: resumeSession, Entries: stageEntries(endmin.StageResearch)}
	})
	store := resumeStore(t, f)
	seedResumeRun(t, store, endminworkflow.State{SessionID: resumeSession, Stage: endmin.StageResearch, Attempt: 1, Completed: true})
	base := log.count(EventUIStatus)
	if err := f.host.Resume(); err != nil {
		t.Fatal(err)
	}
	waitEvents(t, log, EventUIStatus, base)
	if prompts := f.fake.Prompts(); len(prompts) != 0 {
		t.Fatalf("prompts = %v, want none", acptest.PromptTexts(prompts))
	}
	if got := f.host.SessionID(); got != resumeSession {
		t.Fatalf("session = %q, want %q", got, resumeSession)
	}
}

func TestResumeSavedOutcomeAdvances(t *testing.T) {
	f := resumeFixture(t, nil, knownResumeHost, func(opts *Options) {
		opts.Resume = &Resume{SessionID: resumeSession, Entries: stageEntries(endmin.StageResearch)}
	})
	store := resumeStore(t, f)
	seedResumeRun(t, store, endminworkflow.State{SessionID: resumeSession, Stage: endmin.StageResearch, Attempt: 1, Outcome: endminworkflow.OutcomeAdvance})
	if err := f.host.Resume(); err != nil {
		t.Fatal(err)
	}
	state := waitState(t, store, func(state endminworkflow.State) bool { return state.Stage == endmin.StageDesign })
	if state.Outcome != "" {
		t.Fatalf("outcome after advancing = %q, want empty", state.Outcome)
	}
	acptest.WaitFor(t, 10*time.Second, func() bool { return len(f.fake.Prompts()) > 0 }, "the design kickoff")
	prompts := acptest.PromptTexts(f.fake.Prompts())
	if !strings.Contains(prompts[0], "Endmin Design (") {
		t.Fatalf("prompts = %q, want the design kickoff", prompts)
	}
}

func TestResumeSavedOutcomeRebinds(t *testing.T) {
	f := resumeFixture(t, nil, func(fakeHost *acptest.Host) {
		fakeHost.SetScript(acptest.Script{Delay: 5 * time.Millisecond})
		fakeHost.DisableResume()
	}, func(opts *Options) {
		opts.Resume = &Resume{SessionID: resumeSession, Entries: stageEntries(endmin.StageResearch)}
	})
	if got := f.host.SessionID(); got == resumeSession {
		t.Fatal("the host must not reattach when resume is unavailable")
	}
	store := resumeStore(t, f)
	seedResumeRun(t, store, endminworkflow.State{SessionID: resumeSession, Stage: endmin.StageResearch, Attempt: 1, Outcome: endminworkflow.OutcomeAdvance})
	if err := f.host.Resume(); err != nil {
		t.Fatal(err)
	}
	state := waitState(t, store, func(state endminworkflow.State) bool { return state.Stage == endmin.StageDesign })
	if state.SessionID != f.host.SessionID() {
		t.Fatalf("state session = %q, want %q", state.SessionID, f.host.SessionID())
	}
}
