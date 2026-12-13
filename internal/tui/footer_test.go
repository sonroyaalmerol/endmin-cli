package tui

import (
	"strings"
	"testing"
)

func TestFooterNoModel(t *testing.T) {
	st := newStyles()
	line := footerState{cwd: "/tmp/project", home: "/tmp"}.statsLine(80, st)
	plain := stripped(line)
	if !strings.Contains(plain, "0%") {
		t.Fatalf("stats line = %q, want 0%%", plain)
	}
	if !strings.Contains(plain, "no model") {
		t.Fatalf("stats line = %q, want no model", plain)
	}
}

func TestFooterModelProvider(t *testing.T) {
	st := newStyles()
	footer := footerState{cwd: "/tmp/project", home: "/tmp", model: "deepseek/deepseek-chat", effort: "high"}
	plain := stripped(footer.statsLine(120, st))
	if !strings.Contains(plain, "(deepseek) deepseek-chat • high") {
		t.Fatalf("stats line = %q", plain)
	}
}

func TestFooterUsage(t *testing.T) {
	st := newStyles()
	footer := footerState{usage: &usageData{Size: 1000, Used: 100}, model: "deepseek/deepseek-chat"}
	plain := stripped(footer.statsLine(120, st))
	if !strings.Contains(plain, "10%") {
		t.Fatalf("stats line = %q, want 10%%", plain)
	}
}
