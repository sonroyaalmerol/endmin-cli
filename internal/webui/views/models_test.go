package views

import (
	"strings"
	"testing"
)

func TestCollapsible(t *testing.T) {
	short := "one\ntwo"
	summary, lines, long := Collapsible(short)
	if long || lines != 2 || summary != "one" {
		t.Fatalf("short text summary = %q lines = %d long = %v", summary, lines, long)
	}
	tall := strings.Repeat("line\n", 13)
	_, lines, long = Collapsible(tall)
	if !long || lines != 14 {
		t.Fatalf("tall text lines = %d long = %v", lines, long)
	}
	wide := strings.Repeat("x", 1201)
	if _, _, long = Collapsible(wide); !long {
		t.Fatal("wide text was not collapsed")
	}
	if _, _, long = Collapsible(strings.Repeat("x", 1200)); long {
		t.Fatal("text at the limit was collapsed")
	}
	if summary, lines, long = Collapsible(""); long || lines != 0 || summary != "" {
		t.Fatalf("empty text summary = %q lines = %d long = %v", summary, lines, long)
	}
}

func TestModeSelectOptionsMarkCurrentMode(t *testing.T) {
	for _, mode := range []string{"steer", "followUp"} {
		options := ModeSelectOptions(Composer{Mode: mode})
		for _, option := range options {
			if option.Selected != (option.Value == mode) {
				t.Fatalf("mode %q selected %q = %v", mode, option.Value, option.Selected)
			}
		}
	}
	options := ModeSelectOptions(Composer{})
	if len(options) != 2 || !options[0].Selected || options[0].Value != "steer" {
		t.Fatalf("default mode options = %+v", options)
	}
}

func TestToolKindLabelFallsBackToToolName(t *testing.T) {
	if got := ToolKindLabel("read", "read_file", "Read file"); got != "read" {
		t.Fatalf("label = %q", got)
	}
	if got := ToolKindLabel("other", "discover_worker", "Discover"); got != "discover_worker" {
		t.Fatalf("label = %q", got)
	}
	if got := ToolKindLabel("", "", "Discover"); got != "Discover" {
		t.Fatalf("label = %q", got)
	}
}
