package opstools

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// KubectlName is the Kubernetes read tool.
const KubectlName = "kubectl_read"

const (
	kubectlSelectorFlag = "--selector"
	kubectlPodResource  = "pod"
	kubectlPodsResource = "pods"
	kubectlNodeResource = "node"
)

var kubectlKinds = map[string]bool{
	kubectlPodsResource: true, kubectlPodResource: true, "po": true,
	"deployments": true, "deployment": true, "deploy": true,
	"statefulsets": true, "statefulset": true, "sts": true,
	"daemonsets": true, "daemonset": true, "ds": true,
	"replicasets": true, "replicaset": true, "rs": true,
	"jobs": true, "job": true, "cronjobs": true, "cronjob": true, "cj": true,
	"services": true, "service": true, "svc": true,
	"replicationcontrollers": true, "replicationcontroller": true, "rc": true,
	"nodes": true, "node": true, "no": true,
	"namespaces": true, "namespace": true, "ns": true,
	"configmaps": true, "configmap": true, "cm": true,
	"secrets": true, "secret": true,
	"ingresses": true, "ingress": true, "ing": true,
	"persistentvolumeclaims": true, "persistentvolumeclaim": true, "pvc": true,
	"persistentvolumes": true, "persistentvolume": true, "pv": true,
	"serviceaccounts": true, "serviceaccount": true, "sa": true,
	"endpoints": true, "endpoint": true, "ep": true,
	"events": true, "event": true, "ev": true,
}

func kubectlPodKind(kind string) bool {
	return kind == kubectlPodResource || kind == kubectlPodsResource || kind == "po"
}

func kubectlNodeKind(kind string) bool {
	return kind == kubectlNodeResource || kind == "nodes" || kind == "no"
}

type kubectlArgs struct {
	Target        string `json:"target"`
	Context       string `json:"context"`
	Namespace     string `json:"namespace"`
	AllNamespaces bool   `json:"all_namespaces"`
	Verb          string `json:"verb"`
	Resource      string `json:"resource"`
	Name          string `json:"name"`
	Selector      string `json:"selector"`
	Output        string `json:"output"`
	Container     string `json:"container"`
	Tail          int    `json:"tail"`
	Since         string `json:"since"`
	Previous      bool   `json:"previous"`
	MaxLines      int    `json:"max_lines"`
}

