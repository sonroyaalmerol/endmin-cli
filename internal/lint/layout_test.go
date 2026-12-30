package lint

import (
	"strings"
	"testing"
)

const module = "github.com/sonroyaalmerol/endmin-cli/"

// layers lists, for the packages others build on, what they must not import.
// A prefix covers everything below it.
var layers = map[string][]string{
	"internal/base":                          {"internal/", "internal/agent", "core"},
	"internal/spec":                          {"internal/", "internal/agent", "core"},
	"internal/base/process/tree":             {"internal/base/process/memory", "internal/base/process/leftovers"},
	"internal/llm/modelio":                   {"internal/", "internal/agent", "core"},
	"internal/llm/contextbudget/output":      {"internal/", "internal/agent", "core"},
	"internal/llm/wire":                      {"internal/workflow", "internal/agent", "core", "internal/llm/toolloop", "internal/llm/classifier", "internal/llm/mcp", "internal/llm/failover"},
	"internal/secrets":                       {"internal/workflow", "internal/ops/command", "internal/agent", "core"},
	"internal/ops/command":                   {"internal/workflow", "internal/agent", "core"},
	"internal/ops/command/shell/cmdrules":    {"internal/workflow", "internal/agent", "core", "internal/ops/command/shell"},
	"internal/llm":                           {"internal/workflow", "internal/agent", "core"},
	"internal/agent":                         {"internal/workflow", "core"},
	"internal/agent/acp":                     {"internal/", "core"},
	"internal/guidance":                      {"internal/workflow", "internal/ops/command", "internal/agent", "core"},
	"internal/ops/programs":                  {"internal/", "internal/agent", "core"},
	"internal/ui/desktop":                    {"internal/workflow", "internal/ops/command", "internal/agent", "core"},
	"internal/ops/risk":                      {"internal/", "internal/agent", "core"},
	"internal/auth/cloudflare":               {"internal/workflow", "internal/ops/command", "internal/settings", "internal/llm", "internal/agent", "core"},
	"internal/rfc":                           {"internal/workflow", "internal/ops/command", "internal/agent", "core"},
	"internal/storage":                       {"internal/workflow", "internal/ops/command", "internal/settings", "internal/agent", "core"},
	"internal/git/snapshots":                 {"internal/workflow", "internal/ops/command", "internal/settings", "internal/agent", "core"},
	"internal/ops/kube/registry":             {"internal/", "internal/agent", "core"},
	"internal/ops/kube/upgrades":             {"internal/workflow", "internal/ops/command", "internal/agent", "core"},
	"internal/ops/kube/manifests":            {"internal/workflow", "internal/ops/command", "internal/agent", "core"},
	"internal/workflow":                      {"core", "internal/ui/app", "internal/ui/tui", "internal/ui/web"},
	"internal/workflow/types/coding/commit":  {"internal/llm", "internal/agent", "core"},
	"internal/workflow/types/coding/kept":    {"internal/llm", "internal/agent", "core"},
	"internal/workflow/types/coding/inspect": {"internal/agent", "core"},
	"internal/workflow/types/coding/scope":   {"internal/agent", "core"},
	"internal/workflow/tools":                {"internal/workflow/types"},
	"internal/workflow/flow":                 {"internal/workflow", "internal/llm", "internal/agent", "core"},
	"internal/workflow/manifest":             {"internal/workflow/types", "internal/workflow/tools", "internal/llm", "internal/agent", "core"},
	"internal/workflow/builtin":              {"internal/workflow/types", "internal/workflow/tools", "internal/llm", "internal/agent", "core"},
	"internal/workflow/limits":               {"internal/workflow/types", "internal/workflow/tools", "internal/agent", "core"},
	"internal/workflow/vfs":                  {"internal/workflow/types", "internal/llm", "internal/agent", "core"},
	"internal/workflow/engine":               {"internal/workflow/types", "internal/workflow/worker", "internal/llm", "internal/agent", "core"},
	"internal/workflow/worker":               {"internal/workflow/types"},
	"core":                                   {"internal/ui/app", "internal/ui/daemon", "internal/ui/tui", "internal/ui/web"},
	"internal/ui/app":                        {"internal/ui/daemon", "internal/ui/tui", "internal/ui/web"},
	"internal/ui/app/scoped":                 {"internal/ui/daemon", "internal/ui/tui", "internal/ui/web", "internal/ui/app"},
	"internal/ui/app/modelrow":               {"internal/ui/daemon", "internal/ui/tui", "internal/ui/web", "internal/ui/app"},
	// A frontend draws what the daemon says and knows nothing of what it is
	// about, so that a new feature needs no change to any of them.
	"internal/ui/view":                 {"internal/ui/app", "internal/ui/daemon", "internal/settings", "internal/ui/setup", "internal/llm", "internal/agent", "core"},
	"internal/ui/tui":                  {"internal/ui/app", "internal/ui/daemon", "internal/settings", "internal/ui/setup", "internal/llm", "internal/agent", "core"},
	"internal/ui/web":                  {"internal/ui/daemon", "internal/settings", "internal/ui/setup", "internal/llm", "internal/agent", "core"},
	"internal/ui/daemon/wire":          {"internal/ui/app", "internal/settings", "internal/ui/setup", "internal/llm", "internal/agent", "core"},
	"internal/ui/daemon/client":        {"internal/ui/app", "internal/settings", "internal/ui/setup", "internal/llm", "internal/agent", "core"},
	"internal/llm/metrics":             {"internal/", "internal/agent", "core"},
	"internal/llm/failover":            {"internal/llm/classifier", "internal/llm/toolloop", "internal/llm/mcp"},
	"internal/llm/mcp":                 {"internal/llm/classifier", "internal/llm/failover", "internal/llm/toolloop"},
	"internal/llm/classifier":          {"internal/llm/toolloop", "internal/llm/mcp"},
	"internal/llm/toolloop":            {"internal/llm/classifier"},
	"internal/llm/toolloop/tooldef":    {"internal/llm/toolloop", "internal/workflow", "internal/agent", "core"},
	"internal/llm/toolloop/fstools":    {"internal/workflow", "internal/agent", "core"},
	"internal/llm/toolloop/gitinspect": {"internal/workflow", "internal/agent", "core"},
	"internal/llm/toolloop/projcheck":  {"internal/workflow", "internal/agent", "core"},
	"internal/llm/toolloop/verify":     {"internal/workflow", "internal/agent", "core"},
	"internal/llm/toolloop/waituntil":  {"internal/workflow", "internal/agent", "core"},
	"internal/llm/toolloop/web":        {"internal/workflow", "internal/agent", "core"},
	"internal/workflow/codegraph":      {"internal/workflow", "internal/llm", "internal/agent", "core"},
	"internal/edit/codecheck":          {"internal/llm", "internal/workflow", "internal/agent", "core"},
}

