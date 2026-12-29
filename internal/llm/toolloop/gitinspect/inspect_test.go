package gitinspect

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func TestGitInspectRejectsOptionInjection(t *testing.T) {
	g := git.Open(t.TempDir())
	if _, err := gitInspect(t.Context(), g, gitInspectArgs{Action: "diff", Ref: "--output=/tmp/x"}, nil, nil); !errors.Is(err, errGitInspectRef) {
		t.Fatalf("a ref that is an option = %v, want %v", err, errGitInspectRef)
	}
	if _, err := gitInspect(t.Context(), g, gitInspectArgs{Action: "push"}, nil, nil); !errors.Is(err, errGitInspectAction) {
		t.Fatalf("an unknown action = %v, want %v", err, errGitInspectAction)
	}
	if _, err := (projectcheck.Request{Runner: "go", Kind: "test", Packages: []string{"-exec=sh"}}).Argv(t.TempDir()); err == nil {
		t.Fatal("a package that is a flag was accepted")
	}
}

func TestFilterGitPatchDropsCombinedDiffOfPrivateFile(t *testing.T) {
	out := strings.Join([]string{
		"diff --cc secrets.json",
		"index 1111111,2222222..0000000",
		"--- a/secrets.json",
		"+++ b/secrets.json",
		"@@@ -1,1 -1,1 +1,3 @@@",
		"++<<<<<<< HEAD",
		" +token=one",
		"++>>>>>>> side",
		"diff --combined kept.go",
		"index 3333333,4444444..0000000",
		"--- a/kept.go",
		"+++ b/kept.go",
		"@@@ -1,1 -1,1 +1,3 @@@",
		"++<<<<<<< HEAD",
		" +package kept",
		"++>>>>>>> side",
		"",
	}, "\n")
	got := filterGitPatch(out, func(path string) bool { return path == "kept.go" })
	if !strings.Contains(got, "kept.go") || strings.Contains(got, "secrets.json") || strings.Contains(got, "token=one") {
		t.Fatalf("filtered combined diff = %q; want kept.go kept and secrets.json dropped", got)
	}
}

func TestFilterGitPatchKeepsAllowedFileWhenHunkDeletesCommentLine(t *testing.T) {
	out := strings.Join([]string{
		"diff --git a/query.sql b/query.sql",
		"index 1111111..2222222 100644",
		"--- a/query.sql",
		"+++ b/query.sql",
		"@@ -1,2 +1 @@",
		"--- comment",
		" select 1;",
		"",
	}, "\n")
	got := filterGitPatch(out, func(path string) bool { return path == "query.sql" })
	if !strings.Contains(got, "select 1;") {
		t.Fatalf("filtered diff = %q; want query.sql kept when a hunk deletes a -- comment line", got)
	}
}

func TestFilterGitPatchKeepsAllowedPathsWithSpacesAndQuotes(t *testing.T) {
	testkit.RequireGit(t)
	dir := t.TempDir()
	testkit.Git(t, dir, "init", "-q")
	paths := []string{"my file.go"}
	if runtime.GOOS != "windows" {
		paths = append(paths, `weird "quote".go`)
	}
	for _, name := range paths {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("one\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	testkit.Git(t, dir, "add", "-A")
	testkit.Git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "first")
	for _, name := range paths {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("two\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	allow := func(path string) bool { return slices.Contains(paths, path) }
	out, err := gitInspect(t.Context(), git.Open(dir), gitInspectArgs{Action: "diff"}, allow, nil)
	if err != nil || strings.Count(out, "+two\n") != len(paths) {
		t.Fatalf("filtered diff = %q, %v; want both quoted paths kept", out, err)
	}
}

func TestFilterGitPatchKeepsAllowedQuotedPath(t *testing.T) {
	out := strings.Join([]string{
		`diff --git "a/weird \"quote\".go" "b/weird \"quote\".go"`,
		"index 1111111..2222222 100644",
		`--- "a/weird \"quote\".go"`,
		`+++ "b/weird \"quote\".go"`,
		"@@ -1 +1 @@",
		"-one",
		"+two",
		"diff --git a/secret.json b/secret.json",
		"index 3333333..4444444 100644",
		"--- a/secret.json",
		"+++ b/secret.json",
		"@@ -1 +1 @@",
		"-old",
		"+secret",
		"",
	}, "\n")
	got := filterGitPatch(out, func(path string) bool { return path == `weird "quote".go` })
	if !strings.Contains(got, `+two`) || !strings.Contains(got, `weird \"quote\".go`) || strings.Contains(got, "secret.json") {
		t.Fatalf("filtered quoted diff = %q; want the quoted path kept and secret.json dropped", got)
	}
}

func TestFilterGitPatchFiltersHeaderlessSections(t *testing.T) {
	out := strings.Join([]string{
		"diff --git a/keep.bin b/keep.bin",
		"index 1111111..2222222 100644",
		"Binary files a/keep.bin and b/keep.bin differ",
		"diff --git a/secret.bin b/secret.bin",
		"index 3333333..4444444 100644",
		"Binary files a/secret.bin and b/secret.bin differ",
		"",
	}, "\n")
	got := filterGitPatch(out, func(path string) bool { return path == "keep.bin" })
	if !strings.Contains(got, "keep.bin") || strings.Contains(got, "secret.bin") {
		t.Fatalf("filtered headerless diff = %q; want keep.bin kept and secret.bin dropped", got)
	}
}

func TestFilteredGitInspectShowKeepsDeepPath(t *testing.T) {
	testkit.RequireGit(t)
	dir := t.TempDir()
	testkit.Git(t, dir, "init", "-q")
	deep := "internal/very/deeply/nested/package/that/will/definitely/exceed/the/stat/summary/width/limit/file.go"
	if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, deep)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, deep), []byte("package deep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, dir, "add", "-A")
	testkit.Git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "deep")
	allow := func(path string) bool { return path == deep }
	out, err := gitInspect(t.Context(), git.Open(dir), gitInspectArgs{Action: "show"}, allow, nil)
	if err != nil || !strings.Contains(out, deep) || strings.Contains(out, "...") {
		t.Fatalf("filtered show = %q, %v; want the full deep path shown", out, err)
	}
}

func TestFilteredGitInspectShowOnAnnotatedTagKeepsAllowedFiles(t *testing.T) {
	testkit.RequireGit(t)
	dir := t.TempDir()
	testkit.Git(t, dir, "init", "-q")
	for name, text := range map[string]string{"keep.go": "package keep\n", "secret.json": "{}\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	testkit.Git(t, dir, "add", "-A")
	testkit.Git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "first")
	testkit.Git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "tag", "-a", "v1", "-m", "release\twith tab")
	allow := func(path string) bool { return path == "keep.go" }
	out, err := gitInspect(t.Context(), git.Open(dir), gitInspectArgs{Action: "show", Ref: "v1"}, allow, nil)
	if err != nil || !strings.Contains(out, "keep.go") || strings.Contains(out, "secret.json") {
		t.Fatalf("filtered show of an annotated tag = %q, %v; want keep.go kept and secret.json dropped", out, err)
	}
}

