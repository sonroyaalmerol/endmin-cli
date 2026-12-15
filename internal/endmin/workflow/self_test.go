package workflow

import (
	"context"
	"os/exec"
	"strings"
	"testing"
)

func TestSelfGraph(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("the self graph walks the whole module")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not on PATH")
	}
	graph, err := BuildCodeGraph(context.Background(), "../../..", CodeGraphOptions{})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if len(graph.Decls) < 100 {
		t.Fatalf("decls = %d, want a populated module graph", len(graph.Decls))
	}
	var decode Decl
	found := false
	for _, decl := range graph.Symbols("DecodeArgs", 20) {
		if decl.Name != "DecodeArgs" {
			continue
		}
		decode = decl
		found = true
		break
	}
	if !found {
		t.Fatal("llm.DecodeArgs is missing from the graph")
	}
	if !strings.HasPrefix(decode.File, "internal/llm/") {
		t.Fatalf("DecodeArgs file = %q", decode.File)
	}
	scout, err := graph.Definition("ScoutSearch")
	if err != nil {
		candidates := graph.Symbols("Scout", 20)
		for _, candidate := range candidates {
			callers, callErr := graph.Callers(candidate.ID, 1)
			if callErr == nil && len(callers) > 0 {
				scout = candidate
				err = nil
				break
			}
		}
	}
	if err != nil {
		t.Fatalf("no worker scout symbol with callers: %v", err)
	}
	callers, err := graph.Callers(scout.ID, 1)
	if err != nil {
		t.Fatalf("callers: %v", err)
	}
	if len(callers) == 0 {
		t.Fatalf("%s has no callers", scout.ID)
	}
}
