// Package gitops lets a workflow change systems whose desired state lives in
// Git, such as Kubernetes clusters run by Argo CD or Flux: it checks a
// repository out into a directory the harness owns, reads and edits it with
// the same file tools the coding workflow uses, evaluates it to check that it
// still builds, and commits and pushes it only after the user has seen the
// diff and agreed. Nothing reaches the remote any other way, and the user's
// own clones are never touched.
//
// Manifests are evaluated with package manifests, in this process, so the
// machine needs no kubectl, kustomize or helm.
package gitops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/risk"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/manifests"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
	"sigs.k8s.io/yaml"
)

// Tool names.
const (
	CheckoutName = "gitops_checkout"
	GitName      = "gitops_git"
	EvaluateName = "gitops_evaluate"
	PublishName  = "gitops_publish"
	SyncName     = "gitops_sync"
)

const (
	gitTimeout   = 5 * time.Minute
	shownLines   = 2000 // the question scrolls
	shownObjects = 60
	outputCap    = 4 << 20

	optionPush     = "Commit and push"
	optionDontPush = "Don't push"
)

// fileTools are the coding workflow's file tools a checkout is worked with,
// and the names they go by here, so they cannot be taken for an agent's own.
var fileTools = []struct{ from, to string }{
	{llm.ReadFileToolName, "gitops_read"},
	{llm.ListToolName, "gitops_ls"},
	{llm.GlobFilesToolName, "gitops_find"},
	{llm.GrepSearchToolName, "gitops_grep"},
	{llm.EditFileToolName, "gitops_edit"},
	{llm.WriteToolName, "gitops_write"},
}

// Deps are what the tools need.
type Deps struct {
	// Root is the directory checkouts are kept in, one per repository. It is
	// kept between sessions, so a second task fetches instead of cloning.
	Root string
	// Approver is asked before anything is pushed; without someone to ask,
	// nothing is.
	Approver remote.Approver
	// connect reaches what syncs a repository on a kubeconfig context; nil
	// connects to the cluster.
	connect func(kubeContext string) (controller, error)
	// Env is the environment git runs with; nil inherits
	// this process's.
	Env []string
}

// Tools are every gitops tool.
func Tools(deps Deps) []toolkit.Tool {
	g := gitops{deps: deps}
	tools := []toolkit.Tool{g.checkout()}
	tools = append(tools, g.files()...)
	return append(tools, g.git(), g.evaluate(), g.publish(), g.sync())
}

// Names are the names of Tools, in order.
func Names() []string { return toolkit.Names(Tools(Deps{})) }

type gitops struct{ deps Deps }

// root makes sure the checkout directory is there and returns it resolved.
func (g gitops) root() (string, error) {
	if strings.TrimSpace(g.deps.Root) == "" {
		return "", errors.New("gitops: no directory is set for checkouts")
	}
	if err := os.MkdirAll(g.deps.Root, 0o700); err != nil {
		return "", fmt.Errorf("gitops: create %s: %w", g.deps.Root, err)
	}
	return filepath.EvalSymlinks(g.deps.Root)
}

// run runs a program in dir and returns its result; a failure to start is an
// error, a failing exit code is not.
func (g gitops) run(ctx context.Context, dir string, timeout time.Duration, argv ...string) (base.RunResult, error) {
	env := g.deps.Env
	if env == nil {
		env = os.Environ()
	}
	// Never wait on a password prompt nobody sees.
	env = append(env, "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=/bin/false")
	return base.RunCommand(ctx, dir, argv, env, timeout, outputCap)
}

func failed(what string, result base.RunResult) adapter.ToolResult {
	text := strings.TrimSpace(result.Stderr + "\n" + result.Stdout)
	if result.TimedOut {
		text = "timed out. " + text
	}
	return toolkit.Fail("%s failed (exit %d): %s", what, result.Code, llm.ClipToolText(text))
}

