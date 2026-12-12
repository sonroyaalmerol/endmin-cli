package settings_test

import (
	"flag"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

type repeatableFlag []string

func (r *repeatableFlag) String() string {
	return strings.Join(*r, ",")
}

func (r *repeatableFlag) Set(value string) error {
	*r = append(*r, value)
	return nil
}

func startupFlags() (*flag.FlagSet, *repeatableFlag) {
	fs := flag.NewFlagSet("startup", flag.ContinueOnError)
	fs.String("addr", "", "listen address")
	fs.String("agy", "", "path to the agy binary")
	fs.String("driver", "", "primary driver")
	fs.String("driver-command", "", "command the acp driver runs")
	fs.String("model", "", "default model")
	fs.String("effort", "", "default effort level")
	fs.Duration("permission-timeout", 0, "permission response timeout")
	fs.Duration("cancel-grace", 0, "cancel grace period")
	fs.Bool("fs", false, "advertise file system capabilities")
	fs.String("log-level", "", "log level")
	dirs := &repeatableFlag{}
	fs.Var(dirs, "add-dir", "additional working directory (repeatable)")
	return fs, dirs
}

func TestOverlayOnlyIncludesVisitedFlags(t *testing.T) {
	fs, _ := startupFlags()
	if err := fs.Parse([]string{"--driver", "acp", "--add-dir", "/one", "--add-dir", "/two"}); err != nil {
		t.Fatal(err)
	}
	overlay := settings.Overlay(fs, settings.StartupMapping())
	if len(overlay) != 2 {
		t.Fatalf("overlay = %v, want only the visited flags", overlay)
	}
	if overlay["driver"] != "acp" {
		t.Fatalf("driver = %q, want acp", overlay["driver"])
	}
	if overlay["add_dirs"] != "/one,/two" {
		t.Fatalf("add_dirs = %q, want the joined values", overlay["add_dirs"])
	}
}

func TestOverlayIgnoresUnmappedAndUnvisitedFlags(t *testing.T) {
	fs, _ := startupFlags()
	fs.Bool("verbose", false, "unmapped")
	if err := fs.Parse([]string{"--verbose"}); err != nil {
		t.Fatal(err)
	}
	if overlay := settings.Overlay(fs, settings.StartupMapping()); len(overlay) != 0 {
		t.Fatalf("overlay = %v, want empty", overlay)
	}
	if overlay := settings.Overlay(nil, settings.StartupMapping()); len(overlay) != 0 {
		t.Fatalf("nil flag set overlay = %v, want empty", overlay)
	}
}

func TestFlagOverlayPrecedence(t *testing.T) {
	base := open(t, t.TempDir())
	if err := base.Set("default.model", "db-model"); err != nil {
		t.Fatal(err)
	}
	if err := base.Set("add_dirs", "/db-dir"); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		args   []string
		key    string
		want   string
		source settings.Source
	}{
		{name: "default", key: "default.effort", want: "", source: settings.SourceDefault},
		{name: "default addr", key: "web.addr", want: "127.0.0.1:7878", source: settings.SourceDefault},
		{name: "db", key: "default.model", want: "db-model", source: settings.SourceDB},
		{name: "flag", key: "default.model", args: []string{"--model", "flag-model"}, want: "flag-model", source: settings.SourceFlag},
		{name: "db list", key: "add_dirs", want: `["/db-dir"]`, source: settings.SourceDB},
		{name: "flag list", key: "add_dirs", args: []string{"--add-dir", "/flag-dir"}, want: `["/flag-dir"]`, source: settings.SourceFlag},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs, _ := startupFlags()
			if err := fs.Parse(tc.args); err != nil {
				t.Fatal(err)
			}
			store, err := base.WithOverlay(settings.Overlay(fs, settings.StartupMapping()))
			if err != nil {
				t.Fatal(err)
			}
			entry, err := store.Get(tc.key)
			if err != nil {
				t.Fatal(err)
			}
			if entry.Value != tc.want {
				t.Fatalf("%s = %q, want %q", tc.key, entry.Value, tc.want)
			}
			if entry.Source != tc.source {
				t.Fatalf("%s source = %s, want %s", tc.key, entry.Source, tc.source)
			}
		})
	}
	if err := base.Set("default.model", "other"); err != nil {
		t.Fatal(err)
	}
	entry, err := base.Get("default.model")
	if err != nil {
		t.Fatal(err)
	}
	if entry.Value != "other" {
		t.Fatalf("the db value changed to %q, want other", entry.Value)
	}
}

func TestOverlayRejectsUnknownKeys(t *testing.T) {
	store := open(t, t.TempDir())
	if _, err := store.WithOverlay(map[string]string{"bogus": "x"}); err == nil {
		t.Fatal("expected an unknown key error")
	}
}
