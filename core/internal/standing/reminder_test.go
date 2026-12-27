package standing_test

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/standing"
)

const block = "where the run stands"

func present() string { return block }

func absent() string { return "" }

func room(string) bool { return true }

func noRoom(string) bool { return false }

func at(run string, stage int, compaction uint64) standing.Scope {
	return standing.Scope{RunID: run, Stage: stage, Compaction: compaction}
}

func TestClaimStaysSilentWithoutACompaction(t *testing.T) {
	var reminder standing.Reminder
	if got := reminder.Claim(at("run-a", 1, 0), present, room); got != "" {
		t.Fatalf("claim = %q, want nothing while the kickoff is still in the session", got)
	}
}

func TestClaimGivesTheBlockOncePerCompaction(t *testing.T) {
	var reminder standing.Reminder
	got := []string{
		reminder.Claim(at("run-a", 1, 1), present, room),
		reminder.Claim(at("run-a", 1, 1), present, room),
		reminder.Claim(at("run-a", 1, 2), present, room),
	}
	if got[0] != block || got[1] != "" || got[2] != block {
		t.Fatalf("claims = %q, want the block for generation 1, no repeat, then the block for generation 2", got)
	}
}

func TestClaimCountsCompactionsPerRun(t *testing.T) {
	var reminder standing.Reminder
	reminder.Claim(at("run-a", 1, 3), present, room)
	if got := reminder.Claim(at("run-b", 1, 1), present, room); got != block {
		t.Fatalf("claim = %q, want the block: generation 3 of another run says nothing about this one", got)
	}
}

func TestClaimCountsCompactionsPerStage(t *testing.T) {
	var reminder standing.Reminder
	reminder.Claim(at("run-a", 1, 3), present, room)
	if got := reminder.Claim(at("run-a", 2, 1), present, room); got != block {
		t.Fatalf("claim = %q, want the block: generation 3 of another stage says nothing about this one", got)
	}
}

func TestClaimGivesAnOwedBlockOnceWithoutACompaction(t *testing.T) {
	var reminder standing.Reminder
	reminder.Reset(true)
	first, second := reminder.Claim(at("run-a", 1, 0), present, room), reminder.Claim(at("run-a", 1, 0), present, room)
	if first != block || second != "" {
		t.Fatalf("claims = %q then %q, want an owed block once", first, second)
	}
}

func TestResetForgetsTheGenerationOfTheSessionBefore(t *testing.T) {
	var reminder standing.Reminder
	reminder.Claim(at("run-a", 1, 5), present, room)
	reminder.Reset(false)
	if got := reminder.Claim(at("run-a", 1, 1), present, room); got != block {
		t.Fatalf("claim = %q, want the block at the first compaction of the new session", got)
	}
}

func TestClaimStaysDueWhenThereWasNothingToSay(t *testing.T) {
	var reminder standing.Reminder
	reminder.Claim(at("run-a", 1, 1), absent, room)
	if got := reminder.Claim(at("run-a", 1, 1), present, room); got != block {
		t.Fatalf("claim = %q, want the block once there is one, as none was given for generation 1", got)
	}
}

func TestClaimStaysDueWhenTheBlockDidNotFit(t *testing.T) {
	var reminder standing.Reminder
	refused := reminder.Claim(at("run-a", 1, 1), present, noRoom)
	if got := reminder.Claim(at("run-a", 1, 1), present, room); refused != "" || got != block {
		t.Fatalf("claims = %q then %q, want nothing without room, then the block", refused, got)
	}
}

func TestConcurrentClaimsGiveOneBlock(t *testing.T) {
	var reminder standing.Reminder
	var given atomic.Int32
	var callers sync.WaitGroup
	for range 16 {
		callers.Go(func() {
			if reminder.Claim(at("run-a", 1, 1), present, room) != "" {
				given.Add(1)
			}
		})
	}
	callers.Wait()
	if got := given.Load(); got != 1 {
		t.Fatalf("%d callers got the block, want 1 per compaction", got)
	}
}
