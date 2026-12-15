package endmin

import (
	"strings"
	"testing"
)

// TestWindowWorkflowLinesStripsCRLF pins the Windows line-ending handling: a file
// checked out with CRLF must read back as LF terminated tool output, otherwise
// every line carries a trailing `\r` that breaks anchored patterns and makes
// line comparison against CRLF-free expectations fail.
func TestWindowWorkflowLinesStripsCRLF(t *testing.T) {
	text := "first\r\nsecond\r\nthird\r\n"
	if got := windowWorkflowLines(text, 1, 0); got != "first\nsecond\nthird\n" {
		t.Fatalf("windowWorkflowLines = %q", got)
	}
	if got := windowWorkflowLines(text, 2, 1); got != "second" {
		t.Fatalf("window windowWorkflowLines = %q", got)
	}
	if got := windowWorkflowLines("only-cr\r", 1, 0); got != "only-cr" {
		t.Fatalf("trailing CR = %q", got)
	}
	if strings.Contains(windowWorkflowLines(text, 1, 0), "\r") {
		t.Fatal("a carriage return survived")
	}
}
