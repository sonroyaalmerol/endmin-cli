package manifests

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/restmapper"
	"k8s.io/client-go/tools/clientcmd"
)

// Outcome is what applying one object would do.
type Outcome struct {
	ID string
	// Action is create, change, unchanged or refused.
	Action string
	// Paths are the fields that would change, at most maxPaths of them.
	Paths []string
	// Reason is why the cluster refused it.
	Reason string
	// Hook says the object is a Helm or Argo CD hook, which the controller
	// creates while it syncs and usually deletes after.
	Hook bool
	// Unset are fields that would differ which the manifest does not set:
	// ones the server defaults, or ones the manifest no longer sets.
	Unset []string
	// Warnings are what the server warned about, such as a PodSecurity
	// violation.
	Warnings []string
}

const (
	maxPaths     = 20
	fieldManager = "endmin-dry-run"
)

// Cluster is a live cluster, reached through a kubeconfig context.
type Cluster struct {
	client    dynamic.Interface
	mapper    meta.RESTMapper
	namespace string
	warnings  *warnings
}

// warnings keeps the warnings the server sends, such as a PodSecurity
// violation, for the object being dry-run.
type warnings struct {
	mu   sync.Mutex
	list []string
}

func (w *warnings) HandleWarningHeader(_ int, _ string, text string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.list = append(w.list, text)
}

func (w *warnings) take() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	list := w.list
	w.list = nil
	return list
}

// Connect reaches the cluster of the kubeconfig context.
func Connect(kubeContext string) (*Cluster, error) {
	loader := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		clientcmd.NewDefaultClientConfigLoadingRules(),
		&clientcmd.ConfigOverrides{CurrentContext: kubeContext})
	config, err := loader.ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("manifests: kubeconfig: %w", err)
	}
	namespace, _, err := loader.Namespace()
	if err != nil || namespace == "" {
		namespace = metav1.NamespaceDefault
	}
	seen := &warnings{}
	config.WarningHandler = seen
	disco, err := discovery.NewDiscoveryClientForConfig(config)
	if err != nil {
		return nil, err
	}
	client, err := dynamic.NewForConfig(config)
	if err != nil {
		return nil, err
	}
	cached := memory.NewMemCacheClient(disco)
	mapper := restmapper.NewShortcutExpander(restmapper.NewDeferredDiscoveryRESTMapper(cached), cached, nil)
	return &Cluster{client: client, mapper: mapper, namespace: namespace, warnings: seen}, nil
}

// resource is where objects of gvk live, in namespace when they are
// namespaced.
func (c *Cluster) resource(gvk schema.GroupVersionKind, namespace string) (dynamic.ResourceInterface, error) {
	mapping, err := c.mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	if err != nil {
		if meta.IsNoMatchError(err) {
			return nil, fmt.Errorf("the cluster has no %s; install its CRD first, or check apiVersion", gvk)
		}
		return nil, err
	}
	if mapping.Scope.Name() != meta.RESTScopeNameNamespace {
		return c.client.Resource(mapping.Resource), nil
	}
	if namespace == "" {
		namespace = c.namespace
	}
	return c.client.Resource(mapping.Resource).Namespace(namespace), nil
}

