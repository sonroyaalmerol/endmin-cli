package gitops

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

type approver struct {
	answer string
	asked  []string
}

func (a *approver) HasUI() bool { return true }
func (a *approver) Select(_ context.Context, title string, _ []string) (string, bool) {
	a.asked = append(a.asked, title)
	return a.answer, true
}

func mainCommit(t *testing.T, dir string) *object.Commit {
	t.Helper()
	repo := testkit.GitOpen(t, dir)
	ref, err := repo.Reference(plumbing.Main, true)
	if err != nil {
		t.Fatal(err)
	}
	commit, err := repo.CommitObject(ref.Hash())
	if err != nil {
		t.Fatal(err)
	}
	return commit
}

const deployment = "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: comet\n  namespace: comet\nspec:\n  replicas: 1\n  selector:\n    matchLabels: {app: comet}\n  template:\n    metadata:\n      labels: {app: comet}\n    spec:\n      containers:\n        - name: comet\n          image: comet:1\n"

// remoteRepo is a bare repository with a kustomization, and the user's own
// clone of it.
func remoteRepo(t *testing.T) (bare, clone string) {
	t.Helper()
	dir := t.TempDir()
	bare = filepath.Join(dir, "k8s-apps.git")
	if _, err := gogit.PlainInitWithOptions(bare, &gogit.PlainInitOptions{Bare: true, InitOptions: gogit.InitOptions{DefaultBranch: plumbing.Main}}); err != nil {
		t.Fatal(err)
	}
	clone = filepath.Join(dir, "mine")
	testkit.GitInitBranch(t, clone, plumbing.Main.Short(), bare)
	for name, text := range map[string]string{"apps/comet/deployment.yaml": deployment, "apps/comet/kustomization.yaml": "resources: [deployment.yaml]\n"} {
		path := filepath.Join(clone, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	testkit.GitCommitAll(t, clone, "add comet")
	if err := testkit.GitOpen(t, clone).Push(&gogit.PushOptions{}); err != nil {
		t.Fatal(err)
	}
	return bare, clone
}

func call(t *testing.T, tools map[string]func(context.Context, json.RawMessage, adapter.Update) (adapter.ToolResult, error), name string, args map[string]any) adapter.ToolResult {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	result, err := tools[name](t.Context(), raw, nil)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return result
}

func TestATechnicianChangesARepositoryOnlyThroughAnApprovedPush(t *testing.T) {
	bare, clone := remoteRepo(t)
	ask := &approver{answer: optionDontPush}
	env := append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	tools := map[string]func(context.Context, json.RawMessage, adapter.Update) (adapter.ToolResult, error){}
	for _, tool := range Tools(Deps{Root: filepath.Join(t.TempDir(), "checkouts"), Approver: ask, Env: env}) {
		tools[tool.Spec.Name] = tool.Run
	}

	out := call(t, tools, CheckoutName, map[string]any{"repo": clone})
	if out.IsError || !strings.Contains(out.Text, "Checkout k8s-apps of "+bare) {
		t.Fatalf("checkout = %+v", out)
	}
	if out := call(t, tools, "gitops_grep", map[string]any{"pattern": "replicas", "path": "k8s-apps"}); out.IsError || !strings.Contains(out.Text, "deployment.yaml") {
		t.Fatalf("grep = %+v", out)
	}
	path := "k8s-apps/apps/comet/deployment.yaml"
	if out := call(t, tools, "gitops_edit", map[string]any{"path": path, "old": "replicas: 1", "new": "replica: 2"}); out.IsError {
		t.Fatalf("edit = %+v", out)
	}
	if out := call(t, tools, EvaluateName, map[string]any{"path": "k8s-apps/apps/comet"}); !out.IsError || !strings.Contains(out.Text, `unknown field "spec.replica"`) || !strings.Contains(out.Text, "kustomize") {
		t.Fatalf("evaluate of a broken change = %+v", out)
	}
	if out := call(t, tools, "gitops_edit", map[string]any{"path": path, "old": "replica: 2", "new": "replicas: 2"}); out.IsError {
		t.Fatalf("edit = %+v", out)
	}
	if out := call(t, tools, EvaluateName, map[string]any{"path": "k8s-apps/apps/comet", "show": "Deployment/comet/comet"}); out.IsError || !strings.Contains(out.Text, "No problems") || !strings.Contains(out.Text, "replicas: 2") {
		t.Fatalf("evaluate = %+v", out)
	}
	if out := call(t, tools, GitName, map[string]any{"checkout": "k8s-apps", "action": "diff"}); out.IsError || !strings.Contains(out.Text, "+  replicas: 2") {
		t.Fatalf("git diff = %+v", out)
	}

	before := mainCommit(t, bare).Hash
	out = call(t, tools, PublishName, map[string]any{"checkout": "k8s-apps", "message": "comet: two replicas"})
	if !out.IsError || mainCommit(t, bare).Hash != before || len(ask.asked) != 1 || !strings.Contains(ask.asked[0], "+  replicas: 2") {
		t.Fatalf("a declined push = %+v, asked %q", out, ask.asked)
	}
	ask.answer = optionPush
	out = call(t, tools, PublishName, map[string]any{"checkout": "k8s-apps", "message": "comet: two replicas"})
	if out.IsError || strings.TrimSpace(mainCommit(t, bare).Message) != "comet: two replicas" {
		t.Fatalf("an approved push = %+v", out)
	}
	if status, err := testkit.GitWorktree(t, clone).Status(); err != nil || !status.IsClean() {
		t.Fatalf("the user's own clone was changed: %q, %v", status, err)
	}
	if out := call(t, tools, CheckoutName, map[string]any{"repo": bare}); out.IsError {
		t.Fatalf("a second checkout = %+v", out)
	}
	if out := call(t, tools, "gitops_read", map[string]any{"path": "../escape"}); !out.IsError {
		t.Fatalf("reading outside the checkouts = %+v", out)
	}
}

func TestDeletionDetectionChecksIndexAndWorkingTree(t *testing.T) {
	if !hasDeletion([]git.Entry{{X: 'D', Y: ' '}}) || !hasDeletion([]git.Entry{{X: ' ', Y: 'D'}}) {
		t.Fatal("a staged or working tree deletion was not detected")
	}
	if hasDeletion([]git.Entry{{X: 'M', Y: 'M'}}) {
		t.Fatal("an ordinary modification was reported as a deletion")
	}
}

func TestEveryToolHasAValidSchema(t *testing.T) {
	for _, tool := range Tools(Deps{}) {
		var schema map[string]any
		if err := json.Unmarshal(tool.Spec.Parameters, &schema); err != nil || schema["type"] != "object" {
			t.Errorf("%s: schema %s: %v", tool.Spec.Name, tool.Spec.Parameters, err)
		}
	}
}
