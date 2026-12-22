package manifests

import (
	"context"
	"fmt"
	"path"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/yaml"
)

// Build kinds.
const (
	BuildFiles     = "files"
	BuildKustomize = "kustomize"
	BuildHelm      = "helm"
)

// Source is how a GitOps controller builds part of a repository: which
// directory, with which tool and values, into which namespace. Paths are
// relative to the repository's root, with forward slashes.
type Source struct {
	// Owner names the object that says so, such as "Argo CD Application
	// argocd/comet".
	Owner string
	// OwnerNamespace and OwnerName find that object, of kind.
	OwnerNamespace, OwnerName string
	kind                      schema.GroupVersionKind
	// Revision is the branch, tag or commit of this repository it follows;
	// empty for the default branch.
	Revision string
	// Build is BuildFiles, BuildKustomize or BuildHelm; empty lets the
	// files decide.
	Build string
	// Dir is the directory built; empty for a chart from a Helm repository.
	Dir string
	// Recurse reads the subdirectories of Dir too, for BuildFiles.
	Recurse bool
	// Chart is the chart when it comes from a Helm or OCI repository.
	Chart *RemoteChart
	// ValueFiles are values files in this repository; Values are values
	// written in the owner itself.
	ValueFiles []string
	Values     []byte
	Release    string
	Namespace  string
}

