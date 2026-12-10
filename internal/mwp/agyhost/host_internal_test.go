package agyhost

import "testing"

func TestOptionsDefaultHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	opts := Options{}.withDefaults()
	if opts.Home != home || opts.Getenv == nil || opts.Runner == nil || opts.Doer == nil || opts.Now == nil || opts.NewID == nil || opts.Cwd == "" {
		t.Fatalf("defaults = %+v", opts)
	}
	t.Setenv("HOME", "")
	if got := (Options{}).withDefaults(); got.Home != "" {
		t.Fatalf("without a home directory the option stays empty: %+v", got)
	}
}
