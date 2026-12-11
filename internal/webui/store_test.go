package webui

import (
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
)

func addClosedRecord(t *testing.T, s *store, id string) *record {
	t.Helper()
	ch := make(chan core.Event)
	rec := newRecord(ch, nil, id, core.Task{Text: id}, time.Now())
	close(ch)
	s.add(rec)
	eventually(t, rec.isEnded)
	return rec
}

func TestStoreListNewestFirst(t *testing.T) {
	s := newStore(10)
	defer s.close()
	addClosedRecord(t, s, "run-1")
	addClosedRecord(t, s, "run-2")
	addClosedRecord(t, s, "run-3")
	list := s.list()
	if len(list) != 3 {
		t.Fatalf("runs = %d, want 3", len(list))
	}
	for i, want := range []string{"run-3", "run-2", "run-1"} {
		if list[i].runID != want {
			t.Fatalf("run %d = %q, want %q", i, list[i].runID, want)
		}
	}
}

func TestStoreEvictsEndedRuns(t *testing.T) {
	s := newStore(2)
	addClosedRecord(t, s, "run-1")
	addClosedRecord(t, s, "run-2")
	addClosedRecord(t, s, "run-3")
	eventually(t, func() bool {
		list := s.list()
		if len(list) != 2 {
			return false
		}
		if _, ok := s.get("run-1"); ok {
			return false
		}
		return list[0].runID == "run-3" && list[1].runID == "run-2"
	})
	s.close()
}

func TestStoreKeepsRunningRuns(t *testing.T) {
	s := newStore(1)
	ch := make(chan core.Event)
	rec := newRecord(ch, nil, "run-live", core.Task{Text: "live"}, time.Now())
	s.add(rec)
	defer func() {
		close(ch)
		s.close()
	}()
	eventually(t, func() bool {
		_, ok := s.get("run-live")
		return ok
	})
	other := addClosedRecord(t, s, "run-done")
	if _, ok := s.get(other.runID); !ok {
		t.Fatal("closed run missing")
	}
	if _, ok := s.get("run-live"); !ok {
		t.Fatal("running run evicted")
	}
}

func TestStoreGetUnknown(t *testing.T) {
	s := newStore(1)
	defer s.close()
	if _, ok := s.get("missing"); ok {
		t.Fatal("expected miss")
	}
}
