package manifests

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"helm.sh/helm/v3/pkg/chart"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

const deployment = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: comet
  namespace: comet
spec:
  replicas: 1
  selector:
    matchLabels: {app: comet}
  template:
    metadata:
      labels: {app: comet}
    spec:
      containers:
        - name: comet
          image: comet:1
`

func ids(objects []Object) []string {
	out := make([]string, len(objects))
	for i, o := range objects {
		out[i] = o.ID()
	}
	return out
}

func TestParseKeepsManifestsAndReportsBadYAML(t *testing.T) {
	data := deployment + "---\n# only a comment\n---\nreplicas: 3\n---\nkind: [\n---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\nmetadata: {name: b}\n"
	objects, problems := Parse([]byte(data), "app.yaml")
	if got := ids(objects); !slices.Equal(got, []string{"Deployment/comet/comet"}) {
		t.Fatalf("objects = %v", got)
	}
	if len(problems) != 2 || !strings.Contains(problems[0].String(), "app.yaml (document 4)") || !strings.Contains(problems[1].Text, "metadata") {
		t.Fatalf("problems = %v, want the broken document and the repeated key", problems)
	}
}

func TestCheckCatchesFieldsTheTypesDoNotHave(t *testing.T) {
	bad := strings.Replace(deployment, "replicas: 1", "replica: 1", 1)
	objects, _ := Parse([]byte(bad+"---\n"+deployment+"---\napiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata: {name: comet, namespace: argocd}\nspec: {anything: goes}\n"), "app.yaml")
	problems := Check(objects)
	if len(problems) != 2 || !strings.Contains(problems[0].Text, `unknown field "spec.replica"`) || !strings.Contains(problems[1].Text, "also defined in") {
		t.Fatalf("problems = %v, want the unknown field and the duplicate, and nothing about the custom resource", problems)
	}
}

func TestKustomizeBuildsLikeKubectl(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "base", "deployment.yaml"), deployment)
	write(t, filepath.Join(dir, "base", "kustomization.yaml"), "resources: [deployment.yaml]\n")
	write(t, filepath.Join(dir, "prod", "kustomization.yaml"), "resources: [../base]\nnamePrefix: prod-\nimages: [{name: comet, newTag: \"2\"}]\n")
	out, err := Kustomize(filepath.Join(dir, "prod"))
	if err != nil {
		t.Fatal(err)
	}
	objects, problems := Parse(out, "build")
	if len(problems) > 0 || !slices.Equal(ids(objects), []string{"Deployment/comet/prod-comet"}) || !strings.Contains(string(out), "image: comet:2") {
		t.Fatalf("build = %s, problems %v", out, problems)
	}
	if _, err := Kustomize(filepath.Join(dir, "base", "missing")); err == nil {
		t.Fatal("building a missing kustomization succeeded")
	}
}

func TestHelmRendersWithValuesAndSchema(t *testing.T) {
	dir := t.TempDir()
	chart := filepath.Join(dir, "chart")
	write(t, filepath.Join(chart, "Chart.yaml"), "apiVersion: v2\nname: comet\nversion: 0.1.0\n")
	write(t, filepath.Join(chart, "values.yaml"), "replicas: 1\n")
	write(t, filepath.Join(chart, "values.schema.json"), `{"type":"object","properties":{"replicas":{"type":"integer"}}}`)
	write(t, filepath.Join(chart, "templates", "cm.yaml"), "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ .Release.Name }}\n  namespace: {{ .Release.Namespace }}\ndata:\n  replicas: {{ .Values.replicas | quote }}\n")
	write(t, filepath.Join(chart, "templates", "NOTES.txt"), "hello")
	write(t, filepath.Join(dir, "prod.yaml"), "replicas: 3\n")
	out, err := Helm(chart, "comet", "media", []string{filepath.Join(dir, "prod.yaml")})
	if err != nil {
		t.Fatal(err)
	}
	objects, _ := Parse(out, "helm")
	if !slices.Equal(ids(objects), []string{"ConfigMap/media/comet"}) || !strings.Contains(string(out), `replicas: "3"`) || strings.Contains(string(out), "hello") {
		t.Fatalf("rendered %s", out)
	}
	write(t, filepath.Join(dir, "bad.yaml"), "replicas: three\n")
	if _, err := Helm(chart, "comet", "media", []string{filepath.Join(dir, "bad.yaml")}); err == nil || !strings.Contains(err.Error(), "replicas") {
		t.Fatalf("values against the schema = %v, want a schema error", err)
	}
}

func TestFilesSkipsChartTemplates(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "apps", "comet.yaml"), deployment)
	write(t, filepath.Join(dir, "apps", "chart", "templates", "x.yaml"), "{{ if }}")
	write(t, filepath.Join(dir, "apps", "README.md"), "not yaml")
	objects, problems, err := Files(dir, filepath.Join(dir, "apps"), true)
	if err != nil || len(problems) > 0 || !slices.Equal(ids(objects), []string{"Deployment/comet/comet"}) || objects[0].Source != "apps/comet.yaml (document 1)" {
		t.Fatalf("objects = %v, problems %v, err %v", objects, problems, err)
	}
}

func TestChangedListsFieldPathsOnly(t *testing.T) {
	live := map[string]any{"metadata": map[string]any{"name": "s", "resourceVersion": "1"}, "data": map[string]any{"password": "old", "user": "u"}, "status": map[string]any{"x": 1}}
	next := map[string]any{"metadata": map[string]any{"name": "s", "resourceVersion": "2"}, "data": map[string]any{"password": "new", "user": "u"}, "status": map[string]any{"x": 2}}
	if got := changed("", comparable(live), comparable(next), nil); !slices.Equal(got, []string{".data.password"}) {
		t.Fatalf("changed = %v", got)
	}
}

func writeChart(t *testing.T, dir string) {
	t.Helper()
	write(t, filepath.Join(dir, "Chart.yaml"), "apiVersion: v2\nname: app\nversion: 0.1.0\n")
	write(t, filepath.Join(dir, "values.yaml"), "replicas: 1\n")
	write(t, filepath.Join(dir, "templates", "cm.yaml"), "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ .Release.Name }}\ndata:\n  replicas: {{ .Values.replicas | quote }}\n")
}

func TestEvaluateDecidesHowToBuildFromTheFiles(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "plain", "comet.yaml"), deployment)
	write(t, filepath.Join(root, "kust", "deployment.yaml"), deployment)
	write(t, filepath.Join(root, "kust", "kustomization.yaml"), "resources: [deployment.yaml]\nnamespace: media\n")
	writeChart(t, filepath.Join(root, "charts", "app"))
	write(t, filepath.Join(root, "charts", "app", "env", "prod.yaml"), "replicas: 4\n")
	write(t, filepath.Join(root, "orphan-values.yaml"), "replicas: 4\n")
	for _, tc := range []struct{ path, how, id string }{
		{"plain", "the manifests in plain and below", "Deployment/comet/comet"},
		{"plain/comet.yaml", "the manifests in plain/comet.yaml", "Deployment/comet/comet"},
		{"kust", "kustomize build of kust", "Deployment/media/comet"},
		{"kust/kustomization.yaml", "kustomize build of kust", "Deployment/media/comet"},
		{"charts/app", "helm template of charts/app", "ConfigMap/app"},
		{"charts/app/env/prod.yaml", "helm template of charts/app with values charts/app/env/prod.yaml", "ConfigMap/app"},
	} {
		res, err := Evaluate(t.Context(), Request{Root: root, Path: tc.path})
		if err != nil || !strings.HasPrefix(res.How, tc.how) || len(res.Objects) != 1 || res.Objects[0].ID() != tc.id || len(res.Problems) > 0 {
			t.Fatalf("%s: %+v, %v", tc.path, res, err)
		}
	}
	res, err := Evaluate(t.Context(), Request{Root: root, Path: "charts/app/env/prod.yaml"})
	if err != nil || !strings.Contains(fmt.Sprint(res.Objects[0].Object), "replicas:4") {
		t.Fatalf("the values file was not used: %+v", res.Objects)
	}
	res, err = Evaluate(t.Context(), Request{Root: root, Path: "orphan-values.yaml"})
	if err != nil || !strings.HasPrefix(res.How, "YAML syntax only") || len(res.Objects) != 0 {
		t.Fatalf("orphan values = %+v, %v", res, err)
	}
	if _, err := Evaluate(t.Context(), Request{Root: root, Path: "../outside"}); err == nil {
		t.Fatal("a path outside the repository was evaluated")
	}
}

func TestSameRepoMatchesSchemeAndSCPURLsWithUserinfoAndPorts(t *testing.T) {
	for _, pair := range [][2]string{
		{"https://host/org/repo", "ssh://git@host:2222/org/repo"},
		{"https://user@host:443/org/repo.git", "git@host:org/repo"},
		{"http://host:80/org/repo/", "ssh://host/org/repo"},
	} {
		if !SameRepo(pair[0], pair[1]) {
			t.Errorf("SameRepo(%q, %q) = false, want the same repository", pair[0], pair[1])
		}
	}
}

func TestSameRepoRejectsDifferentOrEmptyURLs(t *testing.T) {
	if SameRepo("https://host/org/repo", "https://host/org/other") {
		t.Error("SameRepo matched two different repositories")
	}
	if SameRepo("", "https://host/org/repo") {
		t.Error("SameRepo matched an empty URL")
	}
}

func TestArgoApplicationsSayHowTheirPathsAreBuilt(t *testing.T) {
	const repo = "https://codeberg.org/me/k8s-apps.git"
	app := func(name, spec string) unstructured.Unstructured {
		var u unstructured.Unstructured
		if err := yaml.Unmarshal([]byte("apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata: {name: "+name+", namespace: argocd}\nspec:\n"+spec), &u.Object); err != nil {
			t.Fatal(err)
		}
		return u
	}
	single := argoSources(app("comet", "  destination: {namespace: comet}\n  source: {repoURL: 'git@codeberg.org:me/k8s-apps', path: comet, directory: {recurse: true}}\n"), repo)
	if len(single) != 1 || single[0].Build != BuildFiles || !single[0].Recurse || single[0].Namespace != "comet" || !single[0].Uses("comet/deployment.yaml") {
		t.Fatalf("single source = %+v", single)
	}
	multi := argoSources(app("grafana", "  destination: {namespace: monitoring}\n  sources:\n"+
		"    - {repoURL: 'https://grafana.github.io/helm-charts', chart: grafana, targetRevision: 8.0.0, helm: {releaseName: graf, valueFiles: ['$values/grafana/values.yaml']}}\n"+
		"    - {repoURL: '"+repo+"', targetRevision: main, ref: values}\n"), repo)
	if len(multi) != 1 || multi[0].Chart == nil || multi[0].Chart.Version != "8.0.0" || multi[0].Release != "graf" || !multi[0].Uses("grafana/values.yaml") || multi[0].Build != BuildHelm {
		t.Fatalf("multi source = %+v", multi)
	}
	if !multi[0].Uses(`grafana\values.yaml`) {
		t.Fatal("a backslash-separated values file was not used")
	}
	if !single[0].Uses(`comet\deployment.yaml`) {
		t.Fatal("a backslash-separated path in the built directory was not used")
	}
	if single[0].Uses(`other\deployment.yaml`) {
		t.Fatal("a backslash-separated path outside the built directory was used")
	}
	if other := argoSources(app("x", "  source: {repoURL: 'https://example.com/other.git', path: x}\n"), repo); len(other) != 0 {
		t.Fatalf("an application of another repository = %+v", other)
	}
}

func TestCompareChartsNamesTheValuesThatChanged(t *testing.T) {
	version := func(app string, values map[string]any) *chart.Chart {
		return &chart.Chart{Metadata: &chart.Metadata{Name: "x", AppVersion: app}, Values: values}
	}
	long := strings.Repeat("the same start ", 8)
	change := compareCharts(
		version("1", map[string]any{"image": map[string]any{"tag": "1"}, "old": true, "selector": map[string]any{"os": "linux"}, "text": long + "a"}),
		version("2", map[string]any{"image": map[string]any{"tag": "2"}, "fresh": 1, "selector": map[string]any{}, "text": long + "b"}))
	text := change.String()
	for _, want := range []string{"App version: 1 → 2", "- old\n", `- image.tag: "1" → "2"`, "- fresh: 1", "- selector: {}", `a" → …`} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "selector.os") {
		t.Errorf("a value that became a map is called gone:\n%s", text)
	}
}
