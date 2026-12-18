package desktop

import (
	"errors"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/programs"
)

func TestBrowserIsTheSystemsOwn(t *testing.T) {
	const link = "https://example.test/auth?a=1&b=2"
	has := func(names ...string) func(string) bool {
		return func(name string) bool { return slices.Contains(names, name) }
	}
	for _, c := range []struct {
		here programs.Machine
		want string // the program; empty for none
	}{
		{programs.Machine{OS: "linux", Desktop: true, Has: has("xdg-open")}, "xdg-open"},
		{programs.Machine{OS: "linux", Has: has("wslview")}, "wslview"},
		{programs.Machine{OS: "linux", Has: has("xdg-open")}, ""},
		{programs.Machine{OS: "linux", Desktop: true, Has: has()}, ""},
		{programs.Machine{OS: "darwin", Desktop: true, Has: has()}, "open"},
		{programs.Machine{OS: "windows", Desktop: true, Has: has()}, "rundll32"},
		{programs.Machine{OS: "windows", Has: has()}, ""},
	} {
		argv, err := browser(c.here, link)
		if c.want == "" {
			if !errors.Is(err, ErrNoBrowser) {
				t.Errorf("%s: %v, %v", c.here.OS, argv, err)
			}
			continue
		}
		if err != nil || argv[0] != c.want || argv[len(argv)-1] != link {
			t.Errorf("%s: %v, %v, want %s with the whole link", c.here.OS, argv, err, c.want)
		}
	}
	for _, bad := range []string{"file:///etc/passwd", "--version", "javascript:alert(1)", ""} {
		if argv, err := browser(programs.Machine{OS: "darwin", Desktop: true, Has: has()}, bad); err == nil {
			t.Errorf("%q would run %v", bad, argv)
		}
	}
}
