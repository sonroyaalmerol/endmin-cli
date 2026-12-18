package gitops

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/kube/manifests"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

type fakeController struct{ synced []string }

func (f *fakeController) Sources(context.Context, string) ([]manifests.Source, error) {
	return []manifests.Source{
		{Owner: "Argo CD Application argocd/comet", OwnerName: "comet", Dir: "apps/comet"},
		{Owner: "Argo CD Application argocd/other", OwnerName: "other", Dir: "apps/other"},
		{Owner: "Argo CD Application argocd/staging", OwnerName: "staging", Dir: "apps/comet", Revision: "staging"},
	}, nil
}

func (f *fakeController) Sync(_ context.Context, s manifests.Source) error {
	f.synced = append(f.synced, s.OwnerName)
	return nil
}

// choices answers each question with the first of its wanted options.
type choices struct {
	wanted []string
	asked  []string
}

func (c *choices) HasUI() bool { return true }
func (c *choices) Select(_ context.Context, title string, options []string) (string, bool) {
	c.asked = append(c.asked, title)
	for _, option := range options {
		if slices.Contains(c.wanted, option) {
			return option, true
		}
	}
	return "", false
}

func TestAfterAPushTheUserDecidesAboutASync(t *testing.T) {
	bare, _ := remoteRepo(t)
	cluster := &fakeController{}
	user := &choices{wanted: []string{optionPush, optionDontSync}}
	env := append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	tools := map[string]func(context.Context, json.RawMessage, adapter.Update) (adapter.ToolResult, error){}
	deps := Deps{Root: filepath.Join(t.TempDir(), "checkouts"), Approver: user, Env: env, connect: func(string) (controller, error) { return cluster, nil }}
	for _, tool := range Tools(deps) {
		tools[tool.Spec.Name] = tool.Run
	}
	call(t, tools, CheckoutName, map[string]any{"repo": bare})
	publish := func(from, to string) adapter.ToolResult {
		t.Helper()
		if out := call(t, tools, "gitops_edit", map[string]any{"path": "k8s-apps/apps/comet/deployment.yaml", "old": from, "new": to}); out.IsError {
			t.Fatalf("edit = %+v", out)
		}
		return call(t, tools, PublishName, map[string]any{"checkout": "k8s-apps", "message": "comet: " + to, "context": "prod"})
	}

	out := publish("replicas: 1", "replicas: 2")
	if out.IsError || len(cluster.synced) != 0 || len(user.asked) != 2 || !strings.Contains(out.Text, "let it sync by itself") {
		t.Fatalf("declined: %+v, synced %v", out, cluster.synced)
	}
	question := user.asked[1]
	if !strings.Contains(question, "argocd/comet") || strings.Contains(question, "argocd/other") || strings.Contains(question, "argocd/staging") {
		t.Fatalf("the user was asked:\n%s", question)
	}

	user.wanted = []string{optionPush, optionSync}
	out = publish("replicas: 2", "replicas: 3")
	head := runGit(t, bare, "rev-parse", "main")
	if out.IsError || !slices.Equal(cluster.synced, []string{"comet"}) || !strings.Contains(out.Text, "was asked to sync") || !strings.Contains(out.Text, "revision "+head) {
		t.Fatalf("agreed: %+v, synced %v", out, cluster.synced)
	}
	// Later, the last commit can be synced on its own.
	if out := call(t, tools, SyncName, map[string]any{"checkout": "k8s-apps", "context": "prod"}); out.IsError || len(cluster.synced) != 2 {
		t.Fatalf("sync = %+v, synced %v", out, cluster.synced)
	}
}
