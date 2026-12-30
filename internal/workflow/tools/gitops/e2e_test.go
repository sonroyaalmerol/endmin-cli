package gitops

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

// TestEvaluateAgainstARealCluster checks out a real GitOps repository and
// dry-runs one of its directories on a real cluster. Nothing is pushed or
// applied. Run it with ENDMIN_E2E_GITOPS="<repo> <path> <kubeconfig context>".
func TestEvaluateAgainstARealCluster(t *testing.T) {
	fields := strings.Fields(os.Getenv("ENDMIN_E2E_GITOPS"))
	if len(fields) != 3 {
		t.Skip("set ENDMIN_E2E_GITOPS to run against a real repository and cluster")
	}
	tools := Tools(Deps{Root: filepath.Join(t.TempDir(), "checkouts")})
	run := func(name string, args map[string]any) string {
		for _, tool := range tools {
			if tool.Spec.Name == name {
				raw, err := json.Marshal(args)
				must.OK(t, err)
				out, err := tool.Run(t.Context(), raw, nil)
				must.OK(t, err)
				t.Logf("%s:\n%s", name, out.Text)
				return out.Text
			}
		}
		t.Fatalf("no tool %s", name)
		return ""
	}
	checkout := run(CheckoutName, map[string]any{"repo": fields[0]})
	name := repoName(fields[0])
	must.Contain(t, checkout, "Checkout "+name)
	out := run(EvaluateName, map[string]any{"path": name + "/" + fields[1], "context": fields[2]})
	must.Contain(t, out, "Dry run:")
}
