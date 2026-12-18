package manifests

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Request is what to evaluate.
type Request struct {
	// Root is the repository's root; Path is a directory, manifest or values
	// file in it, relative to Root.
	Root, Path string
	// Source is how a controller builds Path, when that is known; it decides
	// everything the fields below leave empty.
	Source *Source
	// Build forces BuildFiles, BuildKustomize or BuildHelm.
	Build string
	// ValueFiles are more Helm values files, relative to Root.
	ValueFiles         []string
	Release, Namespace string
	// ChartCache is where charts from Helm repositories are kept.
	ChartCache string
}

// Result is what a build produced.
type Result struct {
	Objects  []Object
	Problems []Problem
	// How says what was built and with what, in a line.
	How string
	// Namespace is where objects without one go; empty for the context's.
	Namespace string
}

// Evaluate builds what req names the way its controller would, or, without
// one, the way its files say: a kustomization with kustomize, a chart with
// Helm, a values file with the chart it belongs to, and plain manifests as
// they are. Then it checks what was built.
func Evaluate(ctx context.Context, req Request) (Result, error) {
	plan, err := planFor(ctx, req)
	if err != nil {
		return Result{}, err
	}
	res := Result{How: plan.describe(), Namespace: plan.namespace}
	switch plan.build {
	case "":
		// Values of a chart this repository does not hold: only YAML.
		data, err := os.ReadFile(plan.dir)
		if err != nil {
			return res, err
		}
		_, res.Problems = Parse(data, plan.rel(plan.dir))
		return res, nil
	case BuildFiles:
		res.Objects, res.Problems, err = Files(req.Root, plan.dir, plan.recurse)
	case BuildKustomize:
		var out []byte
		if out, err = Kustomize(plan.dir); err == nil {
			res.Objects, res.Problems = Parse(out, "kustomize build of "+plan.rel(plan.dir))
		}
	case BuildHelm:
		var out []byte
		if out, err = Helm(plan.dir, plan.release, plan.namespace, plan.values); err == nil {
			res.Objects, res.Problems = Parse(out, "helm template of "+plan.chart)
		}
	}
	if err != nil {
		return res, err
	}
	res.Problems = append(res.Problems, Check(res.Objects)...)
	return res, nil
}

type plan struct {
	root, dir, build, chart string
	recurse                 bool
	values                  []string
	release, namespace      string
	owner                   string
}

func (p plan) rel(file string) string {
	if rel, err := filepath.Rel(p.root, file); err == nil {
		return filepath.ToSlash(rel)
	}
	return file
}

func (p plan) describe() string {
	var how string
	switch p.build {
	case BuildHelm:
		how = "helm template of " + p.chart
		if len(p.values) > 0 {
			rels := make([]string, len(p.values))
			for i, v := range p.values {
				rels[i] = p.rel(v)
			}
			how += " with values " + strings.Join(rels, ", ")
		}
	case BuildKustomize:
		how = "kustomize build of " + p.rel(p.dir)
	case BuildFiles:
		how = "the manifests in " + p.rel(p.dir)
		if p.recurse {
			how += " and below"
		}
	default:
		return "YAML syntax only: " + p.rel(p.dir) + " holds no manifests and no chart in this repository uses it; give a context so the application that uses it is found"
	}
	if p.namespace != "" {
		how += ", into namespace " + p.namespace
	}
	if p.owner != "" {
		how += ", as " + p.owner + " does"
	}
	return how
}

// inside resolves rel against root and refuses what leaves it.
func inside(root, rel string) (string, error) {
	path := filepath.Join(root, filepath.FromSlash(rel))
	if back, err := filepath.Rel(root, path); err != nil || back == ".." || strings.HasPrefix(back, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s is outside the repository", rel)
	}
	return path, nil
}