// checkoutDir is the directory of the checkout named name, which must exist.
func (g gitops) checkoutDir(name string) (string, error) {
	root, err := g.root()
	if err != nil {
		return "", err
	}
	if !nameRe.MatchString(name) {
		return "", fmt.Errorf("checkout %q is not one gitops_checkout made; give its name, such as k8s-apps", name)
	}
	dir := filepath.Join(root, name)
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		return "", fmt.Errorf("there is no checkout named %q; make it with gitops_checkout", name)
	}
	return dir, nil
}

var (
	nameRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	nameClean = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
)

// repoName is the checkout name for a repository URL.
func repoName(url string) string {
	name := strings.TrimSuffix(strings.TrimRight(url, `/\`), ".git")
	if i := strings.LastIndexAny(name, `/:\`); i >= 0 {
		name = name[i+1:]
	}
	name = strings.Trim(nameClean.ReplaceAllString(name, "-"), "-.")
	if name == "" {
		return "repo"
	}
	return name
}

func (g gitops) checkout() toolkit.Tool {
	return toolkit.Tool{
		Spec: adapter.ToolSpec{
			Name:  CheckoutName,
			Label: "Check out a GitOps repository",
			Description: "Check out the Git repository that holds a system's desired state, such as the repo Argo CD or Flux syncs from, into a directory the harness owns. " +
				"repo is its URL, or the path of a clone already on this machine, whose origin is then cloned; the user's own clone is never changed. " +
				"A checkout made before is fetched, not cloned again, and keeps its local changes. Returns the checkout's name: the gitops file tools take paths that start with it.",
			Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["repo"],"properties":{` +
				`"repo":{"type":"string","description":"Repository URL, or the path of a local clone"},` +
				`"ref":{"type":"string","description":"Branch to check out; default the repository's default branch"}}}`),
		},
		Run: func(ctx context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			var args struct{ Repo, Ref string }
			if err := toolkit.Decode(params, &args); err != nil {
				return toolkit.Fail("%v", err), nil
			}
			root, err := g.root()
			if err != nil {
				return toolkit.Fail("%v", err), nil
			}
			url, err := g.originOf(ctx, strings.TrimSpace(args.Repo))
			if err != nil {
				return toolkit.Fail("%v", err), nil
			}
			ref := strings.TrimSpace(args.Ref)
			if strings.HasPrefix(ref, "-") {
				return toolkit.Fail("ref must name a branch"), nil
			}
			name := repoName(url)
			dir := filepath.Join(root, name)
			if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
				if result, err := g.run(ctx, dir, gitTimeout, "git", "fetch", "--prune", "origin"); err != nil {
					return adapter.ToolResult{}, err
				} else if result.Code != 0 {
					return failed("git fetch", result), nil
				}
				if ref != "" {
					if result, err := g.run(ctx, dir, gitTimeout, "git", "checkout", ref); err != nil {
						return adapter.ToolResult{}, err
					} else if result.Code != 0 {
						return failed("git checkout", result), nil
					}
				}
			} else {
				argv := []string{"git", "clone"}
				if ref != "" {
					argv = append(argv, "--branch", ref)
				}
				argv = append(argv, "--", url, dir)
				result, err := g.run(ctx, root, gitTimeout, argv...)
				if err != nil {
					return adapter.ToolResult{}, err
				}
				if result.Code != 0 {
					return failed("git clone", result), nil
				}
			}
			status, err := g.run(ctx, dir, gitTimeout, "git", "status", "--short", "--branch")
			if err != nil {
				return adapter.ToolResult{}, err
			}
			return toolkit.Text(fmt.Sprintf("Checkout %s of %s is ready; paths for the gitops file tools start with %s/.\n%s",
				name, url, name, llm.ClipToolText(strings.TrimSpace(status.Stdout)))), nil
		},
	}
}