// Uses says whether the source builds file, a path in the repository: a
// file in its directory, or one of its values files.
func (s Source) Uses(file string) bool {
	file = path.Clean(strings.ReplaceAll(file, `\`, "/"))
	if s.Dir != "" && (file == s.Dir || strings.HasPrefix(file, s.Dir+"/") || s.Dir == ".") {
		return true
	}
	for _, values := range s.ValueFiles {
		if values == file {
			return true
		}
	}
	return false
}

var (
	argoApplications  = schema.GroupVersionKind{Group: "argoproj.io", Version: "v1alpha1", Kind: "Application"}
	fluxKustomization = schema.GroupVersionKind{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Kind: "Kustomization"}
	fluxGitRepository = schema.GroupVersionKind{Group: "source.toolkit.fluxcd.io", Version: "v1", Kind: "GitRepository"}
)

// SameRepo says whether two repository URLs name the same repository.
func SameRepo(a, b string) bool {
	norm := func(url string) string {
		url = strings.ToLower(strings.TrimSpace(url))
		url = strings.TrimSuffix(strings.TrimSuffix(url, "/"), ".git")
		for _, scheme := range []string{"https://", "http://", "ssh://"} {
			rest, ok := strings.CutPrefix(url, scheme)
			if !ok {
				continue
			}
			authority, path, _ := strings.Cut(rest, "/")
			if _, after, found := strings.Cut(authority, "@"); found {
				authority = after
			}
			if host, _, found := strings.Cut(authority, ":"); found {
				authority = host
			}
			return authority + "/" + path
		}
		url = strings.TrimPrefix(url, "git@")
		return strings.Replace(url, ":", "/", 1)
	}
	return a != "" && norm(a) == norm(b)
}

// Sources are the ways the controllers of the cluster build repo, as its
// Argo CD Applications and Flux Kustomizations say. A cluster without one
// of those has none of its sources.
func (c *Cluster) Sources(ctx context.Context, repo string) ([]Source, error) {
	var out []Source
	apps, err := c.list(ctx, argoApplications)
	if err != nil {
		return nil, err
	}
	for _, app := range apps {
		out = append(out, argoSources(app, repo)...)
	}
	kustomizations, err := c.list(ctx, fluxKustomization)
	if err != nil {
		return nil, err
	}
	for _, k := range kustomizations {
		if source, ok := c.fluxSource(ctx, k, repo); ok {
			out = append(out, source)
		}
	}
	return out, nil
}

// list lists every object of gvk; none when the cluster has no such kind.
func (c *Cluster) list(ctx context.Context, gvk schema.GroupVersionKind) ([]unstructured.Unstructured, error) {
	mapping, err := c.mapper.RESTMapping(gvk.GroupKind())
	if err != nil {
		return nil, nil
	}
	list, err := c.client.Resource(mapping.Resource).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("manifests: list %s: %w", gvk.Kind, err)
	}
	return list.Items, nil
}

// The fields of an owner are read leniently: a field that is missing or of
// another type is as good as not set.

func str(object map[string]any, fields ...string) string {
	value, found, err := unstructured.NestedString(object, fields...)
	if err != nil || !found {
		return ""
	}
	return value
}

func mapAt(object map[string]any, fields ...string) (map[string]any, bool) {
	value, found, err := unstructured.NestedMap(object, fields...)
	return value, found && err == nil
}

func listAt(object map[string]any, fields ...string) []any {
	value, found, err := unstructured.NestedSlice(object, fields...)
	if err != nil || !found {
		return nil
	}
	return value
}

func stringsAt(object map[string]any, fields ...string) []string {
	value, found, err := unstructured.NestedStringSlice(object, fields...)
	if err != nil || !found {
		return nil
	}
	return value
}

func boolAt(object map[string]any, fields ...string) bool {
	value, found, err := unstructured.NestedBool(object, fields...)
	return found && err == nil && value
}

// argoSources are the sources of an Argo CD Application that build repo.
func argoSources(app unstructured.Unstructured, repo string) []Source {
	spec, _ := mapAt(app.Object, "spec")
	var sources []map[string]any
	if one, ok := mapAt(spec, "source"); ok {
		sources = append(sources, one)
	}
	for _, item := range listAt(spec, "sources") {
		if m, ok := item.(map[string]any); ok {
			sources = append(sources, m)
		}
	}
	// A source with a ref lends its repository to the $ref/ paths of the
	// values files of the others.
	refs, revision := map[string]string{}, ""
	for _, s := range sources {
		if ref := str(s, "ref"); ref != "" {
			refs[ref] = str(s, "repoURL")
		}
		if SameRepo(str(s, "repoURL"), repo) {
			revision = str(s, "targetRevision")
		}
	}
	owner := "Argo CD Application " + app.GetNamespace() + "/" + app.GetName()
	namespace := str(spec, "destination", "namespace")
	var out []Source
	for _, s := range sources {
		url, dir, chart := str(s, "repoURL"), str(s, "path"), str(s, "chart")
		inRepo := SameRepo(url, repo) && dir != ""
		if !inRepo && chart == "" {
			continue
		}
		source := Source{
			Owner: owner, OwnerNamespace: app.GetNamespace(), OwnerName: app.GetName(), kind: argoApplications,
			Revision: revision, Dir: path.Clean(dir), Namespace: namespace, Release: app.GetName(),
		}
		if inRepo {
			source.Revision = str(s, "targetRevision")
		} else {
			source.Dir = ""
			source.Chart = &RemoteChart{Repo: url, Name: chart, Version: str(s, "targetRevision")}
		}
		if helm, ok := mapAt(s, "helm"); ok || chart != "" {
			source.Build = BuildHelm
			if release := str(helm, "releaseName"); release != "" {
				source.Release = release
			}
			for _, file := range stringsAt(helm, "valueFiles") {
				ref, rest, ok := strings.Cut(file, "/")
				referenced := ok && strings.HasPrefix(ref, "$")
				switch {
				case referenced && SameRepo(refs[ref[1:]], repo):
					source.ValueFiles = append(source.ValueFiles, path.Clean(rest))
				case !referenced && inRepo:
					source.ValueFiles = append(source.ValueFiles, path.Join(source.Dir, file))
				}
			}
			if object, ok := mapAt(helm, "valuesObject"); ok {
				if data, err := yaml.Marshal(object); err == nil {
					source.Values = data
				}
			} else if text := str(helm, "values"); text != "" {
				source.Values = []byte(text)
			}
		} else if _, ok := mapAt(s, "kustomize"); ok {
			source.Build = BuildKustomize
		} else if directory, ok := mapAt(s, "directory"); ok {
			source.Build = BuildFiles
			source.Recurse = boolAt(directory, "recurse")
		}
		// A remote chart counts only when this repository holds its values.
		if source.Chart != nil && len(source.ValueFiles) == 0 {
			continue
		}
		out = append(out, source)
	}
	return out
}

// fluxSource is how a Flux Kustomization builds repo, when it does.
func (c *Cluster) fluxSource(ctx context.Context, k unstructured.Unstructured, repo string) (Source, bool) {
	spec, _ := mapAt(k.Object, "spec")
	if str(spec, "sourceRef", "kind") != "GitRepository" {
		return Source{}, false
	}
	git, err := c.gitRepository(ctx, k)
	if err != nil || !SameRepo(str(git.Object, "spec", "url"), repo) {
		return Source{}, false
	}
	// Anything but a branch is a fixed version, which a push does not move.
	revision := str(git.Object, "spec", "ref", "branch")
	for _, fixed := range []string{"name", "semver", "tag", "commit"} {
		if at := str(git.Object, "spec", "ref", fixed); at != "" {
			revision = at
		}
	}
	if revision == "" {
		revision = "master" // what Flux takes when nothing is set
	}
	dir := path.Clean(strings.TrimPrefix(str(spec, "path"), "./"))
	// Flux builds a directory without a kustomization as if it had one
	// listing every manifest below it.
	return Source{
		Owner: "Flux Kustomization " + k.GetNamespace() + "/" + k.GetName(), OwnerNamespace: k.GetNamespace(), OwnerName: k.GetName(), kind: fluxKustomization,
		Revision: revision, Dir: dir, Recurse: true, Namespace: str(spec, "targetNamespace"),
	}, true
}
