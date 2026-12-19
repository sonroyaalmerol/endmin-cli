package manifests

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/kube/registry"
	"helm.sh/helm/v3/pkg/chart"
	"sigs.k8s.io/yaml"
)

// RemoteChart is a chart a controller pulls from a Helm or OCI repository
// rather than from the Git repository.
type RemoteChart struct {
	Repo, Name, Version string
}

func (c RemoteChart) String() string {
	return fmt.Sprintf("%s %s from %s", c.Name, c.Version, c.Repo)
}

// ChartVersion is one version of a chart, as a repository lists it.
type ChartVersion struct {
	Version    string   `json:"version"`
	AppVersion string   `json:"appVersion"`
	Home       string   `json:"home"`
	Sources    []string `json:"sources"`
	Deprecated bool     `json:"deprecated"`
	URLs       []string `json:"urls"`
}

// onRegistry says whether repo is an OCI registry, which Argo CD names
// without a scheme, and returns it without one.
func onRegistry(repo string) (string, bool) {
	rest, ok := strings.CutPrefix(repo, "oci://")
	return rest, ok || !strings.Contains(repo, "://")
}

// Versions lists the versions of a chart in a Helm repository or a public
// OCI registry, which says no more than the version of each.
func Versions(ctx context.Context, repo, name string) ([]ChartVersion, error) {
	if rest, ok := onRegistry(repo); ok {
		from, err := registry.Open(strings.TrimRight(rest, "/") + "/" + name)
		if err != nil {
			return nil, err
		}
		tags, _, err := from.Tags(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]ChartVersion, 0, len(tags))
		for _, tag := range tags {
			out = append(out, ChartVersion{Version: strings.ReplaceAll(tag, "_", "+")})
		}
		return out, nil
	}
	raw, err := registry.Fetch(ctx, strings.TrimRight(repo, "/")+"/index.yaml", nil)
	if err != nil {
		return nil, err
	}
	var index struct {
		Entries map[string][]ChartVersion `json:"entries"`
	}
	if err := yaml.Unmarshal(raw, &index); err != nil {
		return nil, fmt.Errorf("read the repository index: %w", err)
	}
	if len(index.Entries[name]) == 0 {
		return nil, fmt.Errorf("the repository has no chart %s", name)
	}
	return index.Entries[name], nil
}

// Pull fetches the chart into cache, as helm pull does, and returns the path
// of its archive. A version pulled before is not fetched again. Helm
// repositories and public OCI registries are supported; it is done here, with
// plain HTTP, rather than with Helm's downloader, which would bring all of
// kubectl into the binary.
func Pull(ctx context.Context, cache string, c RemoteChart) (string, error) {
	if c.Name == "" || c.Version == "" || strings.ContainsAny(c.Version, "*^~><=| ") {
		return "", fmt.Errorf("manifests: %s: only an exact chart version can be evaluated", c)
	}
	file := filepath.Join(cache, nameClean(c.Repo), c.Name+"-"+c.Version+".tgz")
	if _, err := os.Stat(file); err == nil {
		return file, nil
	}
	var data []byte
	var err error
	if rest, ok := onRegistry(c.Repo); ok {
		data, err = pullOCI(ctx, rest, c)
	} else {
		data, err = pullHTTP(ctx, c)
	}
	if err != nil {
		return "", fmt.Errorf("manifests: pull %s: %w", c, err)
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return "", err
	}
	if err := fileio.WriteAtomic(file, data, 0o600); err != nil {
		return "", err
	}
	return file, nil
}

// pullHTTP reads the repository's index and downloads the version's archive.
func pullHTTP(ctx context.Context, c RemoteChart) ([]byte, error) {
	base := strings.TrimRight(c.Repo, "/") + "/"
	entries, err := Versions(ctx, c.Repo, c.Name)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if strings.TrimPrefix(entry.Version, "v") != strings.TrimPrefix(c.Version, "v") || len(entry.URLs) == 0 {
			continue
		}
		ref, err := url.Parse(entry.URLs[0])
		if err != nil {
			return nil, err
		}
		root, err := url.Parse(base)
		if err != nil {
			return nil, err
		}
		return registry.Fetch(ctx, root.ResolveReference(ref).String(), nil)
	}
	return nil, fmt.Errorf("the repository has no version %s of %s", c.Version, c.Name)
}

const helmLayer = "application/vnd.cncf.helm.chart.content.v1.tar+gzip"

// pullOCI downloads the chart layer from a public registry.
func pullOCI(ctx context.Context, repo string, c RemoteChart) ([]byte, error) {
	from, err := registry.Open(strings.TrimRight(repo, "/") + "/" + c.Name)
	if err != nil {
		return nil, err
	}
	// A tag cannot hold the + of a version, which Helm writes as _.
	raw, _, err := from.Manifest(ctx, strings.ReplaceAll(c.Version, "+", "_"), "application/vnd.oci.image.manifest.v1+json")
	if err != nil {
		return nil, err
	}
	var manifest struct {
		Layers []struct {
			MediaType string `json:"mediaType"`
			Digest    string `json:"digest"`
		} `json:"layers"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return nil, err
	}
	for _, layer := range manifest.Layers {
		if layer.MediaType != helmLayer {
			continue
		}
		data, err := from.Blob(ctx, layer.Digest)
		if err != nil {
			return nil, err
		}
		if sum := sha256.Sum256(data); "sha256:"+hex.EncodeToString(sum[:]) != layer.Digest {
			return nil, fmt.Errorf("the chart does not match its digest %s", layer.Digest)
		}
		return data, nil
	}
	return nil, errors.New("the artifact holds no Helm chart")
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
