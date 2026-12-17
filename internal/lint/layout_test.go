package lint

import (
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"strings"
	"testing"
)

const module = "github.com/sonroyaalmerol/endmin-cli/"

// layers lists, for the packages others build on, what they must not import.
// A prefix covers everything below it.
var layers = map[string][]string{
	"internal/base":            {"internal/", "agent", "core", "acp"},
	"internal/spec":            {"internal/", "agent", "core", "acp"},
	"internal/modelio":         {"internal/", "agent", "core", "acp"},
	"internal/secrets":         {"internal/workflow", "internal/command", "agent", "core"},
	"internal/command":         {"internal/workflow", "agent", "core"},
	"internal/llm":             {"internal/workflow", "agent", "core"},
	"agent":                    {"internal/workflow", "core"},
	"internal/guidance":        {"internal/workflow", "internal/command", "agent", "core"},
	"internal/programs":        {"internal/", "agent", "core"},
	"internal/desktop":         {"internal/workflow", "internal/command", "agent", "core"},
	"internal/risk":            {"internal/", "agent", "core"},
	"internal/cloudflare":      {"internal/workflow", "internal/command", "internal/settings", "internal/llm", "agent", "core"},
	"internal/rfc":             {"internal/workflow", "internal/command", "agent", "core"},
	"internal/housekeep":       {"internal/workflow", "internal/command", "internal/settings", "agent", "core"},
	"internal/snapshots":       {"internal/workflow", "internal/command", "internal/settings", "agent", "core"},
	"internal/registry":        {"internal/", "agent", "core"},
	"internal/upgrades":        {"internal/workflow", "internal/command", "agent", "core"},
	"internal/manifests":       {"internal/workflow", "internal/command", "agent", "core"},
	"internal/workflow":        {"core", "internal/app", "internal/tui", "internal/web"},
	"internal/workflow/tools":  {"internal/workflow/types"},
	"internal/workflow/worker": {"internal/workflow/types"},
	"core":                     {"internal/app", "internal/daemon", "internal/tui", "internal/web"},
	"internal/app":             {"internal/daemon", "internal/tui", "internal/web"},
	// A frontend draws what the daemon says and knows nothing of what it is
	// about, so that a new feature needs no change to any of them.
	"internal/view":          {"internal/app", "internal/daemon", "internal/settings", "internal/setup", "internal/llm", "agent", "core"},
	"internal/tui":           {"internal/app", "internal/daemon", "internal/settings", "internal/setup", "internal/llm", "agent", "core"},
	"internal/web":           {"internal/daemon", "internal/settings", "internal/setup", "internal/llm", "agent", "core"},
	"internal/daemon/wire":   {"internal/app", "internal/settings", "internal/setup", "internal/llm", "agent", "core"},
	"internal/daemon/client": {"internal/app", "internal/settings", "internal/setup", "internal/llm", "agent", "core"},
}

func TestPackagesAreDescribedAndPointOneWay(t *testing.T) {
	cmd := exec.Command("go", "list", "-json=ImportPath,Name,Doc,Imports,GoFiles", "./...")
	cmd.Dir = "../.."
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	for decoder := json.NewDecoder(strings.NewReader(string(out))); ; {
		var pkg struct {
			ImportPath, Name, Doc string
			Imports, GoFiles      []string
		}
		if err := decoder.Decode(&pkg); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		path := strings.TrimPrefix(pkg.ImportPath, module)
		if len(pkg.GoFiles) == 0 || strings.Contains(path, "testdata") {
			continue
		}
		if pkg.Name != "main" && !strings.HasPrefix(pkg.Doc, "Package "+pkg.Name+" ") || pkg.Doc == "" {
			t.Errorf("%s needs a comment that says what it is for, starting with \"Package %s\"; it has %q", path, pkg.Name, pkg.Doc)
		}
		for layer, forbidden := range layers {
			if !within(path, layer) {
				continue
			}
			for _, imported := range pkg.Imports {
				target, ours := strings.CutPrefix(imported, module)
				if !ours || within(target, layer) {
					continue
				}
				for _, above := range forbidden {
					if within(target, strings.TrimSuffix(above, "/")) {
						t.Errorf("%s imports %s; %s is what others build on and must not", path, target, layer)
					}
				}
			}
		}
	}
}

func within(path, parent string) bool {
	return path == parent || strings.HasPrefix(path, parent+"/")
}
