package checks_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/checks"
)

const usedSource = "package a\n\nfunc Used() int { return 1 }\n"

func focusRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range map[string]string{
		"go.mod":        "module m\n\ngo 1.24\n",
		"a/a.go":        usedSource,
		"b/b.go":        "package b\n\nimport \"m/a\"\n\nfunc Caller() int { return a.Used() }\n",
		"b/b_test.go":   "package b\n\nimport \"testing\"\n\nfunc TestCaller(t *testing.T) { Caller() }\n",
		"c/c.go":        "package c\n\nfunc Untested() {}\n",
		"c/c_test.go":   "package c\n\nimport \"testing\"\n\nfunc TestOther(t *testing.T) {}\n",
		"d/go.mod":      "module nested\n",
		"d/d.go":        "package d\n",
		"web/page.html": "<p>",
	} {
		write(t, filepath.Join(root, filepath.FromSlash(name)), body)
	}
	testkit.InitGit(t, root)
	testkit.GitCommitAll(t, root, "fixture")
	return root
}

func selectAfterEditing(t *testing.T, scope projectcheck.Scope, kind, file, body string) projectcheck.Selection {
	t.Helper()
	root := focusRepo(t)
	write(t, filepath.Join(root, filepath.FromSlash(file)), body)
	selection, err := checks.Focus{Root: root}.Select(t.Context(), projectcheck.Request{Kind: kind, Scope: scope})
	if err != nil {
		t.Fatal(err)
	}
	return selection
}

func TestImpactedTestsAreThoseThatReachTheChangedFile(t *testing.T) {
	got := selectAfterEditing(t, projectcheck.ScopeImpacted, projectcheck.KindTest, "a/a.go", usedSource+"\n")
	if !slices.Equal(got.Packages, []string{"./b"}) || got.Run != "^(TestCaller)$" || got.Fallback != "" {
		t.Errorf("selection = %+v, want only TestCaller of ./b, which calls the changed package", got)
	}
}

func TestImpactedBuildCoversTheChangedPackageAndItsCallers(t *testing.T) {
	got := selectAfterEditing(t, projectcheck.ScopeImpacted, projectcheck.KindBuild, "a/a.go", usedSource+"\n")
	if !slices.Equal(got.Packages, []string{"./a", "./b"}) || got.Run != "" {
		t.Errorf("selection = %+v, want ./a and its caller ./b with no test filter", got)
	}
}

func TestAChangeNoTestReachesFallsBackToItsWholePackage(t *testing.T) {
	got := selectAfterEditing(t, projectcheck.ScopeImpacted, projectcheck.KindTest, "c/c.go", "package c\n\nfunc Untested() { _ = 1 }\n")
	if !slices.Equal(got.Packages, []string{"./c"}) || got.Run != "" || !strings.Contains(got.Fallback, "no test reaches") {
		t.Errorf("selection = %+v, want every test of ./c and the reason", got)
	}
}

func TestChangedPackagesRunWithoutTheirCallers(t *testing.T) {
	got := selectAfterEditing(t, projectcheck.ScopeChangedPackages, projectcheck.KindTest, "a/a.go", usedSource+"\n")
	if !slices.Equal(got.Packages, []string{"./a"}) || got.Run != "" || got.Fallback != "" {
		t.Errorf("selection = %+v, want only ./a", got)
	}
}

func TestABuildOfOnlyChangedTestFilesNamesNoPackage(t *testing.T) {
	got := selectAfterEditing(t, projectcheck.ScopeChangedPackages, projectcheck.KindBuild, "c/c_test.go", "package c\n")
	if got.Narrows() {
		t.Errorf("selection = %+v, want no package since a build compiles no test file", got)
	}
}

func TestAChangeTheImpactCannotFollowNarrowsNothing(t *testing.T) {
	for name, edit := range map[string]struct{ file, body, reason string }{
		"not Go":          {"web/page.html", "<div>", "cannot follow"},
		"nested module":   {"d/d.go", "package d\n\n", "cannot follow"},
		"no declarations": {"a/doc.go", "package a\n", "no declaration"},
		"nothing changed": {"a/a.go", usedSource, "no file has changed"},
	} {
		got := selectAfterEditing(t, projectcheck.ScopeImpacted, projectcheck.KindTest, edit.file, edit.body)
		if got.Narrows() || !strings.Contains(got.Fallback, edit.reason) {
			t.Errorf("%s: selection = %+v, want no narrowing and a fallback saying %q", name, got, edit.reason)
		}
	}
}

func TestADeletedPackageNarrowsNothing(t *testing.T) {
	root := focusRepo(t)
	if err := os.Remove(filepath.Join(root, "a", "a.go")); err != nil {
		t.Fatal(err)
	}
	got, err := checks.Focus{Root: root}.Select(t.Context(), projectcheck.Request{Kind: projectcheck.KindTest, Scope: projectcheck.ScopeChangedPackages})
	if err != nil || got.Narrows() || !strings.Contains(got.Fallback, "no Go package is left") {
		t.Errorf("selection = %+v, err = %v, want no narrowing since ./a no longer exists", got, err)
	}
}

func TestAChangeOutsideTheWorkspaceNarrowsNothing(t *testing.T) {
	root := focusRepo(t)
	write(t, filepath.Join(root, "a", "a.go"), usedSource+"\n")
	got, err := checks.Focus{Root: filepath.Join(root, "b")}.Select(t.Context(), projectcheck.Request{Kind: projectcheck.KindTest, Scope: projectcheck.ScopeImpacted})
	if err != nil || got.Narrows() || !strings.Contains(got.Fallback, "outside the workspace") {
		t.Errorf("selection = %+v, err = %v, want no narrowing for a change above the workspace", got, err)
	}
}

