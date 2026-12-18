package backup

import (
	"testing"
	"time"
)

func TestRetentionKeepsRecentDailyFirstAndNewest(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.Local)
	at := func(hoursAgo int, host string, n byte) Snapshot {
		return Snapshot{ID: ID{n}, Time: now.Add(-time.Duration(hoursAgo) * time.Hour), Hostname: host, Paths: []string{"/etc/app"}}
	}
	snapshots := []Snapshot{
		at(24*60, "a", 1), // the first of a: stays as the state before any change
		at(24*40, "a", 2), // older than daily: goes
		at(24*10+3, "a", 3),
		at(24*10+1, "a", 4), // the newest of its day: stays
		at(24*2, "b", 5),    // the first of b
		at(30, "a", 6),      // recent: stays
		at(1, "a", 7),
	}
	keep := retain(snapshots, Policy{KeepAll: 48 * time.Hour, KeepDaily: 30 * 24 * time.Hour}, now)
	for n, want := range map[byte]bool{1: true, 2: false, 3: false, 4: true, 5: true, 6: true, 7: true} {
		if keep[ID{n}] != want {
			t.Errorf("snapshot %d kept = %v, want %v", n, keep[ID{n}], want)
		}
	}
	order := dropOrder(snapshots)
	if len(order) != 6 || order[0].ID != (ID{2}) || order[len(order)-1].ID != (ID{5}) {
		t.Errorf("drop order = %v; want the oldest plain one first, firsts last, the newest never", order)
	}
}
