package manifests

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
)

// Wanted is what to wait for.
type Wanted struct {
	// Kind is a kind or resource as kubectl takes it, such as deployment or
	// applications.argoproj.io.
	Kind, Namespace, Name string
	// Gone waits until the object no longer exists.
	Gone bool
	// Revision is the commit a GitOps object must have applied.
	Revision string
}

// relist bounds how long a lost event can go unnoticed.
const relist = 30 * time.Second

// ErrFailed is when the object waited for reached a state it does not leave
// by itself.
var ErrFailed = errors.New("manifests: it failed")

// Wait watches an object until it is as wanted, and returns the last it said
// about itself. tell is called with each change of that. It ends with
// ErrFailed as soon as waiting longer would not help, and with ctx's error
// when that ends first.
func (c *Cluster) Wait(ctx context.Context, want Wanted, tell func(string)) (string, error) {
	resource, err := c.named(want.Kind, want.Namespace)
	if err != nil {
		return "", err
	}
	last := ""
	again := time.NewTicker(relist)
	defer again.Stop()
	for {
		events, stop := follow(ctx, resource, want.Name)
		object, err := resource.Get(ctx, want.Name, metav1.GetOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			stop()
			if ctx.Err() != nil {
				return last, ctx.Err()
			}
			return last, err
		}
		if err != nil {
			object = nil
		}
		for open := true; open; {
			state, text := Pending, "it does not exist"
			switch {
			case object == nil && want.Gone:
				state = Ready
			case object != nil && want.Gone:
				text = "it still exists"
				if at := object.GetDeletionTimestamp(); at != nil {
					text = "it is being deleted"
					if holds := object.GetFinalizers(); len(holds) > 0 {
						text += ", held by " + strings.Join(holds, ", ")
					}
				}
			case object != nil:
				state, text = StateOf(*object, want.Revision)
			}
			if text != last {
				last = text
				tell(text)
			}
			switch state {
			case Ready:
				stop()
				return last, nil
			case Failed:
				stop()
				return last, ErrFailed
			}
			select {
			case <-ctx.Done():
				stop()
				return last, ctx.Err()
			case <-again.C:
				open = false
			case event, ok := <-events:
				changed, isObject := event.Object.(*unstructured.Unstructured)
				switch {
				case !ok || event.Type == watch.Error:
					// Without a watch, look again after a moment.
					open = false
					select {
					case <-ctx.Done():
					case <-time.After(2 * time.Second):
					}
				case !isObject || changed.GetName() != want.Name:
				case event.Type == watch.Deleted:
					object = nil
				default:
					object = changed
				}
			}
		}
		stop()
	}
}

// follow watches one object. When it cannot, as without the right to, the
// events stay away and the caller's relist finds the changes.
func follow(ctx context.Context, resource dynamic.ResourceInterface, name string) (<-chan watch.Event, func()) {
	watcher, err := resource.Watch(ctx, metav1.ListOptions{FieldSelector: "metadata.name=" + name})
	if err != nil {
		poll, cancel := context.WithTimeout(ctx, 5*time.Second)
		events := make(chan watch.Event)
		context.AfterFunc(poll, func() { close(events) })
		return events, cancel
	}
	return watcher.ResultChan(), watcher.Stop
}

// named is where objects of a kind live, the kind written as for kubectl.
func (c *Cluster) named(kind, namespace string) (dynamic.ResourceInterface, error) {
	versioned, group := schema.ParseResourceArg(strings.ToLower(kind))
	asked := group.WithVersion("")
	if versioned != nil {
		if _, err := c.mapper.ResourceFor(*versioned); err == nil {
			asked = *versioned
		}
	}
	resource, err := c.mapper.ResourceFor(asked)
	if err != nil {
		if meta.IsNoMatchError(err) {
			return nil, fmt.Errorf("the cluster has no kind %q", kind)
		}
		return nil, err
	}
	gvk, err := c.mapper.KindFor(resource)
	if err != nil {
		return nil, err
	}
	return c.resource(gvk, namespace)
}
