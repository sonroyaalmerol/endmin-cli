package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestChooseMode(t *testing.T) {
	tests := []struct {
		name      string
		rpc       bool
		tui       bool
		stdinTTY  bool
		stdoutTTY bool
		want      serveMode
		wantErr   bool
	}{
		{name: "rpc flag", rpc: true, want: serveRPC},
		{name: "tui flag", tui: true, want: serveTUI},
		{name: "conflict", rpc: true, tui: true, wantErr: true},
		{name: "tty default", stdinTTY: true, stdoutTTY: true, want: serveTUI},
		{name: "non tty default", stdinTTY: false, stdoutTTY: false, want: serveRPC},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := chooseMode(test.rpc, test.tui, test.stdinTTY, test.stdoutTTY)
			if test.wantErr {
				if err == nil {
					t.Fatal("chooseMode returned a nil error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != test.want {
				t.Fatalf("mode = %v, want %v", got, test.want)
			}
		})
	}
}

func TestRunSendsTheMemSubcommandToTheMemCommands(t *testing.T) {
	t.Setenv("ENDMIN_DIR", t.TempDir())
	out, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = out
	t.Cleanup(func() { os.Stdout = stdout })

	runErr := run([]string{"mem", "show", "--agent-dir", t.TempDir(), "--cwd", t.TempDir()})
	if err := errors.Join(runErr, out.Close()); err != nil {
		t.Fatalf("mem show must succeed: %v", err)
	}
	printed, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(printed), "scope: repo") {
		t.Fatalf("mem show must print the repo scope, printed %q", printed)
	}
}

func TestCheckResumeFlags(t *testing.T) {
	tests := []struct {
		name    string
		mode    serveMode
		cont    bool
		res     bool
		wantErr string
	}{
		{name: "none", mode: serveTUI},
		{name: "continue", mode: serveTUI, cont: true},
		{name: "resume", mode: serveTUI, res: true},
		{name: "rpc continue", mode: serveRPC, cont: true, wantErr: "--continue/--resume require the terminal UI"},
		{name: "rpc resume", mode: serveRPC, res: true, wantErr: "--continue/--resume require the terminal UI"},
		{name: "conflict", mode: serveTUI, cont: true, res: true, wantErr: "--continue and --resume are mutually exclusive"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := checkResumeFlags(test.mode, test.cont, test.res)
			if test.wantErr == "" {
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if err == nil || err.Error() != test.wantErr {
				t.Fatalf("err = %v, want %q", err, test.wantErr)
			}
		})
	}
}

func TestRunRejectsResumeFlagsInRPC(t *testing.T) {
	t.Setenv("ENDMIN_DIR", t.TempDir())
	if err := run([]string{"--rpc", "-c"}); err == nil || err.Error() != "--continue/--resume require the terminal UI" {
		t.Fatalf("err = %v", err)
	}
	if err := run([]string{"--tui", "-r", "-c"}); err == nil || err.Error() != "--continue and --resume are mutually exclusive" {
		t.Fatalf("err = %v", err)
	}
}

func TestDaemonFindsGoToolsAfterSystemPrograms(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, "go", "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	path := t.TempDir()
	want := path + string(os.PathListSeparator) + bin
	if got := withGoBin(path, home); got != want || withGoBin(got, home) != want {
		t.Fatalf("PATH=%q", got)
	}
}
