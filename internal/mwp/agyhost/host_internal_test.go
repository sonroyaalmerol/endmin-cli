package agyhost

import (
	"path/filepath"
	"testing"
)

func TestOptionsDefaultHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PI_CODING_AGENT_DIR", "")
	opts := Options{}.withDefaults()
	if opts.Home != home || opts.Getenv == nil || opts.Runner == nil || opts.Doer == nil || opts.Now == nil || opts.NewID == nil || opts.Cwd == "" {
		t.Fatalf("defaults = %+v", opts)
	}
	if got := PiAgentDir(opts.Getenv, opts.Home); got != filepath.Join(home, ".pi", "agent") {
		t.Fatalf("PiAgentDir = %q", got)
	}
	custom := t.TempDir()
	if got := PiAgentDir(opts.Getenv, custom); got != filepath.Join(custom, ".pi", "agent") {
		t.Fatalf("explicit home must win: %q", got)
	}
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(custom, "pi"))
	if got := PiAgentDir(opts.Getenv, home); got != filepath.Join(custom, "pi") {
		t.Fatalf("PI_CODING_AGENT_DIR must win: %q", got)
	}
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv("HOME", "")
	if got := (Options{}).withDefaults(); got.Home != "" {
		t.Fatalf("without a home directory the option stays empty: %+v", got)
	}
	if got := PiAgentDir(nil, Options{}.withDefaults().Home); got != "" {
		t.Fatalf("PiAgentDir = %q", got)
	}
}
