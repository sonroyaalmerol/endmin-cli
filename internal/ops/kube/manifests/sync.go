package manifests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

// Both controllers poll Git every few minutes. Sync has them look now:
//   - Argo CD refreshes an Application with an annotation. One that syncs
//     automatically then does; one that does not is given the sync
//     operation that its own "Sync" button gives it, without pruning.
//   - Flux reconciles an object when its requestedAt annotation changes.
//
// See https://argo-cd.readthedocs.io/en/stable/user-guide/sync-kubectl/ and
// https://fluxcd.io/flux/components/kustomize/kustomizations/.

const (
	argoRefresh   = "argocd.argoproj.io/refresh"
	fluxRequested = "reconcile.fluxcd.io/requestedAt"
)

var (
	errSuspended = errors.New("it is suspended, so it does not sync until it is resumed")
	errSyncing   = errors.New("a sync of it is already running")
)

// Follows says whether the source builds what is on branch; main is the
// repository's default branch, which a source without a revision follows.
func (s Source) Follows(branch, main string) bool {
	switch s.Revision {
	case "", "HEAD":
		return branch == main
	case branch, "refs/heads/" + branch:
		return true
	}
	return false
}

// Kind is the kind of the source's owner, as Wait takes it.
func (s Source) Kind() string { return s.kind.Kind + "." + s.kind.Group }

// Sync has the controller apply what is in Git for the source now.
func (c *Cluster) Sync(ctx context.Context, s Source) error {
	object, err := c.get(ctx, s.kind, s.OwnerNamespace, s.OwnerName)
	if err != nil {
		return err
	}
	if s.kind != argoApplications {
		return c.syncFlux(ctx, object)
	}
	patch := map[string]any{"metadata": map[string]any{"annotations": map[string]any{argoRefresh: "normal"}}}
	if _, automated := mapAt(object.Object, "spec", "syncPolicy", "automated"); !automated || off(object.Object) {
		if _, requested := mapAt(object.Object, "operation"); requested || str(object.Object, "status", "operationState", "phase") == "Running" {
			return errSyncing
		}
		// Argo CD does not give such an operation the options of the sync
		// policy by itself.
		sync := map[string]any{"syncStrategy": map[string]any{"hook": map[string]any{}}}
		if options := stringsAt(object.Object, "spec", "syncPolicy", "syncOptions"); len(options) > 0 {
			sync["syncOptions"] = options
		}
		patch["operation"] = map[string]any{"initiatedBy": map[string]any{"username": "endmin"}, "sync": sync}
	}
	return c.patch(ctx, object, patch)
}

// off says whether an automated sync policy is there but turned off.
func off(app map[string]any) bool {
	enabled, found, err := unstructured.NestedBool(app, "spec", "syncPolicy", "automated", "enabled")
	return err == nil && found && !enabled
}

// syncFlux has the source fetched before what is built from it.
func (c *Cluster) syncFlux(ctx context.Context, k *unstructured.Unstructured) error {
	git, err := c.gitRepository(ctx, *k)
	if err != nil {
		return err
	}
	if boolAt(k.Object, "spec", "suspend") || boolAt(git.Object, "spec", "suspend") {
		return errSuspended
	}
	now := time.Now().Format(time.RFC3339Nano)
	for _, object := range []*unstructured.Unstructured{git, k} {
		if err := c.patch(ctx, object, map[string]any{"metadata": map[string]any{"annotations": map[string]any{fluxRequested: now}}}); err != nil {
			return err
		}
	}
	return nil
}

func (c *Cluster) patch(ctx context.Context, object *unstructured.Unstructured, patch map[string]any) error {
	data, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	resource, err := c.resource(object.GroupVersionKind(), object.GetNamespace())
	if err != nil {
		return err
	}
	if _, err := resource.Patch(ctx, object.GetName(), types.MergePatchType, data, metav1.PatchOptions{FieldManager: "endmin"}); err != nil {
		return fmt.Errorf("manifests: %s", reason(err))
	}
	return nil
}

func (c *Cluster) get(ctx context.Context, kind schema.GroupVersionKind, namespace, name string) (*unstructured.Unstructured, error) {
	resource, err := c.resource(kind, namespace)
	if err != nil {
		return nil, err
	}
	return resource.Get(ctx, name, metav1.GetOptions{})
}

// gitRepository is the GitRepository a Flux Kustomization builds from.
func (c *Cluster) gitRepository(ctx context.Context, k unstructured.Unstructured) (*unstructured.Unstructured, error) {
	if kind := str(k.Object, "spec", "sourceRef", "kind"); kind != fluxGitRepository.Kind {
		return nil, fmt.Errorf("manifests: it is built from a %s, not from a Git repository", kind)
	}
	namespace := str(k.Object, "spec", "sourceRef", "namespace")
	if namespace == "" {
		namespace = k.GetNamespace()
	}
	return c.get(ctx, fluxGitRepository, namespace, str(k.Object, "spec", "sourceRef", "name"))
}