func planFor(ctx context.Context, req Request) (plan, error) {
	p := plan{root: req.Root, release: req.Release, namespace: req.Namespace, build: req.Build}
	for _, v := range req.ValueFiles {
		file, err := inside(req.Root, v)
		if err != nil {
			return p, err
		}
		p.values = append(p.values, file)
	}
	if s := req.Source; s != nil {
		p.owner, p.recurse = s.Owner, s.Recurse
		if p.namespace == "" {
			p.namespace = s.Namespace
		}
		if p.release == "" {
			p.release = s.Release
		}
		if p.build == "" {
			p.build = s.Build
		}
		values := make([]string, 0, len(s.ValueFiles)+1)
		for _, v := range s.ValueFiles {
			file, err := inside(req.Root, v)
			if err != nil {
				return p, err
			}
			values = append(values, file)
		}
		if len(s.Values) > 0 {
			file := filepath.Join(req.ChartCache, "inline-values", nameClean(s.Owner)+".yaml")
			if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
				return p, err
			}
			if err := os.WriteFile(file, s.Values, 0o600); err != nil {
				return p, err
			}
			values = append(values, file)
		}
		p.values = append(values, p.values...)
		if s.Chart != nil {
			dir, err := Pull(ctx, req.ChartCache, *s.Chart)
			if err != nil {
				return p, err
			}
			p.dir, p.build, p.chart = dir, BuildHelm, s.Chart.String()
			return p, nil
		}
		dir, err := inside(req.Root, s.Dir)
		if err != nil {
			return p, err
		}
		p.dir = dir
	} else {
		target, err := inside(req.Root, req.Path)
		if err != nil {
			return p, err
		}
		p.dir, p.recurse = target, true
	}
	info, err := os.Stat(p.dir)
	if err != nil {
		return p, err
	}
	if !info.IsDir() {
		return fileplan(p, req)
	}
	if p.build == "" {
		p.build = BuildFiles
		if hasAny(p.dir, "kustomization.yaml", "kustomization.yml", "Kustomization") {
			p.build = BuildKustomize
		}
		if hasAny(p.dir, "Chart.yaml") {
			p.build = BuildHelm
		}
	}
	if p.build == BuildHelm {
		p.chart = p.rel(p.dir)
		if p.release == "" {
			p.release = filepath.Base(p.dir)
		}
	}
	return p, nil
}

// fileplan decides how to evaluate one file: a kustomization builds its
// directory, manifests are read as they are, and a values file is rendered
// with the chart above it.
func fileplan(p plan, req Request) (plan, error) {
	file := p.dir
	switch base := filepath.Base(file); {
	case base == "kustomization.yaml" || base == "kustomization.yml" || base == "Kustomization":
		p.dir, p.build = filepath.Dir(file), BuildKustomize
		return p, nil
	case base == "Chart.yaml" || base == "values.yaml" && hasAny(filepath.Dir(file), "Chart.yaml"):
		p.dir, p.build, p.chart = filepath.Dir(file), BuildHelm, p.rel(filepath.Dir(file))
		if p.release == "" {
			p.release = filepath.Base(p.dir)
		}
		return p, nil
	}
	if p.build == BuildFiles {
		return p, nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return p, err
	}
	if objects, _ := Parse(data, ""); len(objects) > 0 && p.build == "" {
		p.build, p.recurse = BuildFiles, false
		return p, nil
	}
	// Values: find the chart above it in the repository.
	for dir := filepath.Dir(file); ; dir = filepath.Dir(dir) {
		if hasAny(dir, "Chart.yaml") {
			p.values = append(p.values, file)
			p.dir, p.build, p.chart = dir, BuildHelm, p.rel(dir)
			if p.release == "" {
				p.release = filepath.Base(dir)
			}
			return p, nil
		}
		if dir == req.Root || dir == filepath.Dir(dir) {
			break
		}
	}
	if p.build == BuildHelm {
		return p, errors.New("no chart above the values file in this repository; give a context so the application that uses it is found")
	}
	p.build = ""
	return p, nil
}

func hasAny(dir string, names ...string) bool {
	for _, name := range names {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return true
		}
	}
	return false
}