// DryRun asks the cluster what applying objects would do, with a
// server-side apply that the server checks in full, against schemas,
// admission webhooks and the live objects, and then discards. Nothing is
// changed. namespace is where objects without one go, as the controller
// would put them. Values are never reported, only the paths of fields that
// would change, so that a Secret's data stays out of the answer.
func (c *Cluster) DryRun(ctx context.Context, namespace string, objects []Object) ([]Outcome, error) {
	force := true
	outcomes := make([]Outcome, 0, len(objects))
	for _, o := range objects {
		if err := ctx.Err(); err != nil {
			return outcomes, err
		}
		annotations := o.GetAnnotations()
		out := Outcome{ID: o.ID(), Hook: annotations["helm.sh/hook"] != "" || annotations["argocd.argoproj.io/hook"] != ""}
		ns := o.GetNamespace()
		if ns == "" {
			ns = namespace
		}
		resource, err := c.resource(o.GroupVersionKind(), ns)
		if err != nil {
			out.Action, out.Reason = "refused", err.Error()
			outcomes = append(outcomes, out)
			continue
		}
		live, err := resource.Get(ctx, o.GetName(), metav1.GetOptions{})
		exists := err == nil
		if err != nil && !apierrors.IsNotFound(err) {
			out.Action, out.Reason = "refused", reason(err)
			outcomes = append(outcomes, out)
			continue
		}
		data, err := o.MarshalJSON()
		if err != nil {
			return outcomes, err
		}
		c.warnings.take()
		applied, err := resource.Patch(ctx, o.GetName(), types.ApplyPatchType, data,
			metav1.PatchOptions{DryRun: []string{metav1.DryRunAll}, FieldManager: fieldManager, Force: &force})
		out.Warnings = c.warnings.take()
		switch {
		case err != nil:
			out.Action, out.Reason = "refused", reason(err)
		case !exists:
			out.Action = "create"
		default:
			// A field the manifest does not set differs because the server
			// defaults it, or because the manifest stopped setting it; either
			// way it is not a change the manifest spells out.
			for _, path := range changed("", comparable(live.Object), comparable(applied.Object), nil) {
				if has(o.Object, path) {
					out.Paths = append(out.Paths, path)
				} else {
					out.Unset = append(out.Unset, path)
				}
			}
			out.Action = "change"
			if len(out.Paths) == 0 {
				out.Action = "unchanged"
			}
		}
		outcomes = append(outcomes, out)
	}
	return outcomes, nil
}

func reason(err error) string {
	var status apierrors.APIStatus
	if errors.As(err, &status) {
		return status.Status().Message
	}
	return err.Error()
}

// comparable drops what the server changes on every write.
func comparable(object map[string]any) map[string]any {
	out := make(map[string]any, len(object))
	for k, v := range object {
		if k != "status" {
			out[k] = v
		}
	}
	if m, ok := object["metadata"].(map[string]any); ok {
		kept := make(map[string]any, len(m))
		for k, v := range m {
			switch k {
			case "managedFields", "resourceVersion", "generation", "uid", "creationTimestamp":
			default:
				kept[k] = v
			}
		}
		out["metadata"] = kept
	}
	return out
}

// changed lists the paths at which a and b differ.
func changed(path string, a, b any, out []string) []string {
	if len(out) >= maxPaths {
		return out
	}
	am, aMap := a.(map[string]any)
	bm, bMap := b.(map[string]any)
	if aMap && bMap {
		keys := make([]string, 0, len(am)+len(bm))
		for k := range am {
			keys = append(keys, k)
		}
		for k := range bm {
			if _, ok := am[k]; !ok {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		for _, k := range keys {
			out = changed(path+"."+k, am[k], bm[k], out)
		}
		return out
	}
	al, aList := a.([]any)
	bl, bList := b.([]any)
	if aList && bList && len(al) == len(bl) {
		for i := range al {
			out = changed(path+"["+strconv.Itoa(i)+"]", al[i], bl[i], out)
		}
		return out
	}
	if !reflect.DeepEqual(a, b) {
		out = append(out, path)
	}
	return out
}

// has says whether the object has a value at path, as changed writes paths.
func has(object any, path string) bool {
	for path != "" {
		switch {
		case path[0] == '.':
			end := strings.IndexAny(path[1:], ".[")
			if end < 0 {
				end = len(path) - 1
			}
			m, ok := object.(map[string]any)
			if !ok {
				return false
			}
			if object, ok = m[path[1:end+1]]; !ok {
				return false
			}
			path = path[end+1:]
		case path[0] == '[':
			end := strings.IndexByte(path, ']')
			i, err := strconv.Atoi(path[1:end])
			list, ok := object.([]any)
			if err != nil || !ok || i >= len(list) {
				return false
			}
			object, path = list[i], path[end+1:]
		default:
			return false
		}
	}
	return true
}
