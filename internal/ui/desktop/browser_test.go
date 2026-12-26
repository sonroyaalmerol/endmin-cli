package desktop

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/programs"
)

func has(names ...string) func(string) bool {
	return func(name string) bool { return slices.Contains(names, name) }
}

func opened(ctx context.Context, here programs.Machine, link string) (ran []string, err error) {
	err = openURL(ctx, here, link, func(argv []string) error {
		ran = append(ran, argv...)
		return nil
	})
	return ran, err
}

func TestBrowserIsOpenedOnlyWhereTheUserWouldSeeIt(t *testing.T) {
	const link = "https://example.test/auth?a=1&b=2"
	for _, c := range []struct {
		name string
		here programs.Machine
		argv []string
		err  error
	}{
		{"linux desktop", programs.Machine{OS: "linux", Desktop: true, Has: has("xdg-open")}, []string{"xdg-open", link}, nil},
		{"wsl", programs.Machine{OS: "linux", Has: has("wslview")}, []string{"wslview", link}, nil},
		{"wsl with xdg-open", programs.Machine{OS: "linux", Desktop: true, Has: has("xdg-open", "wslview")}, []string{"wslview", link}, nil},
		{"headless linux", programs.Machine{OS: "linux", Has: has("xdg-open")}, nil, ErrNoBrowser},
		{"linux without xdg-open", programs.Machine{OS: "linux", Desktop: true, Has: has()}, nil, ErrNoBrowser},
		{"darwin desktop", programs.Machine{OS: "darwin", Desktop: true, Has: has()}, []string{"open", link}, nil},
		{"headless darwin", programs.Machine{OS: "darwin", Has: has("wslview")}, nil, ErrNoBrowser},
		{"windows desktop", programs.Machine{OS: "windows", Desktop: true, Has: has()}, []string{"rundll32", "url.dll,FileProtocolHandler", link}, nil},
		{"headless windows", programs.Machine{OS: "windows", Has: has()}, nil, ErrNoBrowser},
	} {
		ran, err := opened(t.Context(), c.here, link)
		if !errors.Is(err, c.err) {
			t.Errorf("%s: got error %v, want %v", c.name, err, c.err)
		}
		if !slices.Equal(ran, c.argv) {
			t.Errorf("%s: ran %q, want %q so the user sees the whole link", c.name, ran, c.argv)
		}
	}
}

func TestOnlyWebPagesAreOpened(t *testing.T) {
	here := programs.Machine{OS: "darwin", Desktop: true, Has: has()}
	for _, bad := range []string{"file:///etc/passwd", "--version", "javascript:alert(1)", "https://", "http://[", ""} {
		if ran, err := opened(t.Context(), here, bad); err == nil || ran != nil {
			t.Errorf("%q: ran %q with error %v, want an error and nothing run because it is no web page", bad, ran, err)
		}
	}
	if ran, err := opened(t.Context(), here, "http://localhost:8080/"); err != nil || len(ran) == 0 {
		t.Errorf("a plain http page: ran %q with error %v, want it opened", ran, err)
	}
}

func TestACanceledRequestOpensNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	ran, err := opened(ctx, programs.Machine{OS: "darwin", Desktop: true, Has: has()}, "https://example.test/")
	if !errors.Is(err, context.Canceled) || ran != nil {
		t.Errorf("ran %q with error %v, want nothing run and %v", ran, err, context.Canceled)
	}
}

func TestAFailedOpenerKeepsItsCause(t *testing.T) {
	cause := errors.New("exit status 3")
	here := programs.Machine{OS: "darwin", Desktop: true, Has: has()}
	err := openURL(t.Context(), here, "https://example.test/", func([]string) error { return cause })
	if !errors.Is(err, cause) {
		t.Errorf("got %v, want an error that wraps %v", err, cause)
	}
}
