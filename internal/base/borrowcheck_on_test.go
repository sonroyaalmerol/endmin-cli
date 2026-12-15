//go:build acpcheck

package base

import (
	"strings"
	"testing"
)

func TestGuardDetectsMutation(t *testing.T) {
	data := []byte(`{"a":1}`)
	done := BorrowGuard("params", data)
	data[1] = 'b'
	assertMutationPanic(t, "acp: params mutated borrowed buffer", done)
}

func TestGuardAllowsReadOnlyUse(t *testing.T) {
	data := []byte(`{"a":1}`)
	done := BorrowGuard("params", data)
	if data[1] != '"' {
		t.Fatalf("data = %q", data)
	}
	done()
}

func assertMutationPanic(t *testing.T, want string, fn func()) {
	t.Helper()
	defer func() {
		recovered := recover()
		if recovered == nil {
			t.Fatalf("expected panic containing %q", want)
		}
		message, ok := recovered.(string)
		if !ok || !strings.Contains(message, want) {
			t.Fatalf("panic = %v, want message containing %q", recovered, want)
		}
	}()
	fn()
}