// originOf is the URL to clone for repo: repo itself, or the origin of the
// local clone it names, so that a push goes where the user's own would.
func (g gitops) originOf(ctx context.Context, repo string) (string, error) {
	if repo == "" || strings.HasPrefix(repo, "-") {
		return "", errors.New("repo must be a repository URL or the path of a local clone")
	}
	path := repo
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(home, rest)
		}
	}
	if !filepath.IsAbs(path) {
		return repo, nil
	}
	if _, err := os.Stat(filepath.Join(path, ".git")); err != nil {
		return path, nil // a bare repository, cloned as it is
	}
	result, err := g.run(ctx, path, gitTimeout, "git", "remote", "get-url", "origin")
	if err != nil {
		return "", err
	}
	url := strings.TrimSpace(result.Stdout)
	if result.Code != 0 || url == "" {
		return "", fmt.Errorf("the clone at %s has no origin to check out from", repo)
	}
	return url, nil
}

// files are the coding workflow's file tools, over the checkout directory.
func (g gitops) files() []toolkit.Tool {
	specs, err := llm.WorkspaceTools(os.TempDir())
	if err != nil {
		return nil
	}
	out := make([]toolkit.Tool, 0, len(fileTools))
	for _, names := range fileTools {
		for _, tool := range specs {
			if tool.Name != names.from {
				continue
			}
			from := names.from
			mode := ""
			if tool.Parallel {
				mode = adapter.ExecutionParallel
			}
			out = append(out, toolkit.Tool{
				Spec: adapter.ToolSpec{
					Name:          names.to,
					Label:         "GitOps " + strings.ReplaceAll(from, "_", " "),
					Description:   tool.Description + " Works in the GitOps checkouts: paths start with a checkout's name. Changes stay local until gitops_publish.",
					Parameters:    tool.Parameters,
					ExecutionMode: mode,
				},
				Run: func(ctx context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
					root, err := g.root()
					if err != nil {
						return toolkit.Fail("%v", err), nil
					}
					tools, err := llm.WorkspaceTools(root)
					if err != nil {
						return toolkit.Fail("%v", err), nil
					}
					for _, tool := range tools {
						if tool.Name == from {
							return result(tool.Run(ctx, params))
						}
					}
					return toolkit.Fail("gitops: %s is not available", from), nil
				},
			})
		}
	}
	return out
}

func result(text string, err error) (adapter.ToolResult, error) {
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return adapter.ToolResult{}, err
		}
		return toolkit.Fail("%v", err), nil
	}
	return toolkit.Text(text), nil
}

// git is the coding workflow's git_inspect, for one checkout.
func (g gitops) git() toolkit.Tool {
	specs, err := llm.WorkspaceTools(os.TempDir())
	if err != nil {
		specs = nil
	}
	description, properties := "Inspect a checkout with git, read-only.", `{}`
	for _, tool := range specs {
		if tool.Name != llm.GitInspectToolName {
			continue
		}
		description = tool.Description
		var schema struct {
			Properties json.RawMessage `json:"properties"`
		}
		if json.Unmarshal(tool.Parameters, &schema) == nil && len(schema.Properties) > 2 {
			properties = string(schema.Properties)
		}
	}
	parameters := `{"type":"object","additionalProperties":false,"required":["checkout","action"],"properties":{"checkout":{"type":"string","description":"The checkout's name"},` +
		strings.TrimPrefix(properties, "{") + "}"
	return toolkit.Tool{
		Spec: adapter.ToolSpec{
			Name:          GitName,
			ExecutionMode: adapter.ExecutionParallel,
			Label:         "Inspect a GitOps checkout",
			Description:   description + " checkout names the checkout; paths are relative to it.",
			Parameters:    json.RawMessage(parameters),
		},
		Run: func(ctx context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			var args map[string]json.RawMessage
			if err := json.Unmarshal(params, &args); err != nil {
				return toolkit.Fail("invalid arguments: %v", err), nil
			}
			var name string
			if err := json.Unmarshal(args["checkout"], &name); err != nil {
				return toolkit.Fail("invalid arguments: checkout must name a checkout"), nil
			}
			dir, err := g.checkoutDir(name)
			if err != nil {
				return toolkit.Fail("%v", err), nil
			}
			delete(args, "checkout")
			rest, err := json.Marshal(args)
			if err != nil {
				return adapter.ToolResult{}, err
			}
			tools, err := llm.WorkspaceTools(dir)
			if err != nil {
				return toolkit.Fail("%v", err), nil
			}
			for _, tool := range tools {
				if tool.Name == llm.GitInspectToolName {
					return result(tool.Run(ctx, rest))
				}
			}
			return toolkit.Fail("gitops: git_inspect is not available"), nil
		},
	}
}

