package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/daemon/wire"
)

func writeDaemonLog(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "daemon.log")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDaemonLogsMissingFile(t *testing.T) {
	ctrl := &daemonControl{logPath: filepath.Join(t.TempDir(), "daemon.log")}
	_, err := ctrl.Logs(10)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want os.ErrNotExist", err)
	}
}

func TestDaemonLogsEmptyFile(t *testing.T) {
	ctrl := &daemonControl{logPath: writeDaemonLog(t, "")}
	got, err := ctrl.Logs(10)
	if err != nil || got != "" {
		t.Fatalf("Logs(10) = %q, %v; want empty", got, err)
	}
}

func TestDaemonLogsReturnsWholeShortFile(t *testing.T) {
	ctrl := &daemonControl{logPath: writeDaemonLog(t, "one\ntwo\nthree\n")}
	got, err := ctrl.Logs(10)
	if err != nil || got != "one\ntwo\nthree" {
		t.Fatalf("Logs(10) = %q, %v; want %q", got, err, "one\ntwo\nthree")
	}
}

func TestDaemonLogsReturnsLastLines(t *testing.T) {
	ctrl := &daemonControl{logPath: writeDaemonLog(t, "one\ntwo\nthree\nfour\n")}
	got, err := ctrl.Logs(2)
	if err != nil || got != "three\nfour" {
		t.Fatalf("Logs(2) = %q, %v; want %q", got, err, "three\nfour")
	}
}

func TestDaemonLogsReadsFileLargerThanMaxRead(t *testing.T) {
	var b strings.Builder
	for i := range 3000 {
		fmt.Fprintf(&b, "line %05d %s\n", i, strings.Repeat("x", 40))
	}
	ctrl := &daemonControl{logPath: writeDaemonLog(t, b.String())}
	got, err := ctrl.Logs(5000)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(got, "\n")
	if len(lines) < 100 || len(lines) >= 3000 {
		t.Fatalf("got %d lines, want only the tail of the 3000-line log", len(lines))
	}
	// The tail starts at a line boundary, never inside a line the read cut off.
	if wantLen := len("line 00000 " + strings.Repeat("x", 40)); len(lines[0]) != wantLen {
		t.Fatalf("first line = %q, want a whole %d-char line", lines[0], wantLen)
	}
	last := fmt.Sprintf("line %05d %s", 2999, strings.Repeat("x", 40))
	if lines[len(lines)-1] != last {
		t.Fatalf("last line = %q, want %q", lines[len(lines)-1], last)
	}
}

func TestDaemonLogsZeroLinesReturnsEmpty(t *testing.T) {
	ctrl := &daemonControl{logPath: writeDaemonLog(t, "one\ntwo\n")}
	got, err := ctrl.Logs(0)
	if err != nil || got != "" {
		t.Fatalf("Logs(0) = %q, %v; want empty", got, err)
	}
}

func TestDaemonTailnetState(t *testing.T) {
	tests := []struct {
		name  string
		place *wire.Tailnet
		want  string
	}{
		{name: "nil", place: nil, want: ""},
		{name: "up name and url", place: &wire.Tailnet{Up: true, Name: "box", URL: "https://box.ts.net"}, want: "box (https://box.ts.net)"},
		{name: "up name only", place: &wire.Tailnet{Up: true, Name: "box"}, want: "box"},
		{name: "up url only", place: &wire.Tailnet{Up: true, URL: "https://box.ts.net"}, want: "https://box.ts.net"},
		{name: "login", place: &wire.Tailnet{LoginURL: "https://login.example"}, want: "sign in at https://login.example"},
		{name: "connecting", place: &wire.Tailnet{}, want: "connecting"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := daemonTailnetState(test.place); got != test.want {
				t.Fatalf("daemonTailnetState(%+v) = %q, want %q", test.place, got, test.want)
			}
		})
	}
}

func TestDaemonControlRestartRunsOnce(t *testing.T) {
	calls := 0
	ctrl := &daemonControl{restart: func() { calls++ }}
	if err := ctrl.Restart(); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.Restart(); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("restart called %d times, want 1", calls)
	}
}

func TestDaemonControlStopRunsOnce(t *testing.T) {
	calls := 0
	ctrl := &daemonControl{stop: func() { calls++ }}
	if err := ctrl.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.Stop(); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("stop called %d times, want 1", calls)
	}
}

func TestDaemonControlStatusReportsTheRunningDaemon(t *testing.T) {
	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	ctrl := &daemonControl{
		version:   "1.2.3",
		agentDir:  "/agents/x",
		socket:    "/agents/x/daemon.sock",
		startedAt: started,
		runs:      func() int { return 4 },
		screens:   func() int { return 2 },
		webURL:    func() string { return "http://127.0.0.1:7878" },
		tailnet:   func() *wire.Tailnet { return &wire.Tailnet{Up: true, Name: "box", URL: "https://box.ts.net"} },
		service:   func() string { return "installed" },
	}
	st, err := ctrl.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.Version != "1.2.3" || !st.StartedAt.Equal(started) || st.Runs != 4 || st.Screens != 2 || st.WebURL != "http://127.0.0.1:7878" || st.Tailnet != "box (https://box.ts.net)" || st.Service != "installed" {
		t.Fatalf("Status() = %+v, want the running daemon's fields", st)
	}
}