var allowed = map[string][]string{
	"internal/llm/metrics": {"internal/spec"},
	"internal/agent/acp":   {"internal/base"},
	"internal/ui/app/scoped": {
		"internal/ui/app/modelrow",
		"internal/ui/app/overlay",
		"internal/ui/app/pages",
	},
	"internal/ui/app/modelrow": {"internal/ui/app/pages"},
}

func TestPackagesAreDescribedAndPointOneWay(t *testing.T) {
	t.Parallel()
	for _, pkg := range listModule(t).ours {
		path := strings.TrimPrefix(pkg.ImportPath, module)
		if len(pkg.GoFiles) == 0 || strings.Contains(path, "testdata") {
			continue
		}
		if pkg.Name != "main" && !strings.HasPrefix(pkg.Doc, "Package "+pkg.Name+" ") || pkg.Doc == "" {
			t.Errorf("%s needs a comment that says what it is for, starting with \"Package %s\"; it has %q", path, pkg.Name, pkg.Doc)
		}
		for layer, forbidden := range layers {
			if within(path, layer) {
				checkImportsOutsideLayer(t, path, layer, forbidden, pkg.Imports)
			}
		}
	}
}

func TestLayersNamePackagesThatExist(t *testing.T) {
	t.Parallel()
	pkgs := map[string]bool{}
	for _, pkg := range listModule(t).ours {
		pkgs[strings.TrimPrefix(pkg.ImportPath, module)] = true
	}
	exists := func(name string) bool {
		if pkgs[name] {
			return true
		}
		for path := range pkgs {
			if within(path, name) {
				return true
			}
		}
		return false
	}
	for layer, forbidden := range layers {
		if !exists(layer) {
			t.Errorf("layer %q names no package", layer)
		}
		for _, above := range forbidden {
			name := strings.TrimSuffix(above, "/")
			if name == "internal" || name == "core" {
				continue
			}
			if !exists(name) {
				t.Errorf("layer %q forbids %q, which names no package", layer, above)
			}
		}
	}
	for layer, exceptions := range allowed {
		if !exists(layer) {
			t.Errorf("layer %q allows packages but names no package", layer)
		}
		for _, exception := range exceptions {
			if !exists(exception) {
				t.Errorf("layer %q allows %q, which names no package", layer, exception)
			}
		}
	}
}

func checkImportsOutsideLayer(t *testing.T, path, layer string, forbidden, imports []string) {
	t.Helper()
	for _, imported := range imports {
		target, ok := strings.CutPrefix(imported, module)
		if !ok || within(target, layer) || permittedImport(layer, target) {
			continue
		}
		for _, above := range forbidden {
			if within(target, strings.TrimSuffix(above, "/")) {
				t.Errorf("%s imports %s; %s is what others build on and must not", path, target, layer)
			}
		}
	}
}

func permittedImport(layer, target string) bool {
	for _, exception := range allowed[layer] {
		if within(target, exception) {
			return true
		}
	}
	return false
}

func within(path, parent string) bool {
	return path == parent || strings.HasPrefix(path, parent+"/")
}
