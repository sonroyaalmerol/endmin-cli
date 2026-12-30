// Package must ends a test at a result it does not expect. It depends on
// nothing, so that the tests of every package can use it.
package must

import (
	"slices"
	"strings"
	"testing"
)

func OK(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func Equal[T comparable](t testing.TB, got, want T) {
	t.Helper()
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func EqualSlices[S ~[]E, E comparable](t testing.TB, got, want S) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func Contain(t testing.TB, text, want string) {
	t.Helper()
	if !strings.Contains(text, want) {
		t.Fatalf("got %q, want %q in it", text, want)
	}
}
