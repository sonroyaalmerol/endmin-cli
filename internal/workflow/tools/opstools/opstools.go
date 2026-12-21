// Package opstools are read-only tools for operating systems: run a
// read-only command, read Kubernetes state, check an HTTP endpoint or a
// network path, wait for something, and list the targets there are. Each takes a target, this
// machine or an ssh host, and runs through a remote.Executor, so it works
// the same on any target and its output never carries a secret. Any
// workflow can offer them by adding Tools to its list.
package opstools

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools/diff"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools/inspect"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools/query"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools/target"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/opstools/versions"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// Deps are what the tools need.
type Deps struct {
	Exec *remote.Executor
	// SSHConfig is the ssh client configuration ops_targets reads hosts
	// from, such as ~/.ssh/config.
	SSHConfig string
	// Cache is where charts are kept between calls.
	Cache string
	// Systems are targets that are no hosts, such as the API of a cloud, each
	// with what a model has to know to work on it.
	Systems map[string]string
}

// Kit is one session's set of ops tools. They share what they learn: which
// targets the model has been told about and which manuals it has read.
type Kit struct{ *kit }

// New builds the tools of one session.
func New(deps Deps) Kit {
	return Kit{&kit{deps: deps, introduced: map[string]bool{}, consulted: &manuals{read: map[string]bool{}}}}
}

// Again is the kit for another model of the session. What was learned about
// Targets are those the session was introduced to, in no order.
func (k Kit) Targets() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	names := make([]string, 0, len(k.introduced))
	for name := range k.introduced {
		names = append(names, name)
	}
	return names
}

// manuals carries over; which targets a model was introduced to does not.
func (k Kit) Again() Kit {
	return Kit{&kit{deps: k.deps, introduced: map[string]bool{}, consulted: k.consulted}}
}

// Tools are the read-only ops tools, in the order the model sees them.
func (k Kit) Tools() []toolkit.Tool {
	r := k.runner()
	return []toolkit.Tool{k.targets(), k.manual(), k.exec(), k.kubectl(), k.httpCheck(), k.netCheck(), query.Tool(r), diff.Tool(r), inspect.Tool(r), versions.Tool(k.deps.Cache), k.wait()}
}

func (k *kit) runner() target.Runner {
	return target.Runner{Exec: k.deps.Exec, Resolve: k.target, Check: checkCommand}
}

// kit holds what the tools share in a session.
type kit struct {
	deps       Deps
	mu         sync.Mutex
	introduced map[string]bool
	consulted  *manuals
}

// manuals are the manuals read in a session, by target and program.
type manuals struct {
	mu   sync.Mutex
	read map[string]bool
}

// target resolves a target name and returns its profile, with the
// profile's summary as an introduction the first time the session uses it,
// so the model learns the target's shell exactly once.
func (k *kit) target(ctx context.Context, name string) (remote.Target, remote.Profile, string, error) {
	if about, ok := k.deps.Systems[strings.TrimSpace(name)]; ok {
		return remote.Target{}, remote.Profile{}, "", fmt.Errorf("this tool works on hosts. %s", about)
	}
	target, err := remote.ParseTarget(name)
	if err != nil {
		return remote.Target{}, remote.Profile{}, "", err
	}
	profile, err := k.deps.Exec.Profile(ctx, target)
	if err != nil {
		return remote.Target{}, remote.Profile{}, "", err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.introduced[target.String()] {
		return target, profile, "", nil
	}
	k.introduced[target.String()] = true
	return target, profile, "Target " + profile.Summary() + "\n\n", nil
}

// checkCommand accepts a command the model wrote when it only reads and does
// not wait.
func checkCommand(dialect remote.Dialect, command string) error {
	if err := refuseSleep(command); err != nil {
		return err
	}
	return checkReadOnly(dialect, command)
}

// checkReadOnly applies the read-only rules of the target's dialect.
func checkReadOnly(dialect remote.Dialect, command string) error {
	return shell.ReadOnly(shell.Dialect(dialect), command)
}

// format is a command's result as the model reads it: the exit status, then
// the compacted output, then stderr only when there is some.
func format(result remote.Result, maxLines int) string {
	var b base.TextBuffer
	switch {
	case result.TimedOut:
		b.Addf("timed out after %s", result.Duration.Round(time.Second))
	default:
		b.Addf("exit %d in %s", result.Code, result.Duration.Round(10*time.Millisecond))
	}
	stdout := toolkit.Compact(result.Stdout, maxLines)
	stderr := toolkit.Compact(result.Stderr, max(maxLines/4, 20))
	if stdout == "" && stderr == "" {
		b.Add(", no output")
		return b.String()
	}
	if stdout != "" {
		b.Add("\n" + stdout)
	}
	if stderr != "" {
		b.Add("\nstderr:\n" + stderr)
	}
	return b.String()
}

func seconds(value int, fallback time.Duration) time.Duration {
	if value <= 0 {
		return fallback
	}
	return time.Duration(value) * time.Second
}

// targetProperty is the JSON schema of the target parameter.
const targetProperty = `"target":{"type":"string","description":"` + target.TargetDescription + `. Default local."}`
