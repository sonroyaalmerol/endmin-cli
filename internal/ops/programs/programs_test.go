package programs

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestInstallFitsTheMachine(t *testing.T) {
	for _, tc := range []struct {
		os, has, program string
		root, immutable  bool
		want             string
	}{
		{"linux", "apt-get sudo", "git", false, false, `sudo sh -c "apt-get update; apt-get install -y git"`},
		{"linux", "apt-get", "ssh", true, false, `sh -c "apt-get update; apt-get install -y openssh-client"`},
		{"linux", "pacman sudo", "ssh", false, false, "sudo pacman -S --needed --noconfirm openssh"},
		{"linux", "dnf sudo brew", "git", false, true, "brew install git"},
		{"linux", "apt-get", "git", false, false, ""},
		{"linux", "nix", "git", false, false, `nix --extra-experimental-features "nix-command flakes" profile install nixpkgs#git`},
		{"linux", "apt-get", "pytest", true, false, `sh -c "apt-get update; apt-get install -y python3-pytest"`},
		{"darwin", "brew", "task", false, false, "brew install go-task"},
		{"darwin", "brew", "gofmt", false, false, "brew install go"},
		{"darwin", "brew", "npm", false, false, "brew install node"},
		{"darwin", "", "git", false, false, "xcode-select --install"},
		{"darwin", "", "go", false, false, ""},
		{"linux", "pacman sudo go", "golangci-lint", false, false, "go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest"},
		{"linux", "pacman go", "golangci-lint", true, false, "pacman -S --needed --noconfirm golangci-lint"},
		{"linux", "pacman sudo", "golangci-lint", false, false, "sudo pacman -S --needed --noconfirm golangci-lint"},
		{"linux", "apt-get sudo", "golangci-lint", false, false, ""},
		{"windows", "winget scoop", "git", false, false, "winget install --exact --accept-source-agreements --accept-package-agreements --disable-interactivity --id Git.Git"},
		{"windows", "scoop", "bash", false, false, "scoop install git"},
		{"windows", "winget", "xclip", false, false, ""},
		{"freebsd", "pkg sudo", "go", false, false, "sudo pkg install -y go"},
	} {
		program, ok := Find(tc.program)
		if !ok {
			t.Fatalf("%s is not known", tc.program)
		}
		has := strings.Fields(tc.has)
		command, _ := program.Install(Machine{OS: tc.os, Root: tc.root, Immutable: tc.immutable, Has: func(name string) bool { return slices.Contains(has, name) }})
		if got := command.String(); got != tc.want {
			t.Errorf("%s on %s with %q = %q, want %q", tc.program, tc.os, tc.has, command, tc.want)
		}
	}
	if program, ok := Find("git.exe"); !ok || program.Name != "git" {
		t.Error("git.exe is not git")
	}
}

func TestCommandAsksHandlesEmptyArgv(t *testing.T) {
	if got := (Command{Elevation: Own}).Asks(); got != "" {
		t.Fatalf("Asks on an empty command = %q, want empty", got)
	}
	if got := (Command{Argv: []string{wingetCommand}}).Asks(); got == "" {
		t.Fatal("Asks on winget = empty, want the Windows prompt")
	}
}

func TestLocateAddsEachBinDirToPathOnce(t *testing.T) {
	writeExecutable := func(dir, name string) string {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS == "windows" {
			if err := os.WriteFile(filepath.Join(dir, name+".cmd"), []byte("@echo off\r\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			return name
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return name
	}
	gobin := t.TempDir()
	goName := writeExecutable(gobin, "endmin-locate-gobin")
	gopathRoot := t.TempDir()
	gopathBin := filepath.Join(gopathRoot, "bin")
	gopathName := writeExecutable(gopathBin, "endmin-locate-gopath")
	baseDir := t.TempDir()
	pathEntries := make([]string, 150)
	for i := range pathEntries {
		pathEntries[i] = baseDir
	}
	base := strings.Join(pathEntries, string(os.PathListSeparator))
	t.Setenv("GOBIN", gobin)
	t.Setenv("GOPATH", gopathRoot)
	t.Setenv(pathEnv, base)
	wantDirs := []string{gobin, gopathBin}
	for round := range 20 {
		results := make([]bool, len(wantDirs))
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i, name := range []string{goName, gopathName} {
			wg.Add(1)
			go func(i int, name string) {
				defer wg.Done()
				<-start
				results[i] = Locate(name)
			}(i, name)
		}
		close(start)
		wg.Wait()
		for i, ok := range results {
			if !ok {
				t.Fatalf("round %d Locate call %d = false, want true", round, i)
			}
		}
		entries := filepath.SplitList(os.Getenv(pathEnv))
		if len(entries) != len(pathEntries)+len(wantDirs) || !slices.Contains(entries, gobin) || !slices.Contains(entries, gopathBin) {
			t.Fatalf("round %d PATH has %d entries, gobin %v, gopath bin %v; want both bin directories added exactly once", round, len(entries), slices.Contains(entries, gobin), slices.Contains(entries, gopathBin))
		}
		if err := os.Setenv(pathEnv, base); err != nil {
			t.Fatal(err)
		}
	}
	if !Locate(goName) || !Locate(gopathName) {
		t.Fatal("Locate after the bin directories were added = false, want true")
	}
	if entries := filepath.SplitList(os.Getenv(pathEnv)); len(entries) != len(pathEntries)+len(wantDirs) {
		t.Fatalf("PATH after repeated Locate calls has %d entries, want %d", len(entries), len(pathEntries)+len(wantDirs))
	}
}

func TestAdministratorRightsAreAskedForTheSystemsWay(t *testing.T) {
	git, _ := Find("git")
	for _, tc := range []struct {
		os, has       string
		root, desktop bool
		want          string
	}{
		{"windows", "choco", false, true, "powershell -NoProfile -NonInteractive -Command $ErrorActionPreference = 'Stop'; $p = Start-Process -FilePath 'choco' -ArgumentList 'install','-y','git' -Verb RunAs -Wait -PassThru; exit $p.ExitCode"},
		{"windows", "choco", true, true, "choco install -y git"},
		{"windows", "choco", false, false, ""},
		{"linux", "dnf sudo pkexec", false, true, "sudo dnf install -y git"},
		{"linux", "dnf pkexec", false, true, "pkexec dnf install -y git"},
		{"linux", "dnf pkexec", false, false, ""},
		{"darwin", "port", false, true, `osascript -e do shell script "'port' '-N' 'install' 'git'" with prompt "endmin wants to install a program." with administrator privileges`},
		{"darwin", "port sudo", false, false, "sudo port -N install git"},
	} {
		has := strings.Fields(tc.has)
		command, ok := git.Install(Machine{OS: tc.os, Root: tc.root, Desktop: tc.desktop, Has: func(name string) bool { return slices.Contains(has, name) }})
		if tc.want == "" && (tc.os != "darwin") {
			if ok {
				t.Errorf("%s with %s, unattended: %s", tc.os, tc.has, command)
			}
			continue
		}
		if got := strings.Join(command.Run(), " "); got != tc.want {
			t.Errorf("%s with %s = %s\nwant %s", tc.os, tc.has, got, tc.want)
		}
		if needs := command.Elevation != Own; needs != (command.Asks() != "") {
			t.Errorf("%s with %s says %q", tc.os, tc.has, command.Asks())
		}
	}
}
