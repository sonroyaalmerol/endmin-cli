package manifests

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/cli"
	"helm.sh/helm/v3/pkg/registry"
)

// RemoteChart is a chart a controller pulls from a Helm or OCI repository
// rather than from the Git repository.
type RemoteChart struct {
	Repo, Name, Version string
}

func (c RemoteChart) String() string {
	return fmt.Sprintf("%s %s from %s", c.Name, c.Version, c.Repo)
}

// Pull fetches the chart into cache, as helm pull does, and returns its
// directory. A version pulled before is not fetched again.
func Pull(cache string, c RemoteChart) (string, error) {
	if c.Name == "" || c.Version == "" || strings.ContainsAny(c.Version, "*^~><=| ") {
		return "", fmt.Errorf("manifests: %s: only an exact chart version can be evaluated", c)
	}
	dir := filepath.Join(cache, nameClean(c.Repo), c.Name+"-"+c.Version)
	if _, err := os.Stat(filepath.Join(dir, c.Name, "Chart.yaml")); err == nil {
		return filepath.Join(dir, c.Name), nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	client, err := registry.NewClient()
	if err != nil {
		return "", err
	}
	pull := action.NewPullWithOpts(action.WithConfig(&action.Configuration{RegistryClient: client}))
	pull.Settings = cli.New()
	pull.Version = c.Version
	pull.Untar = true
	pull.UntarDir = dir
	pull.DestDir = dir
	ref := c.Name
	if strings.HasPrefix(c.Repo, "oci://") {
		ref = strings.TrimRight(c.Repo, "/") + "/" + c.Name
	} else {
		pull.RepoURL = c.Repo
	}
	if _, err := pull.Run(ref); err != nil {
		return "", fmt.Errorf("manifests: pull %s: %w", c, err)
	}
	return filepath.Join(dir, c.Name), nil
}

func nameClean(text string) string {
	return strings.Trim(strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' {
			return r
		}
		return '_'
	}, text), "_")
}

// missingDependencies are the chart's dependencies that are not in its
// charts directory, which helm template would fail on.
func missingDependencies(c *chart.Chart) []string {
	present := map[string]bool{}
	for _, dep := range c.Dependencies() {
		present[dep.Name()] = true
	}
	var missing []string
	for _, dep := range c.Metadata.Dependencies {
		if !present[dep.Name] {
			missing = append(missing, dep.Name)
		}
	}
	return missing
}
