package catalog

import (
	"fmt"
	"os"
	"slices"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/declarative/registry"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/external"
)

type Result struct {
	Types   []adapter.Type
	Errors  []error
	Project bool
}

var (
	catalogMu sync.Mutex
	catalogs  = map[string]Result{}
)

func Types(cwd string, build func(declared, drivers []adapter.Type) []adapter.Type) Result {
	catalogMu.Lock()
	defer catalogMu.Unlock()
	cached, ok := catalogs[cwd]
	if !ok {
		cached = discover(cwd, build)
		catalogs[cwd] = cached
	}
	return cached
}

func discover(cwd string, build func(declared, drivers []adapter.Type) []adapter.Type) Result {
	home, homeErr := os.UserHomeDir()
	var errs []error
	if homeErr != nil {
		errs = append(errs, fmt.Errorf("user home directory: %w", homeErr))
	}
	declared, drivers, projectErrs := discoverSources("", cwd)
	errs = append(errs, projectErrs...)
	project := len(declared) > 0 || len(drivers) > 0 || len(projectErrs) > 0
	userDeclared, userDrivers, userErrs := discoverSources(home, "")
	declared = append(declared, userDeclared...)
	drivers = append(drivers, userDrivers...)
	errs = append(errs, userErrs...)
	return Result{Types: build(declared, drivers), Errors: errs, Project: project}
}

func discoverSources(home, project string) (declared, drivers []adapter.Type, errs []error) {
	declared, declaredErrs := registry.Discover(registry.DefaultDirs(home, project)...)
	drivers, driverErrs := external.Discover(external.AllowProject(), external.DefaultDirs(home, project)...)
	return declared, drivers, slices.Concat(declaredErrs, driverErrs)
}
