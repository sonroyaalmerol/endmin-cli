package frontend

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func project(t *testing.T, files map[string]string) Project {
	t.Helper()
	root := t.TempDir()
	for name, text := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return Scan(root)
}

func TestScanFindsWhatAProjectHas(t *testing.T) {
	p := project(t, map[string]string{
		"package.json":                           `{"dependencies":{"react":"19","@radix-ui/react-dialog":"1"}}`,
		"src/components/ui/dropdown-menu.tsx":    "",
		"src/components/ui/button.tsx":           "",
		"src/components/ui/button.stories.tsx":   "",
		"src/components/DatePicker/index.tsx":    "",
		"src/pages/home.tsx":                     "",
		"node_modules/x/components/Modal.tsx":    "",
		"src/components/Accordion/Accordion.vue": "",
	})
	if !p.Frontend || !slices.Equal(p.Libraries, []string{"Radix UI"}) || !slices.Equal(p.Components["src/components/ui"], []string{"button", "dropdown-menu"}) ||
		!slices.Equal(p.Components["src/components"], []string{"Accordion", "DatePicker"}) {
		t.Fatalf("%+v", p)
	}
	missing := p.Missing()
	for _, name := range []string{"Button", "Dropdown Menu", "Date Picker", "Accordion"} {
		if slices.Contains(missing, name) {
			t.Errorf("%s is there, but counted as missing", name)
		}
	}
	if !slices.Contains(missing, "Modal") {
		t.Error("Modal is only in node_modules")
	}
	advice := p.Guidance("add a settings page")
	if !strings.Contains(advice, "src/components/ui: button, dropdown-menu") || !strings.Contains(advice, "Radix UI") || strings.Contains(advice, "component library comes first") {
		t.Fatalf("advice for a change:\n%s", advice)
	}
	if advice := p.Guidance("redesign the website"); !strings.Contains(advice, "component library comes first") || !strings.Contains(advice, "Mega Menu") {
		t.Fatalf("advice for a redesign:\n%s", advice)
	}
}

func TestOnlyFrontendTasksAreAdvised(t *testing.T) {
	empty, web := Project{}, Project{Frontend: true, Components: map[string][]string{"ui": {"button"}}}
	for _, tc := range []struct {
		p            Project
		task         string
		about, fresh bool
	}{
		{empty, "Build a website for a bakery", true, true},
		{empty, "create a React dashboard from scratch", true, true},
		{empty, "add a component to the parser", false, false},
		{empty, "fix the race in the scheduler", false, false},
		{empty, "redesign the terminal UI", false, false},
		{web, "fix the padding of the button", true, false},
		{web, "make a page for invoices", true, false},
		{web, "revamp the whole UI", true, true},
		{web, "fix the race in the scheduler", false, false},
	} {
		if about, fresh := tc.p.About(tc.task), tc.p.Fresh(tc.task); about != tc.about || fresh != tc.fresh {
			t.Errorf("%q: about %v, fresh %v", tc.task, about, fresh)
		}
	}
}

func TestAPlanAccountsForEveryComponent(t *testing.T) {
	p := Project{}
	if left := p.Unplanned("1. " + strings.Join(Components, ", ")); len(left) != 0 {
		t.Fatalf("a full plan leaves out %v", left)
	}
	left := p.Unplanned("1. Build the hero section\n2. Add buttons and a date-picker, etc.")
	if slices.Contains(left, "Button") || slices.Contains(left, "Date Picker") || !slices.Contains(left, "Tooltip") || len(left) < 90 {
		t.Fatalf("left out: %v", left)
	}
}

func TestUIWorkIsSentBackOnceUntilItWasLookedAt(t *testing.T) {
	var l Look
	l.Edited(`{"path":"main.go"}`)
	if err := l.Check(); err != nil {
		t.Fatalf("a change that is not of the UI: %v", err)
	}
	l.Edited(`{"path":"src/App.tsx"}`)
	l.Browsed(`{"action":"snapshot"}`)
	if err := l.Check(); !errors.Is(err, ErrNotSeen) || !strings.Contains(err.Error(), "src/App.tsx") {
		t.Fatalf("not looked at: %v", err)
	}
	if err := l.Check(); err != nil {
		t.Fatalf("the second time: %v", err)
	}
	l.Edited(`{"path":"src/App.tsx"}`)
	l.Browsed(`{"action":"screenshot"}`)
	if err := l.Check(); err != nil {
		t.Fatalf("looked at: %v", err)
	}
	l.Edited(`{"path":"src/app.css"}`)
	if err := l.Check(); err == nil {
		t.Fatal("a change after the screenshot was accepted unseen")
	}
}

func TestAUIFileInAListOfEditsHasToBeLookedAt(t *testing.T) {
	var l Look
	l.Edited(`{"edits":[{"path":"main.go","old":"a","new":"b"},{"path":"src/App.tsx","old":"a","new":"b"}]}`)
	if err := l.Check(); !errors.Is(err, ErrNotSeen) {
		t.Fatalf("err = %v, want ErrNotSeen for the second edit", err)
	}
}
