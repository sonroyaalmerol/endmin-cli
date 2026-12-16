package manifests

import (
	"cmp"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// State is how far an object is on its way to being ready.
type State int

// The states of an object.
const (
	Pending State = iota
	Ready
	// Failed is when waiting longer would not help.
	Failed
)

// StateOf says whether an object is ready, and what it says about itself.
// revision is the Git commit an Argo CD Application or a Flux Kustomization
// must have applied; empty takes whichever it has.
func StateOf(object unstructured.Unstructured, revision string) (State, string) {
	o := object.Object
	if seen, ok := intAt(o, "status", "observedGeneration"); ok && seen < object.GetGeneration() {
		return Pending, "its controller has not seen the last change yet"
	}
	group := object.GroupVersionKind().Group
	switch kind := object.GetKind(); {
	case kind == "Application" && group == argoApplications.Group:
		return argoState(o, revision)
	case strings.HasSuffix(group, ".fluxcd.io"):
		return fluxState(o, revision)
	case group == "apps" && kind == "Deployment":
		return deploymentState(o)
	case group == "apps" && kind == "StatefulSet":
		return statefulSetState(o)
	case group == "apps" && kind == "DaemonSet":
		want := count(o, "status", "desiredNumberScheduled")
		updated, available := count(o, "status", "updatedNumberScheduled"), count(o, "status", "numberAvailable")
		if _, seen := intAt(o, "status", "observedGeneration"); !seen {
			return Pending, "its controller has not seen it yet"
		}
		return when(updated >= want && available >= want), fmt.Sprintf("%d of %d updated, %d available", updated, want, available)
	case group == "" && kind == "Pod":
		return podState(o)
	case group == "batch" && kind == "Job":
		if status, text := condition(o, "Failed"); status == "True" {
			return Failed, text
		}
		status, _ := condition(o, "Complete")
		return when(status == "True"), fmt.Sprintf("%d succeeded, %d failed, %d running", count(o, "status", "succeeded"), count(o, "status", "failed"), count(o, "status", "active"))
	case group == "" && kind == "PersistentVolumeClaim":
		phase := str(o, "status", "phase")
		return when(phase == "Bound"), "phase " + cmp.Or(phase, "unknown")
	}
	for _, name := range []string{"Ready", "Available", "Established", "Healthy"} {
		if status, text := condition(o, name); status != "" {
			return when(status == "True"), name + " is " + status + text
		}
	}
	return Ready, "it exists; this kind does not say whether it is ready"
}

func when(ready bool) State {
	if ready {
		return Ready
	}
	return Pending
}

func deploymentState(o map[string]any) (State, string) {
	want := replicas(o)
	updated, available, all := count(o, "status", "updatedReplicas"), count(o, "status", "availableReplicas"), count(o, "status", "replicas")
	text := fmt.Sprintf("%d of %d updated, %d available", updated, want, available)
	if extra := all - updated; extra > 0 {
		text += fmt.Sprintf(", %d old ones left", extra)
	}
	for _, c := range conditions(o) {
		if str(c, "type") == "Progressing" && str(c, "reason") == "ProgressDeadlineExceeded" {
			return Failed, text + ": " + str(c, "message")
		}
	}
	if _, seen := intAt(o, "status", "observedGeneration"); !seen {
		return Pending, text
	}
	return when(updated >= want && available >= want && all <= updated), text
}

func statefulSetState(o map[string]any) (State, string) {
	want := replicas(o)
	updated, ready := count(o, "status", "updatedReplicas"), count(o, "status", "readyReplicas")
	text := fmt.Sprintf("%d of %d updated, %d ready", updated, want, ready)
	if _, seen := intAt(o, "status", "observedGeneration"); !seen {
		return Pending, text
	}
	// With OnDelete nothing is updated by itself, and with a partition only
	// the pods from it on.
	needed := want - count(o, "spec", "updateStrategy", "rollingUpdate", "partition")
	if str(o, "spec", "updateStrategy", "type") == "OnDelete" {
		needed = 0
	}
	return when(ready >= want && updated >= needed), text
}

func podState(o map[string]any) (State, string) {
	phase := str(o, "status", "phase")
	text := "phase " + cmp.Or(phase, "unknown")
	// What holds a container up says more than the phase.
	for _, list := range []string{"initContainerStatuses", "containerStatuses"} {
		for _, item := range listAt(o, "status", list) {
			status, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if reason := str(status, "state", "waiting", "reason"); reason != "" {
				text += ", " + str(status, "name") + " waits: " + reason
			}
		}
	}
	switch phase {
	case "Succeeded":
		return Ready, text
	case "Failed":
		return Failed, strings.TrimSuffix(text+": "+str(o, "status", "message"), ": ")
	}
	status, _ := condition(o, "Ready")
	return when(status == "True"), text
}

func argoState(o map[string]any, revision string) (State, string) {
	sync, health := str(o, "status", "sync", "status"), str(o, "status", "health", "status")
	phase := str(o, "status", "operationState", "phase")
	at := append(stringsAt(o, "status", "sync", "revisions"), str(o, "status", "sync", "revision"))
	text := fmt.Sprintf("%s and %s at %s", cmp.Or(sync, "Unknown"), cmp.Or(health, "Unknown"), revisions(at))
	if message := str(o, "status", "health", "message"); message != "" {
		text += ": " + message
	}
	if !names(at, revision) {
		return Pending, text
	}
	tried := append(stringsAt(o, "status", "operationState", "syncResult", "revisions"), str(o, "status", "operationState", "syncResult", "revision"))
	if revision != "" && (phase == "Failed" || phase == "Error") && names(tried, revision) {
		return Failed, text + "; the sync of it failed: " + str(o, "status", "operationState", "message")
	}
	_, requested := mapAt(o, "operation")
	return when(sync == "Synced" && health == "Healthy" && phase != "Running" && !requested), text
}

func fluxState(o map[string]any, revision string) (State, string) {
	status, text := condition(o, "Ready")
	applied := cmp.Or(str(o, "status", "lastAppliedRevision"), str(o, "status", "artifact", "revision"))
	text = "Ready is " + cmp.Or(status, "Unknown") + text
	if applied != "" {
		text += ", at " + applied
	}
	if status == "False" && revision != "" && names([]string{str(o, "status", "lastAttemptedRevision")}, revision) {
		return Failed, text
	}
	return when(status == "True" && (revision == "" || names([]string{applied}, revision))), text
}

// names says whether one of list is the commit revision, which may be
// shortened. Flux writes a branch and a hash kind in front of it.
func names(list []string, revision string) bool {
	if revision == "" {
		return true
	}
	for _, at := range list {
		at = at[strings.LastIndexAny(at, ":/")+1:]
		if at != "" && (strings.HasPrefix(at, revision) || strings.HasPrefix(revision, at) && len(at) >= 7) {
			return true
		}
	}
	return false
}

func revisions(list []string) string {
	var short []string
	for _, at := range list {
		if at != "" {
			short = append(short, at[:min(len(at), 10)])
		}
	}
	return cmp.Or(strings.Join(short, " "), "no revision")
}

func conditions(o map[string]any) []map[string]any {
	var out []map[string]any
	for _, item := range listAt(o, "status", "conditions") {
		if c, ok := item.(map[string]any); ok {
			out = append(out, c)
		}
	}
	return out
}

// condition is the status of a condition, empty without one, and its reason
// and message.
func condition(o map[string]any, name string) (status, text string) {
	for _, c := range conditions(o) {
		if str(c, "type") != name {
			continue
		}
		if why := strings.TrimSpace(str(c, "reason") + " " + str(c, "message")); why != "" {
			text = " (" + why + ")"
		}
		return cmp.Or(str(c, "status"), "Unknown"), text
	}
	return "", ""
}

func intAt(object map[string]any, fields ...string) (int64, bool) {
	value, found, err := unstructured.NestedInt64(object, fields...)
	return value, found && err == nil
}

func count(object map[string]any, fields ...string) int64 {
	value, _ := intAt(object, fields...)
	return value
}

func replicas(o map[string]any) int64 {
	if want, ok := intAt(o, "spec", "replicas"); ok {
		return want
	}
	return 1
}