func (g gitops) evaluate() toolkit.Tool {
	return toolkit.Tool{
		Spec: adapter.ToolSpec{
			Name:  EvaluateName,
			Label: "Evaluate GitOps manifests",
			Description: "Evaluate part of a checkout the way the GitOps controller and the cluster will, without changing anything. " +
				"With context, the Argo CD Applications and Flux Kustomizations of that cluster say how path is built: kustomize, a Helm chart from the " +
				"repository or from a Helm or OCI repository with its values files, or plain manifests, and into which namespace; every one that builds " +
				"path is evaluated. Without, or when none does, the files decide: a kustomization, a chart, a values file with the chart above it, or manifests. " +
				"Reports YAML errors, objects defined twice, unknown or mistyped fields of built-in kinds, and, with context, a server-side dry run of every " +
				"object that checks custom resources, admission and PodSecurity, and says what each would create or change, by field path. " +
				"show prints one built object's YAML by its kind/namespace/name.",
			Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["path"],"properties":{` +
				`"path":{"type":"string","description":"A directory, manifest or values file, starting with the checkout's name"},` +
				`"context":{"type":"string","description":"kubeconfig context of the cluster that syncs the repository; omit to check offline only"},` +
				`"build":{"type":"string","enum":["auto","kustomize","helm","files"],"description":"Force a way to build; auto, the default, finds it as above"},` +
				`"values":{"type":"array","items":{"type":"string"},"description":"More Helm values files, starting with the checkout's name"},` +
				`"release":{"type":"string","description":"Helm release name, when no controller says"},` +
				`"namespace":{"type":"string","description":"Namespace for objects without one, when no controller says"},` +
				`"show":{"type":"string","description":"kind/namespace/name of a built object to print"}}}`),
		},
		Run: func(ctx context.Context, params json.RawMessage, update adapter.Update) (adapter.ToolResult, error) {
			var args struct {
				Path, Build, Release, Namespace, Context, Show string
				Values                                         []string
			}
			if err := toolkit.Decode(params, &args); err != nil {
				return toolkit.Fail("%v", err), nil
			}
			name, rel, _ := strings.Cut(filepath.ToSlash(filepath.Clean(args.Path)), "/")
			dir, err := g.checkoutDir(name)
			if err != nil {
				return toolkit.Fail("%v", err), nil
			}
			if rel == "" {
				rel = "."
			}
			if args.Build == "auto" {
				args.Build = ""
			}
			values := make([]string, len(args.Values))
			for i, v := range args.Values {
				inName, inRel, _ := strings.Cut(filepath.ToSlash(filepath.Clean(v)), "/")
				if inName != name {
					return toolkit.Fail("values file %q is not in the checkout %s", v, name), nil
				}
				values[i] = inRel
			}
			req := manifests.Request{Root: dir, Path: rel, Build: args.Build, ValueFiles: values, Release: args.Release, Namespace: args.Namespace, ChartCache: g.chartCache()}
			var out base.TextBuffer
			var cluster *manifests.Cluster
			sources := []*manifests.Source{nil}
			if kube := strings.TrimSpace(args.Context); kube != "" {
				if update != nil {
					update("finding how " + args.Path + " is synced on " + kube)
				}
				if cluster, err = manifests.Connect(kube); err != nil {
					return toolkit.Fail("%v", err), nil
				}
				found, err := g.sourcesOf(ctx, cluster, dir, rel)
				switch {
				case ctx.Err() != nil:
					return adapter.ToolResult{}, ctx.Err()
				case err != nil:
					out.Addf("Could not read how the cluster syncs this repository (%v); evaluated as the files say.\n", err)
				case len(found) == 0:
					out.Add("No Argo CD Application or Flux Kustomization of this cluster builds this path; evaluated as the files say.\n")
				case len(found) > maxSources:
					out.Addf("%d controller sources build this path; evaluated the first %d. Name a narrower path for the rest.\n", len(found), maxSources)
					sources = found[:maxSources]
				default:
					sources = found
				}
			}
			bad := false
			for _, source := range sources {
				req.Source = source
				problems, err := g.evaluateOne(ctx, &out, cluster, req, args.Show, update)
				if err != nil {
					return adapter.ToolResult{}, err
				}
				bad = bad || problems
			}
			text := llm.ClipToolText(strings.TrimRight(out.String(), "\n"))
			if bad {
				return toolkit.Fail("%s", text), nil
			}
			return toolkit.Text(text), nil
		},
	}
}

// maxSources bounds how many controller sources one evaluation builds.
const maxSources = 5

// sourcesOf are the controller sources that build rel in the checkout dir.
func (g gitops) sourcesOf(ctx context.Context, cluster *manifests.Cluster, dir, rel string) ([]*manifests.Source, error) {
	origin, err := g.run(ctx, dir, gitTimeout, "git", "remote", "get-url", "origin")
	if err != nil {
		return nil, err
	}
	all, err := cluster.Sources(ctx, strings.TrimSpace(origin.Stdout))
	if err != nil {
		return nil, err
	}
	// A values file belongs to the sources that name it, not to every one
	// whose directory holds it.
	var out []*manifests.Source
	for i := range all {
		if slices.Contains(all[i].ValueFiles, rel) {
			out = append(out, &all[i])
		}
	}
	if len(out) > 0 {
		return out, nil
	}
	for i := range all {
		s := &all[i]
		if rel == "." || s.Uses(rel) || s.Dir != "" && strings.HasPrefix(s.Dir, rel+"/") {
			out = append(out, s)
		}
	}
	return out, nil
}

func (g gitops) chartCache() string {
	root, err := g.root()
	if err != nil {
		return filepath.Join(os.TempDir(), "endmin-charts")
	}
	return filepath.Join(root, ".charts")
}

// evaluateOne builds and checks one way of building, and dry-runs it when
// there is a cluster. It reports whether anything was wrong.
func (g gitops) evaluateOne(ctx context.Context, out *base.TextBuffer, cluster *manifests.Cluster, req manifests.Request, show string, update adapter.Update) (bool, error) {
	res, err := manifests.Evaluate(ctx, req)
	if err != nil {
		what := res.How
		if what == "" {
			what = req.Path
		}
		out.Addf("Could not build %s: %v\n", what, err)
		return true, nil
	}
	out.Addf("Built %d objects: %s.\n", len(res.Objects), res.How)
	for i, o := range res.Objects {
		if i == shownObjects {
			out.Addf("… %d more\n", len(res.Objects)-i)
			break
		}
		out.Add("- " + o.ID() + "\n")
	}
	if len(res.Problems) == 0 {
		out.Add("No problems found offline.\n")
	} else {
		out.Addf("%d problems:\n", len(res.Problems))
		for _, p := range res.Problems {
			out.Add("- " + p.String() + "\n")
		}
	}
	bad := len(res.Problems) > 0
	if cluster != nil && len(res.Objects) > 0 {
		if update != nil {
			update("dry-running " + res.How)
		}
		outcomes, err := cluster.DryRun(ctx, res.Namespace, res.Objects)
		if ctx.Err() != nil {
			return bad, ctx.Err()
		}
		if err != nil {
			out.Addf("The dry run failed: %v\n", err)
		}
		bad = writeOutcomes(out, outcomes) || bad
	}
	if show != "" {
		writeObject(out, res.Objects, show)
	}
	return bad, nil
}

// writeOutcomes reports a dry run and whether the cluster refused
// anything.
func writeOutcomes(out *base.TextBuffer, outcomes []manifests.Outcome) bool {
	counts := map[string]int{}
	for _, o := range outcomes {
		counts[o.Action]++
	}
	out.Addf("Dry run: %d create, %d change, %d unchanged, %d refused.\n", counts["create"], counts["change"], counts["unchanged"], counts["refused"])
	for _, o := range outcomes {
		switch o.Action {
		case "create":
			if o.Hook {
				out.Add("- create " + o.ID + " (a hook: created while syncing, not left running)\n")
			} else {
				out.Add("- create " + o.ID + "\n")
			}
		case "change":
			out.Add("- change " + o.ID + ": " + strings.Join(o.Paths, ", ") + "\n")
		case "refused":
			out.Add("- refused " + o.ID + ": " + o.Reason + "\n")
		}
		if len(o.Unset) > 0 {
			out.Addf("  %s: fields the manifest does not set would also differ, server defaults or fields taken out of the manifest: %s\n", o.ID, strings.Join(o.Unset, ", "))
		}
		for _, warning := range o.Warnings {
			out.Add("  warning for " + o.ID + ": " + warning + "\n")
		}
	}
	return counts["refused"] > 0
}

func writeObject(out *base.TextBuffer, objects []manifests.Object, id string) {
	for _, o := range objects {
		if o.ID() != id {
			continue
		}
		data, err := yaml.Marshal(o.Object)
		if err != nil {
			out.Addf("%s: %v\n", id, err)
			return
		}
		out.Addf("%s:\n%s", id, data)
		return
	}
	out.Addf("No object %s was built.\n", id)
}

func head(lines []string) string {
	if len(lines) <= shownLines {
		return strings.Join(lines, "\n")
	}
	return strings.Join(lines[:shownLines], "\n") + fmt.Sprintf("\n… %d more lines", len(lines)-shownLines)
}

func (g gitops) publish() toolkit.Tool {
	return toolkit.Tool{
		Spec: adapter.ToolSpec{
			Name:  PublishName,
			Label: "Commit and push a GitOps change",
			Description: "Commit every change in a checkout and push it, which is what makes the GitOps controller apply it. The user sees the diff first and decides; " +
				"if they decline, nothing is committed or pushed and you must not try another way. Evaluate the change with gitops_evaluate, with a context to dry-run it, before you publish it. " +
				"With context, the Argo CD Applications and Flux Kustomizations of that cluster that use the changed files are found after the push, and the user is asked whether to sync them at once.",
			Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["checkout","message"],"properties":{` +
				`"checkout":{"type":"string","description":"The checkout's name"},` +
				`"message":{"type":"string","description":"The commit message: what changes and why"},` +
				`"branch":{"type":"string","description":"Branch to push to; default the checked-out branch. A new branch name pushes for review instead of applying"},` +
				`"context":{"type":"string","description":"kubeconfig context of the cluster that syncs the repository; always give it when you know it"}}}`),
		},
		Run: func(ctx context.Context, params json.RawMessage, update adapter.Update) (adapter.ToolResult, error) {
			var args struct{ Checkout, Message, Branch, Context string }
			if err := toolkit.Decode(params, &args); err != nil {
				return toolkit.Fail("%v", err), nil
			}
			if strings.TrimSpace(args.Message) == "" {
				return toolkit.Fail("give a commit message"), nil
			}
			if g.deps.Approver == nil || !g.deps.Approver.HasUI() {
				return toolkit.Fail("nobody is there to approve a push; put the change under Next instead"), nil
			}
			dir, err := g.checkoutDir(args.Checkout)
			if err != nil {
				return toolkit.Fail("%v", err), nil
			}
			result, pushed, err := g.push(ctx, dir, args.Message, strings.TrimSpace(args.Branch))
			if err != nil || pushed.commit == "" {
				return result, err
			}
			result.Text += "\n" + g.afterPush(ctx, dir, strings.TrimSpace(args.Context), pushed, update)
			return result, ctx.Err()
		},
	}
}

