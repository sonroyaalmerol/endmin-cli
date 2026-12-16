// Package manifests evaluates Kubernetes manifests the way a cluster and a
// GitOps controller will: it reads YAML strictly, builds kustomizations with
// kustomize and charts with Helm's own engine, checks built-in kinds against
// their Go types so that a misspelt or misplaced field is caught, and asks a
// live cluster for a server-side dry run, which also checks custom resources,
// admission webhooks and what would change. Everything runs in this process
// with the libraries those tools are made of, so nothing depends on which
// command-line tools a machine has.
package manifests

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/engine"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/kustomize/api/krusty"
	"sigs.k8s.io/kustomize/kyaml/filesys"
	"sigs.k8s.io/yaml"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// Object is one manifest.
type Object struct {
	*unstructured.Unstructured
	// Source is where it came from: a file and document, or a render.
	Source string
}

// ID names the object as kubectl would: kind/namespace/name.
func (o Object) ID() string {
	id := o.GetKind() + "/"
	if ns := o.GetNamespace(); ns != "" {
		id += ns + "/"
	}
	return id + o.GetName()
}

// Problem is something wrong with a manifest.
type Problem struct {
	Source string
	Text   string
}

func (p Problem) String() string { return p.Source + ": " + p.Text }

// Parse reads every YAML document of data. A document that is not YAML, or
// repeats a key, is a problem; one without apiVersion and kind is no
// manifest, such as a values or kustomization file, and is left out.
func Parse(data []byte, source string) ([]Object, []Problem) {
	var objects []Object
	var problems []Problem
	reader := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(data)))
	for doc := 1; ; doc++ {
		raw, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		where := fmt.Sprintf("%s (document %d)", source, doc)
		if err != nil {
			problems = append(problems, Problem{where, err.Error()})
			break
		}
		if len(bytes.TrimSpace(raw)) == 0 || isComments(raw) {
			continue
		}
		object, err := yaml.YAMLToJSONStrict(raw)
		if err != nil {
			problems = append(problems, Problem{where, err.Error()})
			continue
		}
		var head struct {
			APIVersion string `json:"apiVersion"`
			Kind       string `json:"kind"`
		}
		if json.Unmarshal(object, &head) != nil || head.APIVersion == "" && head.Kind == "" {
			continue // not a manifest
		}
		var u unstructured.Unstructured
		if err := u.UnmarshalJSON(object); err != nil {
			problems = append(problems, Problem{where, err.Error()})
			continue
		}
		if u.IsList() {
			if err := u.EachListItem(func(item runtime.Object) error {
				objects = append(objects, Object{item.(*unstructured.Unstructured), where})
				return nil
			}); err != nil {
				problems = append(problems, Problem{where, err.Error()})
			}
			continue
		}
		objects = append(objects, Object{&u, where})
	}
	return objects, problems
}

func isComments(doc []byte) bool {
	for line := range strings.SplitSeq(string(doc), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			return false
		}
	}
	return true
}

// Files parses the YAML files of path, a file or a directory, and with
// recurse those of its subdirectories, as they are, without building
// anything. Paths in sources are relative to root, with forward slashes.
func Files(root, path string, recurse bool) ([]Object, []Problem, error) {
	var objects []Object
	var problems []Problem
	err := filepath.WalkDir(path, func(file string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name := entry.Name(); file != path && (!recurse || strings.HasPrefix(name, ".") || name == "templates") {
				return filepath.SkipDir // templates are only YAML once rendered
			}
			return nil
		}
		if ext := filepath.Ext(file); ext != ".yaml" && ext != ".yml" {
			return nil
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, file)
		if err != nil {
			rel = file
		}
		found, wrong := Parse(data, filepath.ToSlash(rel))
		objects = append(objects, found...)
		problems = append(problems, wrong...)
		return nil
	})
	return objects, problems, err
}

// Kustomize builds the kustomization in dir as kubectl kustomize does.
func Kustomize(dir string) ([]byte, error) {
	options := krusty.MakeDefaultOptions()
	resources, err := krusty.MakeKustomizer(options).Run(filesys.MakeFsOnDisk(), dir)
	if err != nil {
		return nil, err
	}
	return resources.AsYaml()
}

// Helm renders the chart in dir, a directory or an archive, as helm
// template does, with the values files
// given, and checks the values against the chart's schema. Templates that
// look up the cluster render as if it were empty.
func Helm(dir, release, namespace string, valueFiles []string) ([]byte, error) {
	chart, err := loader.Load(dir)
	if err != nil {
		return nil, err
	}
	if missing := missingDependencies(chart); len(missing) > 0 {
		return nil, fmt.Errorf("the chart's dependencies %s are not in its charts directory; helm dependency build fetches them", strings.Join(missing, ", "))
	}
	given := map[string]any{}
	for _, file := range valueFiles {
		values, err := chartutil.ReadValuesFile(file)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Base(file), err)
		}
		given = mergeValues(given, values)
	}
	if namespace == "" {
		namespace = "default"
	}
	options := chartutil.ReleaseOptions{Name: release, Namespace: namespace, Revision: 1, IsInstall: true}
	all, err := chartutil.ToRenderValues(chart, given, options, chartutil.DefaultCapabilities.Copy())
	if err != nil {
		return nil, err
	}
	rendered, err := engine.Render(chart, all)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(rendered))
	for name := range rendered {
		if ext := filepath.Ext(name); (ext == ".yaml" || ext == ".yml") && !strings.HasPrefix(filepath.Base(name), "_") {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	var out base.TextBuffer
	for _, name := range names {
		if text := strings.TrimSpace(rendered[name]); text != "" {
			out.Addf("---\n# Source: %s\n%s\n", name, text)
		}
	}
	return []byte(out.String()), nil
}

// strict decodes built-in kinds into their Go types and refuses unknown or
// repeated fields.
var strict = serializer.NewCodecFactory(scheme.Scheme, serializer.EnableStrict).UniversalDeserializer()

// Check finds what is wrong with objects without a cluster: a missing name,
// two objects with one identity, and, for kinds Kubernetes has built in,
// fields that are unknown or of the wrong type. Custom resources are left to
// a dry run, which knows their schemas.
func Check(objects []Object) []Problem {
	var problems []Problem
	seen := map[string]string{}
	for _, o := range objects {
		if o.GetName() == "" && o.GetGenerateName() == "" {
			problems = append(problems, Problem{o.Source, o.GetKind() + " has no metadata.name"})
			continue
		}
		if first, dup := seen[o.ID()]; dup {
			problems = append(problems, Problem{o.Source, o.ID() + " is also defined in " + first})
		}
		seen[o.ID()] = o.Source
		data, err := o.MarshalJSON()
		if err != nil {
			problems = append(problems, Problem{o.Source, err.Error()})
			continue
		}
		if _, _, err := strict.Decode(data, nil, nil); err != nil && !runtime.IsNotRegisteredError(err) {
			problems = append(problems, Problem{o.Source, o.ID() + ": " + err.Error()})
		}
	}
	return problems
}

// mergeValues lays b over a as helm does with values files: maps merge key
// by key, anything else in b replaces what a has.
func mergeValues(a, b map[string]any) map[string]any {
	for k, v := range b {
		if bm, ok := v.(map[string]any); ok {
			if am, ok := a[k].(map[string]any); ok {
				a[k] = mergeValues(am, bm)
				continue
			}
		}
		a[k] = v
	}
	return a
}
