package agyhost

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
)

func TestBumpNudgeMergesIntoDiskSession(t *testing.T) {
	stateDir := t.TempDir()
	path := sessionPath(stateDir, "/repo")
	onError := func(err error) { t.Fatal(err) }
	server := newSession(path, sessionFile{Cwd: "/repo"}, false, func() string { return "sess-1" }, onError)
	server.AppendEntry("custom", "A")
	hook := newSession(path, sessionFile{Cwd: "/repo", Entries: []ports.Entry{{Type: "custom", Data: json.RawMessage(`"B"`)}}}, true, func() string { return "sess-1" }, onError)

	steps := []struct {
		session *session
		want    int
	}{{hook, 1}, {hook, 2}, {server, 3}}
	for i, step := range steps {
		count, err := step.session.BumpNudge("sess-1")
		if err != nil || count != step.want {
			t.Fatalf("step %d: BumpNudge = %d, %v; want %d", i, count, err, step.want)
		}
		disk, found, err := loadSessionFile(path)
		if err != nil || !found || disk.Nudges["sess-1"] != step.want || len(disk.Entries) != 1 || string(disk.Entries[0].Data) != `"A"` {
			t.Fatalf("step %d: disk = %+v (%v, %v), want entry A and nudges %d", i, disk, found, err, step.want)
		}
		if step.session.Nudges("sess-1") != step.want || !step.session.Exists() {
			t.Fatalf("step %d: memory nudges = %d exists = %v", i, step.session.Nudges("sess-1"), step.session.Exists())
		}
	}
	if entries := server.CustomEntries("custom"); len(entries) != 1 || string(entries[0]) != `"A"` {
		t.Fatalf("server entries = %s", entries)
	}

	missing := newSession(filepath.Join(stateDir, "sessions", SessionKey("/other")+sessionFileExt), sessionFile{Cwd: "/other"}, false, func() string { return "sess-2" }, onError)
	if count, err := missing.BumpNudge("sess-2"); err != nil || count != 1 {
		t.Fatalf("first nudge of a new session = %d, %v", count, err)
	}
	if disk, found, err := loadSessionFile(missing.Path()); err != nil || !found || disk.SessionID != "sess-2" || disk.Nudges["sess-2"] != 1 || len(disk.Active) != len(canonicalTools) {
		t.Fatalf("new session on disk = %+v (%v, %v)", disk, found, err)
	}

	entries, err := os.ReadDir(SessionsDir(stateDir))
	sessions := []string{SessionKey("/other") + sessionFileExt, SessionKey("/repo") + sessionFileExt}
	slices.Sort(sessions)
	if err != nil || !slices.Equal(names(entries), sessions) {
		t.Fatalf("sessions dir = %v (%v), want only session files", names(entries), err)
	}
	locks, err := os.ReadDir(filepath.Join(stateDir, locksDirName))
	want := []string{SessionKey("/other") + sessionFileExt + lockFileExt, SessionKey("/repo") + sessionFileExt + lockFileExt}
	slices.Sort(want)
	if err != nil || !slices.Equal(names(locks), want) {
		t.Fatalf("locks dir = %v (%v), want %v", names(locks), err, want)
	}
}

func names(entries []os.DirEntry) []string {
	out := make([]string, len(entries))
	for i, entry := range entries {
		out[i] = entry.Name()
	}
	slices.Sort(out)
	return out
}
