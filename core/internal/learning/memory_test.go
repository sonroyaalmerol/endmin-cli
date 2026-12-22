package learning

import "testing"

func TestOlderReminderSampleDoesNotClaimAnotherRefresh(t *testing.T) {
	m := &Memory{track: memoryTrack{version: 5, compacted: 2}}
	refresh, _ := m.claimReminder(6, 2, nil, nil)
	if !refresh {
		t.Fatal("sample with the newer store version = no refresh, want a refresh")
	}
	refresh, _ = m.claimReminder(5, 2, nil, nil)
	if refresh {
		t.Fatal("sample taken before the newer claim = a second refresh, want none")
	}
	if m.track.version != 6 || m.track.compacted != 2 {
		t.Fatalf("track = version %d compaction %d, want version 6 compaction 2", m.track.version, m.track.compacted)
	}
}

func TestOlderVersionSampleKeepsHigherVersion(t *testing.T) {
	m := &Memory{track: memoryTrack{version: 5, compacted: 1}}
	refresh, _ := m.claimReminder(4, 2, nil, nil)
	if !refresh {
		t.Fatal("sample with the newer compaction = no refresh, want a refresh")
	}
	if m.track.version != 5 {
		t.Fatalf("track.version = %d, want 5 kept from the earlier claim", m.track.version)
	}
	refresh, _ = m.claimReminder(5, 2, nil, nil)
	if refresh {
		t.Fatal("sample at version 5 and compaction 2 = a second refresh, want none")
	}
}

func TestOlderCompactionSampleKeepsHigherCompaction(t *testing.T) {
	m := &Memory{track: memoryTrack{version: 5, compacted: 6}}
	refresh, _ := m.claimReminder(6, 3, nil, nil)
	if !refresh {
		t.Fatal("sample with the newer store version = no refresh, want a refresh")
	}
	if m.track.compacted != 6 {
		t.Fatalf("track.compacted = %d, want 6 kept from the earlier claim", m.track.compacted)
	}
	refresh, _ = m.claimReminder(6, 6, nil, nil)
	if refresh {
		t.Fatal("sample at version 6 and compaction 6 = a second refresh, want none")
	}
}
