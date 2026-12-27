package projectcheck

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func goRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module m\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

func selecting(selection Selection, err error) Selector {
	return func(context.Context, Request) (Selection, error) { return selection, err }
}

func scopedTest() Request {
	return Request{Kind: KindTest, Scope: ScopeImpacted}
}

func TestAScopedCheckRunsWhatTheSelectorNames(t *testing.T) {
	argv, selection, err := scopedTest().Select(t.Context(), goRoot(t), selecting(Selection{Packages: []string{"./a"}, Run: "^(TestA)$"}, nil))
	want := []string{"go", "test", "-count=1", "-run", "^(TestA)$", "./a"}
	if err != nil || !slices.Equal(argv, want) || !selection.Narrows() {
		t.Errorf("argv = %q, selection = %+v, err = %v, want the narrowed %q", argv, selection, err, want)
	}
}

func TestAScopedCheckRunsEverythingWhenTheSelectionCannotNarrowIt(t *testing.T) {
	want := []string{"go", "test", "-count=1", "./..."}
	for name, test := range map[string]struct {
		selector Selector
		reason   string
	}{
		"no selector":      {nil, "no impact analysis"},
		"failed selection": {selecting(Selection{Packages: []string{"./a"}}, errors.New("broken graph")), "broken graph"},
		"no target":        {selecting(Selection{}, nil), "no target"},
		"stated fallback":  {selecting(Selection{Fallback: "no test reaches it"}, nil), "no test reaches it"},
	} {
		argv, selection, err := scopedTest().Select(t.Context(), goRoot(t), test.selector)
		if err != nil || !slices.Equal(argv, want) || selection.Narrows() || !strings.Contains(selection.Fallback, test.reason) {
			t.Errorf("%s: argv = %q, selection = %+v, err = %v, want the full suite and a fallback saying %q", name, argv, selection, err, test.reason)
		}
	}
}

func TestAScopedCheckOfAnotherToolchainRunsItsWholeSuite(t *testing.T) {
	request := Request{Runner: "node", Kind: KindTest, Scope: ScopeImpacted}
	argv, selection, err := request.Select(t.Context(), t.TempDir(), selecting(Selection{Packages: []string{"./a"}}, nil))
	if err != nil || !slices.Equal(argv, []string{"node", "--test"}) || !strings.Contains(selection.Fallback, "Go checks only") {
		t.Errorf("argv = %q, selection = %+v, err = %v, want the whole node suite and the reason", argv, selection, err)
	}
}

func TestAScopedCheckStopsWhenItsCallIsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err := scopedTest().Select(ctx, goRoot(t), selecting(Selection{}, context.Canceled))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want the cancellation instead of a full run", err)
	}
}

func TestAScopeIsRefusedWithAnUnknownNameOrAHandPickedSelection(t *testing.T) {
	for name, request := range map[string]Request{
		"unknown":  {Kind: KindTest, Scope: "everything"},
		"packages": {Kind: KindTest, Scope: ScopeImpacted, Packages: []string{"./a"}},
		"run":      {Kind: KindTest, Scope: ScopeImpacted, Run: "TestA"},
	} {
		if argv, _, err := request.Select(t.Context(), goRoot(t), nil); err == nil {
			t.Errorf("%s: argv = %q, want the request refused", name, argv)
		}
	}
}

func TestAFocusedPassDoesNotVerify(t *testing.T) {
	result := Result{Status: StatusPassed, Complete: true, Root: "/work", Focused: true}
	if result.Verifies("/work", 0) {
		t.Error("a pass of a narrowed selection verifies the workspace, want a full check")
	}
}
