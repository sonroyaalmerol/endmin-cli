package worker_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker/workertest"
)

type kubeFixture struct {
	runner *workertest.Runner
	deps   worker.KubeDeps
}

func newKubeFixture(t *testing.T) *kubeFixture {
	t.Helper()
	runner := &workertest.Runner{}
	runner.Handler = func(workertest.Call) (worker.Result, error) {
		return workertest.OK("item one\nitem two\n"), nil
	}
	return &kubeFixture{
		runner: runner,
		deps: worker.KubeDeps{
			Targets: worker.Targets{
				Kube: map[string]worker.KubeTarget{
					"prod": {Context: "prod-ctx", Kubeconfig: "/home/u/.kube/config", Namespaces: []string{"app", "ops"}},
					"open": {Context: "dev-ctx"},
				},
			},
			LookPath: func(string) (string, error) { return "/usr/bin/kubectl", nil },
		},
	}
}

func TestScoutKubeArgv(t *testing.T) {
	prefix := []string{"--context=prod-ctx", "--kubeconfig=/home/u/.kube/config", "--request-timeout=20s"}
	openPrefix := []string{"--context=dev-ctx", "--request-timeout=20s"}
	cases := []struct {
		name   string
		params worker.KubeParams
		want   []string
	}{
		{
			"get with selector and output",
			worker.KubeParams{Target: "prod", Verb: "get", Resource: "pods", Selector: "app=web", Output: "wide"},
			append(slices.Clone(prefix), "-n", "app", "get", "pods", "-l", "app=web", "-o", "wide"),
		},
		{
			"describe with namespace",
			worker.KubeParams{Target: "prod", Verb: "describe", Resource: "pods", Name: "web-0", Namespace: "ops"},
			append(slices.Clone(prefix), "-n", "ops", "describe", "pods", "web-0"),
		},
		{
			"logs with container and tail",
			worker.KubeParams{Target: "prod", Verb: "logs", Name: "web-0", Container: "nginx", Tail: 50},
			append(slices.Clone(prefix), "-n", "app", "logs", "web-0", "-c", "nginx", "--tail=50"),
		},
		{
			"top nodes is not namespaced",
			worker.KubeParams{Target: "open", Verb: "top", Resource: "nodes"},
			append(slices.Clone(openPrefix), "top", "nodes"),
		},
		{
			"top pods gets the default namespace",
			worker.KubeParams{Target: "prod", Verb: "top", Resource: "pods"},
			append(slices.Clone(prefix), "-n", "app", "top", "pods"),
		},
		{
			"events",
			worker.KubeParams{Target: "open", Verb: "events"},
			append(slices.Clone(openPrefix), "get", "events", "--sort-by=.lastTimestamp"),
		},
		{
			"api-resources",
			worker.KubeParams{Target: "open", Verb: "api-resources", Output: "name"},
			append(slices.Clone(openPrefix), "api-resources", "-o", "name"),
		},
		{
			"explain",
			worker.KubeParams{Target: "open", Verb: "explain", Resource: "deployments.apps"},
			append(slices.Clone(openPrefix), "explain", "deployments.apps"),
		},
		{
			"version",
			worker.KubeParams{Target: "open", Verb: "version"},
			append(slices.Clone(openPrefix), "version"),
		},
		{
			"auth can-i",
			worker.KubeParams{Target: "open", Verb: "auth-can-i", Name: "list", Resource: "pods"},
			append(slices.Clone(openPrefix), "auth", "can-i", "list", "pods"),
		},
		{
			"secrets get with name output",
			worker.KubeParams{Target: "prod", Verb: "get", Resource: "secrets", Name: "db", Output: "name"},
			append(slices.Clone(prefix), "-n", "app", "get", "secrets", "db", "-o", "name"),
		},
		{
			"secrets describe",
			worker.KubeParams{Target: "prod", Verb: "describe", Resource: "secrets", Name: "db"},
			append(slices.Clone(prefix), "-n", "app", "describe", "secrets", "db"),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newKubeFixture(t)
			if _, err := worker.ScoutKube(context.Background(), f.runner, tc.params, f.deps); err != nil {
				t.Fatalf("ScoutKube: %v", err)
			}
			call, ok := f.runner.Last()
			if !ok || call.Name != "kubectl" {
				t.Fatalf("call = %+v, ok=%v", call, ok)
			}
			if !slices.Equal(call.Args, tc.want) {
				t.Fatalf("args = %q, want %q", call.Args, tc.want)
			}
			for _, arg := range call.Args {
				if arg == "-A" || arg == "--all-namespaces" {
					t.Fatalf("args = %q, must not include all-namespaces", call.Args)
				}
			}
		})
	}
}

