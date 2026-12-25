package opstools

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// TargetsName is the target list tool.
const TargetsName = "ops_targets"

var targetsDescription = prompt.New("tools/opstools/targets/description", "List the ssh hosts in the ssh config and the Kubernetes contexts on this machine. "+
	"With probe, connect to those targets and report each one's OS, shell dialect, sudo and installed tools.")

var targetsSpec = adapter.Register(adapter.ToolSpec{
	Name:          TargetsName,
	ExecutionMode: adapter.ExecutionParallel,
	Label:         "List targets",
	Description:   targetsDescription.Text(),
	Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{` +
		`"probe":{"type":"array","items":{"type":"string"},"maxItems":20,"description":"Targets to profile, such as [\"web-1\",\"local\"]"}}}`),
})

func (k *kit) targets() toolkit.Tool {
	return toolkit.Tool{
		Spec: targetsSpec,
		Run: func(ctx context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			var args struct {
				Probe []string `json:"probe"`
			}
			if err := toolkit.Decode(params, &args); err != nil {
				return toolkit.Fail("%v", err), nil
			}
			var b base.TextBuffer
			hosts := sshHosts(k.deps.SSHConfig)
			if len(hosts) == 0 {
				b.Add("ssh hosts: none in the ssh config; user@host still works")
			} else {
				b.Add("ssh hosts: " + strings.Join(hosts, " "))
			}
			if contexts := k.kubeContexts(ctx); contexts != "" {
				b.Add("\nkubectl contexts (* current): " + contexts)
			}
			for _, name := range args.Probe {
				target, err := remote.ParseTarget(name)
				if err != nil {
					b.Add("\n" + name + ": " + err.Error())
					continue
				}
				profile, err := k.deps.Exec.Profile(ctx, target)
				if err != nil {
					b.Add("\n" + name + ": " + err.Error())
					continue
				}
				k.mu.Lock()
				k.introduced[target.String()] = true
				k.mu.Unlock()
				b.Add("\n" + profile.Summary())
			}
			return toolkit.Text(b.String()), nil
		},
	}
}

// sshHosts are the concrete Host names in an ssh client config; patterns
// with wildcards or negation are not targets.
func sshHosts(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var hosts []string
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || !strings.EqualFold(fields[0], "host") {
			continue
		}
		for _, name := range fields[1:] {
			if !strings.ContainsAny(name, "*?!") && !slices.Contains(hosts, name) {
				hosts = append(hosts, name)
			}
		}
	}
	return hosts
}

// kubeContexts lists this machine's kubectl contexts, the current one
// marked, or nothing when kubectl is not there.
func (k *kit) kubeContexts(ctx context.Context) string {
	local := remote.Target{}
	profile, err := k.deps.Exec.Profile(ctx, local)
	if err != nil || !slices.Contains(profile.Tools, "kubectl") {
		return ""
	}
	result, err := k.deps.Exec.Run(ctx, local, "kubectl config get-contexts --no-headers", remote.DefaultTimeout)
	if err != nil || !result.OK() {
		return ""
	}
	var names []string
	for line := range strings.SplitSeq(result.Stdout, "\n") {
		fields := strings.Fields(line)
		switch {
		case len(fields) == 0:
		case fields[0] == "*" && len(fields) > 1:
			names = append(names, "*"+fields[1])
		default:
			names = append(names, fields[0])
		}
	}
	return strings.Join(names, " ")
}
