package gitops

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/risk"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/manifests"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// A GitOps controller looks at Git every few minutes. After a push the user
// is asked whether it should look now; the model cannot answer for them.

const (
	optionSync     = "Sync now"
	optionDontSync = "Let it sync by itself"
)

// push is what was pushed.
type push struct {
	commit, branch string
	files          []string
}

// controller is what syncs a repository; a *manifests.Cluster.
type controller interface {
	Sources(ctx context.Context, repo string) ([]manifests.Source, error)
	Sync(ctx context.Context, s manifests.Source) error
}

func (g gitops) connect(kube string) (controller, error) {
	if g.deps.connect != nil {
		return g.deps.connect(kube)
	}
	return manifests.Connect(kube)
}

// afterPush finds what applies a push, offers to sync it now, and says what
// the model is to do next. The push itself worked, so nothing here fails it.
func (g gitops) afterPush(ctx context.Context, dir, kube string, p push, update adapter.Update) string {
	if kube == "" {
		return "To have it applied now, call gitops_sync with the cluster's context; then wait for it with ops_wait, giving the commit as revision."
	}
	if update != nil {
		update("finding what on " + kube + " applies the change")
	}
	cluster, err := g.connect(kube)
	if err != nil {
		return fmt.Sprintf("What applies it could not be read: %v", err)
	}
	owners, err := g.owners(ctx, cluster, dir, p)
	switch {
	case err != nil:
		return fmt.Sprintf("What applies it could not be read: %v", err)
	case len(owners) == 0:
		return fmt.Sprintf("Nothing on %s builds the changed files from branch %s, so nothing there will apply it. If that is not what you meant, find out what should.", kube, p.branch)
	}
	return g.offerSync(ctx, cluster, kube, p.commit, owners)
}

// owners are what builds the pushed files from the pushed branch, each once.
func (g gitops) owners(ctx context.Context, cluster controller, dir string, p push) ([]manifests.Source, error) {
	origin, err := g.run(ctx, dir, gitTimeout, "git", "remote", "get-url", "origin")
	if err != nil {
		return nil, err
	}
	main, err := g.run(ctx, dir, gitTimeout, "git", "rev-parse", "--abbrev-ref", "origin/HEAD")
	if err != nil {
		return nil, err
	}
	sources, err := cluster.Sources(ctx, strings.TrimSpace(origin.Stdout))
	if err != nil {
		return nil, err
	}
	var out []manifests.Source
	seen := map[string]bool{}
	for _, s := range sources {
		if seen[s.Owner] || !s.Follows(p.branch, strings.TrimPrefix(strings.TrimSpace(main.Stdout), "origin/")) {
			continue
		}
		for _, file := range p.files {
			if file != "" && s.Uses(file) {
				seen[s.Owner] = true
				out = append(out, s)
				break
			}
		}
	}
	return out, nil
}

func (g gitops) offerSync(ctx context.Context, cluster controller, kube, commit string, owners []manifests.Source) string {
	var list, waits base.TextBuffer
	for _, s := range owners {
		list.Add("\n- " + s.Owner)
		waits.Addf("\n- context %s, kind %s, namespace %s, name %s, revision %s", kube, s.Kind(), s.OwnerNamespace, s.OwnerName, commit)
	}
	next := "\nFollow each with ops_wait until ready:" + waits.String()
	title := fmt.Sprintf("Sync commit %s on %s now?\n%s\n\nOtherwise the controller applies it when it next looks at Git, usually within minutes, or when someone syncs it where automatic sync is off.",
		commit[:min(len(commit), 10)], kube, list.String())
	if g.deps.Approver == nil || !g.deps.Approver.HasUI() {
		return "Nobody is there to ask for a sync, so the controller applies it when it next looks at Git:" + list.String() + next
	}
	answer, ok := g.deps.Approver.Select(risk.With(ctx, risk.High), title, []string{optionSync, optionDontSync})
	if !ok || answer != optionSync {
		return "The user chose to let it sync by itself, so do not sync it another way:" + list.String() + next
	}
	var out base.TextBuffer
	out.Add("The user agreed to sync it now:")
	for _, s := range owners {
		if err := cluster.Sync(ctx, s); err != nil {
			out.Addf("\n- %s was not asked to sync: %v", s.Owner, err)
		} else {
			out.Add("\n- " + s.Owner + " was asked to sync")
		}
	}
	return out.String() + next
}

func (g gitops) sync() toolkit.Tool {
	return toolkit.Tool{
		Spec: adapter.ToolSpec{
			Name:  SyncName,
			Label: "Sync a GitOps change now",
			Description: "Have the Argo CD Applications and Flux Kustomizations of a cluster that build the last commit of a checkout look at Git and apply it now instead of at their next poll. " +
				"The user is asked first. gitops_publish with a context already offers this after a push, so use it only for a commit that was pushed without one, or when the user asks to sync again.",
			Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["checkout","context"],"properties":{` +
				`"checkout":{"type":"string","description":"The checkout's name"},` +
				`"context":{"type":"string","description":"kubeconfig context of the cluster that syncs the repository"}}}`),
		},
		Run: func(ctx context.Context, params json.RawMessage, update adapter.Update) (adapter.ToolResult, error) {
			var args struct{ Checkout, Context string }
			if err := toolkit.Decode(params, &args); err != nil {
				return toolkit.Fail("%v", err), nil
			}
			if strings.TrimSpace(args.Context) == "" {
				return toolkit.Fail("give the context of the cluster"), nil
			}
			dir, err := g.checkoutDir(args.Checkout)
			if err != nil {
				return toolkit.Fail("%v", err), nil
			}
			var read [3]string
			for i, argv := range [][]string{
				{"git", "rev-parse", "HEAD"},
				{"git", "rev-parse", "--abbrev-ref", "HEAD"},
				{"git", "show", "--format=", "--name-only", "--no-renames", "-z", "HEAD"},
			} {
				result, err := g.run(ctx, dir, gitTimeout, argv...)
				if err != nil {
					return adapter.ToolResult{}, err
				}
				if result.Code != 0 {
					return failed(strings.Join(argv[:2], " "), result), nil
				}
				read[i] = strings.TrimSpace(result.Stdout)
			}
			// A commit that is only here cannot be synced.
			if result, err := g.run(ctx, dir, gitTimeout, "git", "branch", "--remotes", "--contains", "HEAD"); err != nil {
				return adapter.ToolResult{}, err
			} else if strings.TrimSpace(result.Stdout) == "" {
				return toolkit.Fail("the last commit of %s is not pushed; publish it with gitops_publish first", args.Checkout), nil
			}
			text := g.afterPush(ctx, dir, strings.TrimSpace(args.Context), push{commit: read[0], branch: read[1], files: strings.Split(read[2], "\x00")}, update)
			return toolkit.Text(text), ctx.Err()
		},
	}
}