func TestFilteredGitInspectDiffStagedBeforeFirstCommit(t *testing.T) {
	testkit.RequireGit(t)
	dir := t.TempDir()
	testkit.Git(t, dir, "init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, dir, "add", "-A")
	allow := func(path string) bool { return path == "main.go" }
	out, err := gitInspect(t.Context(), git.Open(dir), gitInspectArgs{Action: "diff", Staged: true}, allow, nil)
	if err != nil || !strings.Contains(out, "+package main") {
		t.Fatalf("staged diff before first commit = %q, %v; want main.go kept", out, err)
	}
}

func TestFilteredGitInspectDiffIgnoresRepositoryDiffPrefixConfig(t *testing.T) {
	testkit.RequireGit(t)
	for _, cfg := range []struct{ key, value string }{
		{"diff.noprefix", "true"},
		{"diff.mnemonicPrefix", "true"},
		{"diff.srcPrefix", "x/"},
		{"diff.dstPrefix", "y/"},
	} {
		t.Run(cfg.key, func(t *testing.T) {
			dir := t.TempDir()
			testkit.Git(t, dir, "init", "-q")
			for _, name := range []string{"keep.go", "secret.json"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("one\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			testkit.Git(t, dir, "add", "-A")
			testkit.Git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "first")
			for _, name := range []string{"keep.go", "secret.json"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("two\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			testkit.Git(t, dir, "config", cfg.key, cfg.value)
			allow := func(path string) bool { return path == "keep.go" }
			out, err := gitInspect(t.Context(), git.Open(dir), gitInspectArgs{Action: "diff"}, allow, nil)
			if err != nil || !strings.Contains(out, "+two") || strings.Contains(out, "secret.json") {
				t.Fatalf("%s=%s filtered diff = %q, %v; want keep.go kept and secret.json dropped", cfg.key, cfg.value, out, err)
			}
		})
	}
}

func TestFilteredGitInspectDiffChecksBothEndsOfARange(t *testing.T) {
	testkit.RequireGit(t)
	dir := t.TempDir()
	testkit.Git(t, dir, "init", "-q")
	file := filepath.Join(dir, "main.go")
	if err := os.WriteFile(file, []byte("package one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, dir, "add", "-A")
	testkit.Git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "first")
	if err := os.WriteFile(file, []byte("package two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, dir, "add", "-A")
	testkit.Git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "second")
	allow := func(path string) bool { return path == "main.go" }
	out, err := gitInspect(t.Context(), git.Open(dir), gitInspectArgs{Action: "diff", Ref: "HEAD~1..HEAD"}, allow, nil)
	if err != nil || !strings.Contains(out, "+package two") {
		t.Fatalf("filtered diff HEAD~1..HEAD = %q, %v; want main.go kept", out, err)
	}
	blob := strings.TrimSpace(testkit.Git(t, dir, "rev-parse", "HEAD:main.go"))
	if _, err := gitInspect(t.Context(), git.Open(dir), gitInspectArgs{Action: "diff", Ref: "HEAD.." + blob}, allow, nil); !errors.Is(err, ErrPath) {
		t.Fatalf("filtered diff HEAD..blob = %v, want %v", err, ErrPath)
	}
}
