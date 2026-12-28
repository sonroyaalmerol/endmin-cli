package manifests

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic/fake"
	"sigs.k8s.io/yaml"
)

func object(t *testing.T, text string) *unstructured.Unstructured {
	t.Helper()
	var u unstructured.Unstructured
	data, err := yaml.YAMLToJSON([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	if err := u.UnmarshalJSON(data); err != nil {
		t.Fatal(err)
	}
	return &u
}

func fakeCluster(objects ...*unstructured.Unstructured) *Cluster {
	deployments := schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"}
	kinds := []schema.GroupVersionKind{deployments, argoApplications, fluxKustomization, fluxGitRepository}
	var versions []schema.GroupVersion
	for _, kind := range kinds {
		versions = append(versions, kind.GroupVersion())
	}
	mapper := meta.NewDefaultRESTMapper(versions)
	lists := map[schema.GroupVersionResource]string{}
	for _, kind := range kinds {
		mapper.Add(kind, meta.RESTScopeNamespace)
		resource, _ := meta.UnsafeGuessKindToResource(kind)
		lists[resource] = kind.Kind + "List"
	}
	var list []runtime.Object
	for _, o := range objects {
		list = append(list, o)
	}
	return &Cluster{client: fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, list...), mapper: mapper, namespace: "default", warnings: &warnings{}}
}

const rolling = `{apiVersion: apps/v1, kind: Deployment, metadata: {name: web, namespace: shop, generation: 2}, spec: {replicas: 2}, status: {observedGeneration: 2, replicas: 3, updatedReplicas: 1, availableReplicas: 2}}`

func TestWaitReturnsTheMomentTheObjectIsReady(t *testing.T) {
	ctx := t.Context()
	c := fakeCluster(object(t, rolling))
	resource, err := c.named("deployment", "shop")
	if err != nil {
		t.Fatal(err)
	}
	var said []string
	started := time.Now()
	_, err = c.Wait(ctx, Wanted{Kind: "Deployment", Namespace: "shop", Name: "web"}, func(text string) {
		said = append(said, text)
		if len(said) > 1 {
			return
		}
		ready := object(t, strings.NewReplacer("replicas: 3", "replicas: 2", "updatedReplicas: 1", "updatedReplicas: 2").Replace(rolling))
		if _, err := resource.Update(ctx, ready, metav1.UpdateOptions{}); err != nil {
			t.Error(err)
		}
	})
	if err != nil || len(said) != 2 || !strings.Contains(said[0], "1 of 2 updated") || time.Since(started) > 20*time.Second {
		t.Fatalf("after %s: %q, %v", time.Since(started), said, err)
	}
	// Deleting is waited for in the same way.
	if _, err := c.Wait(ctx, Wanted{Kind: "deployments.apps", Namespace: "shop", Name: "web", Gone: true}, func(text string) {
		if text != "it still exists" {
			return
		}
		if err := resource.Delete(ctx, "web", metav1.DeleteOptions{}); err != nil {
			t.Error(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if last, err := c.Wait(short, Wanted{Kind: "deployment", Namespace: "shop", Name: "web"}, func(string) {}); !errors.Is(err, context.DeadlineExceeded) || last != "it does not exist" {
		t.Fatalf("%q, %v", last, err)
	}
	if _, err := c.Wait(ctx, Wanted{Kind: "gadget", Name: "x"}, nil); err == nil || !strings.Contains(err.Error(), "no kind") {
		t.Fatal(err)
	}
}

func TestStateOfObjects(t *testing.T) {
	app := func(status string) string {
		return "{apiVersion: argoproj.io/v1alpha1, kind: Application, metadata: {name: a}, status: {" + status + "}}"
	}
	flux := func(status string) string {
		return "{apiVersion: kustomize.toolkit.fluxcd.io/v1, kind: Kustomization, metadata: {name: a, generation: 1}, status: {observedGeneration: 1, " + status + "}}"
	}
	for name, tc := range map[string]struct {
		text, revision string
		want           State
	}{
		"a rollout on its way":        {rolling, "", Pending},
		"a change not seen yet":       {strings.Replace(rolling, "generation: 2}", "generation: 3}", 1), "", Pending},
		"a rollout that is stuck":     {strings.Replace(rolling, "status: {", "status: {conditions: [{type: Progressing, status: 'False', reason: ProgressDeadlineExceeded}], ", 1), "", Failed},
		"an app at the commit":        {app("sync: {status: Synced, revision: abcdef1234567}, health: {status: Healthy}"), "abcdef1", Ready},
		"an app at an older commit":   {app("sync: {status: Synced, revision: 1111111234567}, health: {status: Healthy}"), "abcdef1", Pending},
		"an app of several sources":   {app("sync: {status: Synced, revisions: [8.0.0, abcdef1234567]}, health: {status: Healthy}"), "abcdef1234567", Ready},
		"an app not healthy yet":      {app("sync: {status: Synced, revision: abcdef1}, health: {status: Progressing}"), "", Pending},
		"an app still syncing":        {app("sync: {status: Synced, revision: abcdef1}, health: {status: Healthy}, operationState: {phase: Running}"), "", Pending},
		"a failed sync of the commit": {app("sync: {status: OutOfSync, revision: abcdef1}, operationState: {phase: Failed, message: no, syncResult: {revision: abcdef1}}"), "abcdef1", Failed},
		"flux at the commit":          {flux("lastAppliedRevision: 'main@sha1:abcdef1234', conditions: [{type: Ready, status: 'True'}]"), "abcdef1234", Ready},
		"flux behind":                 {flux("lastAppliedRevision: 'main@sha1:1111111234', conditions: [{type: Ready, status: 'True'}]"), "abcdef1234", Pending},
		"flux failing on the commit":  {flux("lastAttemptedRevision: 'main@sha1:abcdef1234', conditions: [{type: Ready, status: 'False'}]"), "abcdef1234", Failed},
		"a finished job":              {"{apiVersion: batch/v1, kind: Job, metadata: {name: j}, status: {conditions: [{type: Complete, status: 'True'}]}}", "", Ready},
		"a failed job":                {"{apiVersion: batch/v1, kind: Job, metadata: {name: j}, status: {conditions: [{type: Failed, status: 'True'}]}}", "", Failed},
		"a config map":                {"{apiVersion: v1, kind: ConfigMap, metadata: {name: c}}", "", Ready},
	} {
		if got, text := StateOf(*object(t, tc.text), tc.revision); got != tc.want {
			t.Errorf("%s = %d (%s), want %d", name, got, text, tc.want)
		}
	}
}

func TestSyncAsksTheControllerTheWayItWantsToBeAsked(t *testing.T) {
	const repo = "https://example.com/apps.git"
	argo := func(name, policy string) *unstructured.Unstructured {
		return object(t, "{apiVersion: argoproj.io/v1alpha1, kind: Application, metadata: {name: "+name+", namespace: argocd}, spec: {source: {repoURL: '"+repo+"', path: "+name+", targetRevision: HEAD}, syncPolicy: "+policy+"}}")
	}
	c := fakeCluster(
		argo("auto", "{automated: {}}"),
		argo("manual", "{syncOptions: [ServerSideApply=true]}"),
		argo("paused", "{automated: {enabled: false}}"),
		object(t, "{apiVersion: kustomize.toolkit.fluxcd.io/v1, kind: Kustomization, metadata: {name: flux, namespace: flux-system}, spec: {path: ./flux, sourceRef: {kind: GitRepository, name: apps}}}"),
		object(t, "{apiVersion: source.toolkit.fluxcd.io/v1, kind: GitRepository, metadata: {name: apps, namespace: flux-system}, spec: {url: '"+repo+"', ref: {branch: main}}}"),
	)
	sources, err := c.Sources(t.Context(), repo)
	if err != nil || len(sources) != 4 {
		t.Fatalf("%+v, %v", sources, err)
	}
	for _, s := range sources {
		if !s.Follows("main", "main") || s.Follows("review", "main") {
			t.Errorf("%s follows %q", s.Owner, s.Revision)
		}
		if err := c.Sync(t.Context(), s); err != nil {
			t.Fatalf("%s: %v", s.Owner, err)
		}
		got, err := c.get(t.Context(), s.kind, s.OwnerNamespace, s.OwnerName)
		if err != nil {
			t.Fatal(err)
		}
		_, operated := mapAt(got.Object, "operation", "sync")
		switch s.OwnerName {
		case "flux":
			git, err := c.get(t.Context(), fluxGitRepository, "flux-system", "apps")
			if err != nil || git.GetAnnotations()[fluxRequested] == "" || got.GetAnnotations()[fluxRequested] == "" {
				t.Fatalf("flux was not asked: %v, %v", got.GetAnnotations(), err)
			}
		default:
			if got.GetAnnotations()[argoRefresh] != "normal" || operated != (s.OwnerName != "auto") || boolAt(got.Object, "operation", "sync", "prune") {
				t.Fatalf("%s: %v", s.Owner, got.Object)
			}
			if s.OwnerName == "manual" {
				if options := stringsAt(got.Object, "operation", "sync", "syncOptions"); len(options) != 1 {
					t.Fatalf("the sync options were lost: %v", options)
				}
				if err := c.Sync(t.Context(), s); !errors.Is(err, errSyncing) {
					t.Fatalf("a second sync = %v", err)
				}
			}
		}
	}
}