func selectWithTests(t *testing.T, count int, suffix string) projectcheck.Selection {
	t.Helper()
	var tests strings.Builder
	for i := range count {
		if _, err := fmt.Fprintf(&tests, "func Test%d%s(t *testing.T) { Caller() }\n", i, suffix); err != nil {
			t.Fatal(err)
		}
	}
	root := focusRepo(t)
	write(t, filepath.Join(root, "b", "b_test.go"), "package b\n\nimport \"testing\"\n\n"+tests.String())
	testkit.GitCommitAll(t, root, "tests")
	write(t, filepath.Join(root, "a", "a.go"), usedSource+"\n")
	got, err := checks.Focus{Root: root}.Select(t.Context(), projectcheck.Request{Kind: projectcheck.KindTest, Scope: projectcheck.ScopeImpacted})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestAsManyImpactedTestsAsTheLimitAreNamed(t *testing.T) {
	if got := selectWithTests(t, checks.MaxCheckEntries, ""); got.Run == "" || got.Fallback != "" {
		t.Errorf("fallback = %q, run of %d bytes, want every test named", got.Fallback, len(got.Run))
	}
}

func TestMoreImpactedTestsThanTheLimitRunTheirWholePackages(t *testing.T) {
	got := selectWithTests(t, checks.MaxCheckEntries+1, "")
	if got.Run != "" || !slices.Equal(got.Packages, []string{"./b"}) || !strings.Contains(got.Fallback, "too many tests") {
		t.Errorf("selection = %+v, want all of ./b without a name filter", got)
	}
}

func TestImpactedTestsWithNamesPastThePatternLimitRunTheirWholePackages(t *testing.T) {
	const count, nameBytes = 20, 900
	if count >= checks.MaxCheckEntries {
		t.Fatalf("count = %d, want fewer than the %d entry limit", count, checks.MaxCheckEntries)
	}
	got := selectWithTests(t, count, strings.Repeat("x", nameBytes))
	if got.Run != "" || !slices.Equal(got.Packages, []string{"./b"}) || !strings.Contains(got.Fallback, "too many tests") {
		t.Errorf("run of %d bytes, packages = %v, fallback = %q, want all of ./b without a name filter", len(got.Run), got.Packages, got.Fallback)
	}
}

func previouslyFailed(t *testing.T, kind string, failed ...projectcheck.TestID) projectcheck.Selection {
	t.Helper()
	focus := checks.Focus{Failed: func() []projectcheck.TestID { return failed }}
	got, err := focus.Select(t.Context(), projectcheck.Request{Kind: kind, Scope: projectcheck.ScopePreviouslyFailed})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestPreviouslyFailedRunsTheTopLevelTestsThatFailed(t *testing.T) {
	got := previouslyFailed(t, projectcheck.KindTest,
		projectcheck.TestID{Package: "m/b", Name: "TestB/case"},
		projectcheck.TestID{Package: "m/a", Name: "TestA"},
		projectcheck.TestID{Package: "m/b", Name: "TestB"},
	)
	if !slices.Equal(got.Packages, []string{"m/a", "m/b"}) || got.Run != "^(TestA|TestB)$" {
		t.Errorf("selection = %+v, want TestA and TestB once each in their packages", got)
	}
}

const longNameCount, longNameBytes = 20, 900

func failures(runner, pkg string, count, nameBytes int) []projectcheck.TestID {
	failed := make([]projectcheck.TestID, count)
	for i := range failed {
		failed[i] = projectcheck.TestID{Runner: runner, Package: pkg, Name: fmt.Sprintf("Test%d%s", i, strings.Repeat("x", nameBytes))}
	}
	return failed
}

func TestMorePreviousFailuresThanTheLimitRunTheirWholePackages(t *testing.T) {
	got := previouslyFailed(t, projectcheck.KindTest, failures("", "m/a", checks.MaxCheckEntries+1, 0)...)
	if got.Run != "" || !slices.Equal(got.Packages, []string{"m/a"}) || !strings.Contains(got.Fallback, "too many tests") {
		t.Errorf("run of %d bytes, packages = %v, fallback = %q, want all of m/a without a name filter", len(got.Run), got.Packages, got.Fallback)
	}
}

func TestPreviousFailuresPastThePatternLimitRunTheirWholePackages(t *testing.T) {
	if longNameCount >= checks.MaxCheckEntries {
		t.Fatalf("count = %d, want fewer than the %d entry limit", longNameCount, checks.MaxCheckEntries)
	}
	got := previouslyFailed(t, projectcheck.KindTest, failures("", "m/a", longNameCount, longNameBytes)...)
	if got.Run != "" || !slices.Equal(got.Packages, []string{"m/a"}) || !strings.Contains(got.Fallback, "too many tests") {
		t.Errorf("run of %d bytes, packages = %v, fallback = %q, want all of m/a without a name filter", len(got.Run), got.Packages, got.Fallback)
	}
}

func TestPreviouslyFailedNarrowsNothingWithoutAKnownFailedTest(t *testing.T) {
	for name, got := range map[string]projectcheck.Selection{
		"no failure": previouslyFailed(t, projectcheck.KindTest),
		"build":      previouslyFailed(t, projectcheck.KindBuild, projectcheck.TestID{Package: "m/a", Name: "TestA"}),
	} {
		if got.Narrows() || got.Fallback == "" {
			t.Errorf("%s: selection = %+v, want the full check with a reason", name, got)
		}
	}
}
