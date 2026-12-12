package views

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

var iconPatterns = []*regexp.Regexp{
	regexp.MustCompile(`material-symbols-outlined[^>]*>([a-z0-9_]+)<`),
	regexp.MustCompile(`EmptyState\("([a-z0-9_]+)"`),
	regexp.MustCompile(`Icon:\s*"([a-z0-9_]+)"`),
}

var iconFuncPattern = regexp.MustCompile(`(?s)func [A-Za-z]*Icon\([^)]*\) string \{(.*?)\n\}`)
var iconReturnPattern = regexp.MustCompile(`return "([a-z0-9_]+)"`)

func TestMaterialIconsExistInFontSubset(t *testing.T) {
	manifest, err := os.ReadFile(filepath.Join("..", "static", "fonts", "material-symbols-outlined.txt"))
	if err != nil {
		t.Fatal(err)
	}
	available := map[string]bool{}
	for name := range strings.FieldsSeq(string(manifest)) {
		available[name] = true
	}
	used := map[string]string{}
	err = filepath.WalkDir("..", func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && entry.Name() == "node_modules" {
			return filepath.SkipDir
		}
		if entry.IsDir() || strings.HasSuffix(path, "_templ.go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		if !strings.HasSuffix(path, ".templ") && !strings.HasSuffix(path, ".go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		text := string(data)
		for _, pattern := range iconPatterns {
			for _, match := range pattern.FindAllStringSubmatch(text, -1) {
				used[match[1]] = path
			}
		}
		for _, body := range iconFuncPattern.FindAllStringSubmatch(text, -1) {
			for _, match := range iconReturnPattern.FindAllStringSubmatch(body[1], -1) {
				used[match[1]] = path
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(used) == 0 {
		t.Fatal("no icons discovered")
	}
	var missing []string
	for name, path := range used {
		if !available[name] {
			missing = append(missing, name+" ("+path+")")
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("icons missing from font subset: %s", strings.Join(missing, ", "))
	}
}

func TestStoppedRunDurationIsFrozen(t *testing.T) {
	started := time.Now().Add(-10 * time.Minute)
	stopped := started.Add(90 * time.Second)
	status := StatusView{Status: StateFailed, Started: started, Stopped: stopped}
	if got := status.Duration(); got != 90*time.Second {
		t.Fatalf("duration = %v, want 90s", got)
	}
	attrs := DurationAttrs(status.Started, status.StopAt())
	if _, ok := attrs["data-ended"]; !ok {
		t.Fatalf("failed run must render data-ended so the client ticker stops: %v", attrs)
	}
	link := RunLink{Started: started, Stopped: stopped}
	if !link.StopAt().Equal(stopped) {
		t.Fatalf("link stop = %v, want %v", link.StopAt(), stopped)
	}
	running := StatusView{Status: StateRunning, Started: started}
	if _, ok := DurationAttrs(running.Started, running.StopAt())["data-ended"]; ok {
		t.Fatal("running run must keep ticking")
	}
}
