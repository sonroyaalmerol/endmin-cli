package opstools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
)

// PlatformKubernetes is the platform of a cluster, which is reached through a
// host but is none itself.
const PlatformKubernetes remote.Platform = "kubernetes"

// maxSystems keeps a task to what one model can look into, hosts and clusters
// each.
const maxSystems = 20

// Systems are the hosts and clusters a task is about. A tool that takes them
// puts SystemsProperties into its parameters and embeds Systems in its
// arguments.
type Systems struct {
	Targets  []string  `json:"targets"`
	Clusters []Cluster `json:"clusters"`
}

// Cluster names a Kubernetes cluster: a kubeconfig context, the current one
// when empty, on the target where kubectl runs.
type Cluster struct {
	Context string `json:"context"`
	Target  string `json:"target"`
}

// UnmarshalJSON also takes a plain string as the context, which is how models
// tend to name a cluster.
func (c *Cluster) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		return json.Unmarshal(data, &c.Context)
	}
	type plain Cluster
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode((*plain)(c))
}

// SystemsProperties is the JSON schema of Systems' fields.
const SystemsProperties = `"targets":{"type":"array","items":{"type":"string"},"description":"The hosts the task is about: \"local\" for this machine, or ssh hosts, as an alias from ~/.ssh/config or user@host, and \"cloudflare\" for the user's Cloudflare account. Leave it out when the task is only about a cluster."},` +
	`"clusters":{"type":"array","description":"The Kubernetes clusters the task is about, each a kubeconfig context, or an object when kubectl runs on another host.","items":{"type":["object","string"],"additionalProperties":false,"properties":{` +
	`"context":{"type":"string","description":"kubeconfig context; default the current one"},` +
	`"target":{"type":"string","description":"The host kubectl runs on; default local"}}}}`

// Survey is what the harness found out about systems before a model works on
// them.
type Survey struct {
	// Platforms are the platform of each system.
	Platforms []remote.Platform
	// Introduction describes each system to the model.
	Introduction string
}

// Survey probes systems. The kit's tools do not introduce the hosts again.
func (k Kit) Survey(ctx context.Context, systems Systems) (Survey, error) {
	switch {
	case len(systems.Targets)+len(systems.Clusters) == 0:
		return Survey{}, errors.New("name the targets or clusters the task is about")
	case len(systems.Targets) > maxSystems || len(systems.Clusters) > maxSystems:
		return Survey{}, fmt.Errorf("name at most %d targets and %d clusters", maxSystems, maxSystems)
	}
	var survey Survey
	var b base.TextBuffer
	for _, name := range systems.Targets {
		if about, ok := k.deps.Systems[strings.TrimSpace(name)]; ok {
			b.Add(about + "\n")
			continue
		}
		_, profile, introduction, err := k.target(ctx, name)
		if err != nil {
			return Survey{}, err
		}
		survey.Platforms = append(survey.Platforms, profile.Platform())
		b.Add(strings.TrimSuffix(introduction, "\n"))
	}
	for _, cluster := range systems.Clusters {
		introduction, err := k.introduceCluster(ctx, cluster)
		if err != nil {
			return Survey{}, err
		}
		survey.Platforms = append(survey.Platforms, PlatformKubernetes)
		b.Add(introduction)
	}
	survey.Introduction = b.String()
	return survey, nil
}

// managers are what can own the objects of a cluster, and the resource type
// each one brings.
var managers = []struct{ resource, name string }{
	{"applications.argoproj.io", "Argo CD (Application resources)"},
	{"kustomizations.kustomize.toolkit.fluxcd.io", "Flux (Kustomization resources)"},
	{"helmreleases.helm.toolkit.fluxcd.io", "Flux (HelmRelease resources)"},
	{"helmcharts.helm.cattle.io", "the K3s and RKE2 Helm controller (HelmChart resources)"},
	{"subscriptions.operators.coreos.com", "Operator Lifecycle Manager (Subscription resources)"},
}

// introduceCluster finds out which cluster is meant, its version and what
// manages the objects in it, for the model that is to work on it.
func (k Kit) introduceCluster(ctx context.Context, cluster Cluster) (string, error) {
	target, profile, introduction, err := k.target(ctx, cluster.Target)
	if err != nil {
		return "", err
	}
	kubectl := func(args ...string) (remote.Result, error) {
		return k.deps.Exec.Run(ctx, target, profile.Dialect.Command(append([]string{"kubectl"}, args...)...), remote.DefaultTimeout)
	}
	listed, err := kubectl("config", "get-contexts", "--output", "name")
	if err != nil {
		return "", err
	}
	if !listed.OK() {
		return "", fmt.Errorf("kubectl does not work on %s: %s", target, strings.TrimSpace(listed.Stderr))
	}
	contexts := strings.Fields(listed.Stdout)
	name := cluster.Context
	if name == "" {
		current, err := kubectl("config", "current-context")
		if err != nil {
			return "", err
		}
		name = strings.TrimSpace(current.Stdout)
	}
	if !slices.Contains(contexts, name) {
		return "", fmt.Errorf("%s has no kubeconfig context %q; it has: %s", target, name, strings.Join(contexts, ", "))
	}

	version, err := kubectl("--context", name, "version", "--output", "json")
	if err != nil {
		return "", err
	}
	var versions struct {
		Server struct {
			GitVersion string `json:"gitVersion"`
		} `json:"serverVersion"`
	}
	if err := json.Unmarshal([]byte(version.Stdout), &versions); err != nil || versions.Server.GitVersion == "" {
		return "", fmt.Errorf("the cluster of context %q on %s does not answer: %s", name, target, strings.TrimSpace(version.Stderr))
	}
	var b base.TextBuffer
	b.Add(strings.TrimSuffix(introduction, "\n"))
	b.Addf("Cluster %s (kubectl context on %s): Kubernetes %s.", name, target, versions.Server.GitVersion)

	// api-resources exits 1 when one aggregated API is down, with the rest
	// listed.
	resources, err := kubectl("--context", name, "api-resources", "--output", "name")
	if err != nil {
		return "", err
	}
	served := strings.Fields(resources.Stdout)
	var found []string
	for _, manager := range managers {
		if slices.Contains(served, manager.resource) {
			found = append(found, manager.name)
		}
	}
	switch {
	case len(served) == 0:
		b.Add(" Its resource types could not be listed, so what manages it is unknown.")
	case len(found) > 0:
		b.Add(" Installed: " + strings.Join(found, ", ") + ".")
	default:
		b.Add(" No GitOps controller was found.")
	}
	// Names only: a release Secret's data holds the chart's values.
	releases, err := kubectl("--context", name, "get", "secrets", "--all-namespaces", "--selector", "owner=helm,status=deployed", "--output", "name")
	if err != nil {
		return "", err
	}
	switch count := len(strings.Fields(releases.Stdout)); {
	case !releases.OK():
		b.Add(" Helm releases could not be listed.")
	case count > 0:
		b.Addf(" Deployed Helm releases: %d.", count)
	default:
		b.Add(" No Helm releases.")
	}
	b.Add("\n")
	return b.String(), nil
}