// push commits and pushes what the user agreed to; the push is empty when
// nothing was pushed.
func (g gitops) push(ctx context.Context, dir, message, branch string) (adapter.ToolResult, push, error) {
	step := func(what string, argv ...string) (string, *adapter.ToolResult, error) {
		out, err := g.run(ctx, dir, gitTimeout, argv...)
		if err != nil {
			return "", nil, err
		}
		if out.Code != 0 {
			fail := failed(what, out)
			return "", &fail, nil
		}
		return strings.TrimSpace(out.Stdout), nil, nil
	}
	if branch == "" {
		current, fail, err := step("git rev-parse", "git", "rev-parse", "--abbrev-ref", "HEAD")
		if fail != nil || err != nil {
			return deref(fail), push{}, err
		}
		branch = current
	}
	if _, fail, err := step("check the branch name", "git", "check-ref-format", "--branch", branch); fail != nil || err != nil {
		return deref(fail), push{}, err
	}
	if _, fail, err := step("git add", "git", "add", "--all"); fail != nil || err != nil {
		return deref(fail), push{}, err
	}
	stat, fail, err := step("git diff", "git", "diff", "--cached", "--stat")
	if fail != nil || err != nil {
		return deref(fail), push{}, err
	}
	if stat == "" {
		return toolkit.Fail("the checkout has no changes to publish"), push{}, nil
	}
	files, fail, err := step("git diff", "git", "diff", "--cached", "--name-only", "--no-renames", "-z")
	if fail != nil || err != nil {
		return deref(fail), push{}, err
	}
	diff, fail, err := step("git diff", "git", "diff", "--cached")
	if fail != nil || err != nil {
		return deref(fail), push{}, err
	}
	origin, fail, err := step("git remote", "git", "remote", "get-url", "origin")
	if err != nil {
		return adapter.ToolResult{}, push{}, err
	}
	if fail != nil {
		origin = "origin"
	}
	title := fmt.Sprintf("Commit and push this change to %s on %s?\n\n%s\n\n%s\n\n%s",
		branch, origin, message, stat, head(strings.Split(diff, "\n")))
	gone, fail, err := step("git diff", "git", "diff", "--cached", "--name-only", "--no-renames", "--diff-filter=D")
	if fail != nil || err != nil {
		return deref(fail), push{}, err
	}
	level := risk.High
	if strings.TrimSpace(gone) != "" {
		// What a controller no longer finds in Git, it may delete.
		level = risk.Extreme
	}
	answer, ok := g.deps.Approver.Select(risk.With(ctx, level), title, []string{optionPush, optionDontPush})
	if !ok || answer != optionPush {
		if ctx.Err() != nil {
			return adapter.ToolResult{}, push{}, ctx.Err()
		}
		return toolkit.Fail("the user did not approve the push; nothing was committed or pushed. Report the change under Next and do not try another way"), push{}, nil
	}
	if _, fail, err := step("git commit", "git", "commit", "--message", message); fail != nil || err != nil {
		return deref(fail), push{}, err
	}
	commit, fail, err := step("git rev-parse", "git", "rev-parse", "HEAD")
	if err != nil {
		return adapter.ToolResult{}, push{}, err
	}
	if fail != nil {
		commit = "HEAD"
	}
	if _, fail, err := step("git push", "git", "push", "origin", "HEAD:refs/heads/"+branch); fail != nil || err != nil {
		if fail != nil {
			fail.Text += fmt.Sprintf("\nThe commit %s stays in the checkout, not pushed.", commit)
		}
		return deref(fail), push{}, err
	}
	return toolkit.Text(fmt.Sprintf("Pushed %s to %s on %s:\n%s", commit, branch, origin, stat)), push{commit: commit, branch: branch, files: strings.Split(files, "\x00")}, nil
}

func deref(result *adapter.ToolResult) adapter.ToolResult {
	if result == nil {
		return adapter.ToolResult{}
	}
	return *result
}