func TestScoutKubeValidation(t *testing.T) {
	cases := []struct {
		name   string
		params worker.KubeParams
		mutate func(*kubeFixture)
		want   string
	}{
		{"unknown target", worker.KubeParams{Target: "nope", Verb: "get", Resource: "pods"}, nil, "Unknown kube target"},
		{"unknown verb", worker.KubeParams{Target: "prod", Verb: "delete", Resource: "pods"}, nil, "Unknown kubectl verb"},
		{"comma resource", worker.KubeParams{Target: "prod", Verb: "get", Resource: "pods,secrets"}, nil, worker.ErrKubeResourceFmt},
		{"namespace outside allow list", worker.KubeParams{Target: "prod", Verb: "get", Resource: "pods", Namespace: "other"}, nil, "is not allowed for target"},
		{"secrets yaml", worker.KubeParams{Target: "prod", Verb: "get", Resource: "secrets", Name: "db", Output: "yaml"}, nil, "Secrets on target"},
		{"secrets json", worker.KubeParams{Target: "prod", Verb: "get", Resource: "secrets", Name: "db", Output: "json"}, nil, "Secrets on target"},
		{"secrets wide", worker.KubeParams{Target: "prod", Verb: "get", Resource: "secrets", Output: "wide"}, nil, "Secrets on target"},
		{"top deployments", worker.KubeParams{Target: "prod", Verb: "top", Resource: "deployments"}, nil, worker.ErrKubeTopFmt},
		{"bad name", worker.KubeParams{Target: "prod", Verb: "describe", Resource: "pods", Name: "Bad"}, nil, worker.ErrKubeNameFmt},
		{"bad namespace", worker.KubeParams{Target: "prod", Verb: "get", Resource: "pods", Namespace: "Bad"}, nil, worker.ErrKubeNamespaceFmt},
		{"bad container", worker.KubeParams{Target: "prod", Verb: "logs", Name: "web", Container: "Bad"}, nil, worker.ErrKubeContainerFmt},
		{"bad selector", worker.KubeParams{Target: "prod", Verb: "get", Resource: "pods", Selector: "app=web\nx"}, nil, worker.ErrKubeSelectorFmt},
		{"tail too high", worker.KubeParams{Target: "prod", Verb: "logs", Name: "web", Tail: 501}, nil, worker.ErrKubeTailFmt},
		{"bad output", worker.KubeParams{Target: "prod", Verb: "get", Resource: "pods", Output: "jsonpath"}, nil, worker.ErrKubeOutputFmt},
		{"auth can-i unknown verb", worker.KubeParams{Target: "prod", Verb: "auth-can-i", Name: "fly", Resource: "pods"}, nil, worker.ErrKubeCanIFmt},
		{"logs without name", worker.KubeParams{Target: "prod", Verb: "logs"}, nil, worker.ErrKubeNameNeed},
		{"get without resource", worker.KubeParams{Target: "prod", Verb: "get"}, nil, worker.ErrKubeResourceNeed},
		{"missing kubectl", worker.KubeParams{Target: "prod", Verb: "get", Resource: "pods"}, func(f *kubeFixture) {
			f.deps.LookPath = func(string) (string, error) { return "", errors.New("missing") }
		}, worker.ErrKubeMissing},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newKubeFixture(t)
			if tc.mutate != nil {
				tc.mutate(f)
			}
			if _, err := worker.ScoutKube(context.Background(), f.runner, tc.params, f.deps); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestScoutKubeFailures(t *testing.T) {
	f := newKubeFixture(t)
	f.runner.Handler = func(workertest.Call) (worker.Result, error) {
		return worker.Result{Code: 2, Stderr: "boom\n"}, nil
	}
	_, err := worker.ScoutKube(context.Background(), f.runner, worker.KubeParams{Target: "prod", Verb: "get", Resource: "pods"}, f.deps)
	if err == nil || !strings.Contains(err.Error(), "kubectl failed (exit 2)") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("failure = %v", err)
	}
	f.runner.Handler = func(workertest.Call) (worker.Result, error) {
		return workertest.OK(""), nil
	}
	got, err := worker.ScoutKube(context.Background(), f.runner, worker.KubeParams{Target: "prod", Verb: "get", Resource: "pods"}, f.deps)
	if err != nil || got != worker.KubeNoOutput {
		t.Fatalf("empty output = %q (%v)", got, err)
	}
}
