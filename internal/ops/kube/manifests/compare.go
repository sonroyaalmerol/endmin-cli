package manifests

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chart/loader"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// ChartChange is how two versions of a chart differ for who deploys it.
type ChartChange struct {
	App, Kube [2]string
	// Added, Removed and Changed are the default values, by path.
	Added, Removed, Changed []string
	Dependencies            []string
	// Links are where the chart says its source is.
	Links []string
}

// maxChanges bounds how many values of a kind are named.
const maxChanges = 60

// CompareCharts pulls two versions of a chart and compares them.
func CompareCharts(ctx context.Context, cache, repo, name, from, to string) (ChartChange, error) {
	var charts [2]*chart.Chart
	for i, version := range []string{from, to} {
		file, err := Pull(ctx, cache, RemoteChart{Repo: repo, Name: name, Version: version})
		if err != nil {
			return ChartChange{}, err
		}
		if charts[i], err = loader.Load(file); err != nil {
			return ChartChange{}, err
		}
	}
	return compareCharts(charts[0], charts[1]), nil
}

func compareCharts(a, b *chart.Chart) ChartChange {
	out := ChartChange{
		App:   [2]string{a.Metadata.AppVersion, b.Metadata.AppVersion},
		Kube:  [2]string{a.Metadata.KubeVersion, b.Metadata.KubeVersion},
		Links: append(slices.Clone(b.Metadata.Sources), b.Metadata.Home),
	}
	before, after := map[string]any{}, map[string]any{}
	flatten("", a.Values, before)
	flatten("", b.Values, after)
	for _, path := range slices.Sorted(maps.Keys(after)) {
		old, had := before[path]
		switch {
		case !had:
			out.Added = append(out.Added, path+": "+base.Clip(valueText(after[path]), shownValue))
		case !reflect.DeepEqual(old, after[path]):
			out.Changed = append(out.Changed, path+": "+changedText(valueText(old), valueText(after[path])))
		}
	}
	var fresh []string // values only the new version has
	for path := range after {
		if _, had := before[path]; !had {
			fresh = append(fresh, path)
		}
	}
	for _, path := range slices.Sorted(maps.Keys(before)) {
		// One that became a map, or a part of one, is among the new ones.
		if _, has := after[path]; !has && !slices.ContainsFunc(fresh, func(other string) bool {
			return strings.HasPrefix(other, path+".") || strings.HasPrefix(path, other+".")
		}) {
			out.Removed = append(out.Removed, path)
		}
	}
	versions := map[string][2]string{}
	for i, c := range []*chart.Chart{a, b} {
		for _, dep := range c.Metadata.Dependencies {
			pair := versions[dep.Name]
			pair[i] = dep.Version
			versions[dep.Name] = pair
		}
	}
	for _, name := range slices.Sorted(maps.Keys(versions)) {
		if pair := versions[name]; pair[0] != pair[1] {
			out.Dependencies = append(out.Dependencies, name+" "+orNone(pair[0])+" → "+orNone(pair[1]))
		}
	}
	return out
}

func orNone(text string) string {
	if text == "" {
		return "none"
	}
	return text
}

// flatten lays nested values out by path. An empty map is a value too.
func flatten(prefix string, values map[string]any, into map[string]any) {
	for key, value := range values {
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		if inner, ok := value.(map[string]any); ok && len(inner) > 0 {
			flatten(path, inner, into)
			continue
		}
		into[path] = value
	}
}

// shownValue is how much of a value is shown, in characters.
const shownValue = 70

// valueText is a value on one line, as YAML would take it.
func valueText(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%v", value)
	}
	return string(data)
}

// changedText shows two long values from where they start to differ.
func changedText(a, b string) string {
	x, y := []rune(a), []rune(b)
	if max(len(x), len(y)) > shownValue {
		same := 0
		for same < len(x) && same < len(y) && x[same] == y[same] {
			same++
		}
		if same > 25 {
			same -= 15
			x, y = append([]rune("…"), x[same:]...), append([]rune("…"), y[same:]...)
		}
	}
	return base.Clip(string(x), shownValue) + " → " + base.Clip(string(y), shownValue)
}

// String is the change as a model reads it.
func (c ChartChange) String() string {
	var out base.TextBuffer
	if c.App[0] != c.App[1] {
		out.Add("App version: " + orNone(c.App[0]) + " → " + orNone(c.App[1]) + "\n")
	}
	if c.Kube[0] != c.Kube[1] {
		out.Add("Kubernetes it needs: " + orNone(c.Kube[0]) + " → " + orNone(c.Kube[1]) + "\n")
	}
	if len(c.Dependencies) > 0 {
		out.Add("Dependencies: " + strings.Join(c.Dependencies, ", ") + "\n")
	}
	for _, part := range []struct {
		title string
		list  []string
	}{
		{"Default values that are gone (check the ones your values set)", c.Removed},
		{"Default values that changed", c.Changed},
		{"Default values that are new", c.Added},
	} {
		if len(part.list) == 0 {
			continue
		}
		out.Add(part.title + ":\n")
		for i, line := range part.list {
			if i == maxChanges {
				out.Addf("- and %d more\n", len(part.list)-i)
				break
			}
			out.Add("- " + line + "\n")
		}
	}
	if len(c.Added)+len(c.Removed)+len(c.Changed) == 0 {
		out.Add("The default values did not change.\n")
	}
	return out.String()
}