func (k *kit) kubectl() toolkit.Tool {
	return toolkit.Tool{
		Spec: adapter.ToolSpec{
			Name:          KubectlName,
			ExecutionMode: adapter.ExecutionParallel,
			Label:         "Read Kubernetes state",
			Description: "Read Kubernetes state with kubectl on a target, from structured arguments, so no command quoting is needed. " +
				"JSON output has managedFields and last-applied annotations removed. Secret values cannot be read; describe a Secret to see its keys.",
			Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["verb"],"properties":{` + targetProperty + `,` +
				`"verb":{"type":"string","enum":["get","describe","logs","top","events","rollout-status","rollout-history","api-resources","version","contexts"]},` +
				`"context":{"type":"string","description":"kubeconfig context; default the current one"},` +
				`"namespace":{"type":"string"},"all_namespaces":{"type":"boolean"},` +
				`"resource":{"type":"string","description":"Such as pods, deploy or nodes; for logs, a pod name or kind/name; for top, a pod/name or node/name"},` +
				`"name":{"type":"string","description":"Object name, such as a pod, node or deployment"},"selector":{"type":"string","description":"Label selector such as app=api, for get, describe, logs and top"},` +
				`"output":{"type":"string","enum":["wide","name","json"],"description":"For get; default a table"},` +
				`"container":{"type":"string"},"tail":{"type":"integer","minimum":1,"maximum":5000,"description":"Log lines, default 200"},` +
				`"since":{"type":"string","description":"Log age such as 30m"},"previous":{"type":"boolean","description":"Logs of the previous container"},` +
				`"max_lines":{"type":"integer","minimum":10,"maximum":1000}}}`),
		},
		Run: func(ctx context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			var args kubectlArgs
			if err := toolkit.Decode(params, &args); err != nil {
				return toolkit.Fail("%v", err), nil
			}
			argv, err := kubectlArgv(args)
			if err != nil {
				return toolkit.Fail("%v", err), nil
			}
			target, profile, intro, err := k.target(ctx, args.Target)
			if err != nil {
				return toolkit.Fail("%v", err), nil
			}
			command := profile.Dialect.Command(argv...)
			if err := checkReadOnly(remote.Sh, remote.Sh.Command(argv...)); err != nil {
				return toolkit.Fail("%sNot run: %v", intro, err), nil
			}
			result, err := k.deps.Exec.Run(ctx, target, command, remote.DefaultTimeout)
			if err != nil {
				return toolkit.Fail("%s%v", intro, err), nil
			}
			if args.Output == "json" && result.OK() {
				result.Stdout = stripKubernetesNoise(result.Stdout)
			}
			maxLines := args.MaxLines
			if maxLines == 0 && args.Output == "json" {
				maxLines = 400
			}
			return adapter.ToolResult{Text: intro + format(result, maxLines), IsError: !result.OK()}, nil
		},
	}
}

// kubectlArgv builds the kubectl command line for args.
func kubectlArgv(a kubectlArgs) ([]string, error) {
	argv := []string{"kubectl"}
	if a.Context != "" {
		argv = append(argv, "--context", a.Context)
	}
	scoped := func() {
		switch {
		case a.AllNamespaces:
			argv = append(argv, "--all-namespaces")
		case a.Namespace != "":
			argv = append(argv, "--namespace", a.Namespace)
		}
	}
	need := func(field, value string) error {
		if value == "" {
			return fmt.Errorf("%s needs %s", a.Verb, field)
		}
		return nil
	}
	switch a.Verb {
	case "get", "describe":
		if err := need("resource", a.Resource); err != nil {
			return nil, err
		}
		argv = append(argv, a.Verb, a.Resource)
		if a.Name != "" {
			argv = append(argv, a.Name)
		}
		scoped()
		if a.Selector != "" {
			argv = append(argv, kubectlSelectorFlag, a.Selector)
		}
		if a.Verb == "get" && a.Output != "" {
			argv = append(argv, "--output", a.Output)
		}
	case "logs":
		subject := ""
		switch {
		case a.Name != "":
			subject = a.Name
			if a.Resource != "" && a.Resource != kubectlPodResource && a.Resource != kubectlPodsResource {
				subject = a.Resource + "/" + a.Name
			}
		case a.Selector == "":
			if a.Resource == "" || kubectlKinds[a.Resource] {
				return nil, fmt.Errorf("logs needs name or selector")
			}
			subject = a.Resource
		}
		tail := a.Tail
		if tail == 0 {
			tail = 200
		}
		argv = append(argv, "logs")
		if subject != "" {
			argv = append(argv, subject)
		}
		argv = append(argv, "--tail", strconv.Itoa(tail))
		scoped()
		if a.Container != "" {
			argv = append(argv, "--container", a.Container)
		}
		if a.Since != "" {
			argv = append(argv, "--since", a.Since)
		}
		if subject == "" && a.Selector != "" {
			argv = append(argv, kubectlSelectorFlag, a.Selector)
		}
		if a.Previous {
			argv = append(argv, "--previous")
		}
	case "top":
		resource := a.Resource
		if resource == "" {
			resource = kubectlPodsResource
		}
		subject := ""
		if kind, name, ok := strings.Cut(resource, "/"); ok {
			if !kubectlPodKind(kind) && !kubectlNodeKind(kind) {
				return nil, fmt.Errorf("top supports only pods and nodes, not %s", resource)
			}
			if a.Name == "" && a.Selector == "" && name != "" {
				if kubectlNodeKind(kind) {
					resource, subject = kubectlNodeResource, name
				} else {
					resource, subject = kubectlPodResource, name
				}
			}
		} else if kubectlKinds[resource] {
			if !kubectlPodKind(resource) && !kubectlNodeKind(resource) {
				return nil, fmt.Errorf("top supports only pods and nodes, not %s; pass name or selector for a pod or node", resource)
			}
		} else if a.Name == "" && a.Selector == "" {
			resource, subject = kubectlPodResource, resource
		}
		argv = append(argv, "top", resource)
		if subject != "" {
			argv = append(argv, subject)
		} else if a.Name != "" {
			argv = append(argv, a.Name)
		}
		scoped()
		if a.Name == "" && a.Selector != "" {
			argv = append(argv, kubectlSelectorFlag, a.Selector)
		}
	case "events":
		argv = append(argv, "get", "events", "--sort-by", ".lastTimestamp")
		scoped()
		if a.Name != "" {
			argv = append(argv, "--field-selector", "involvedObject.name="+a.Name)
		}
	case "rollout-status", "rollout-history":
		if err := need("resource", a.Resource); err != nil {
			return nil, err
		}
		if err := need("name", a.Name); err != nil {
			return nil, err
		}
		argv = append(argv, "rollout", strings.TrimPrefix(a.Verb, "rollout-"), a.Resource+"/"+a.Name)
		scoped()
		if a.Verb == "rollout-status" {
			argv = append(argv, "--watch=false")
		}
	case "api-resources", "version":
		argv = append(argv, a.Verb)
	case "contexts":
		argv = append(argv, "config", "get-contexts")
	default:
		return nil, fmt.Errorf("unknown verb %q", a.Verb)
	}
	return argv, nil
}

// stripKubernetesNoise removes the parts of kubectl JSON that are large and
// rarely useful: managedFields and the last-applied annotation.
func stripKubernetesNoise(text string) string {
	var doc any
	if err := json.Unmarshal([]byte(text), &doc); err != nil {
		return text
	}
	var walk func(any)
	walk = func(node any) {
		switch value := node.(type) {
		case map[string]any:
			if metadata, ok := value["metadata"].(map[string]any); ok {
				delete(metadata, "managedFields")
				if annotations, ok := metadata["annotations"].(map[string]any); ok {
					delete(annotations, "kubectl.kubernetes.io/last-applied-configuration")
					if len(annotations) == 0 {
						delete(metadata, "annotations")
					}
				}
			}
			for _, child := range value {
				walk(child)
			}
		case []any:
			for _, child := range value {
				walk(child)
			}
		}
	}
	walk(doc)
	out, err := json.MarshalIndent(doc, "", " ")
	if err != nil {
		return text
	}
	return string(out)
}
