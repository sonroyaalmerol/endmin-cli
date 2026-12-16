package gitops

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
				if err != nil {
					t.Fatal(err)
				}
				out, err := tool.Run(t.Context(), raw, nil)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("%s:\n%s", name, out.Text)
				return out.Text
			}
		}
		t.Fatalf("no tool %s", name)
		return ""
	}
	checkout := run(CheckoutName, map[string]any{"repo": fields[0]})
	name := repoName(fields[0])
	if !strings.Contains(checkout, "Checkout "+name) {
		t.Fatalf("checkout = %s", checkout)
	}
	out := run(EvaluateName, map[string]any{"path": name + "/" + fields[1], "context": fields[2]})
	if !strings.Contains(out, "Dry run:") {
		t.Fatalf("no dry run in %s", out)
	}
}
