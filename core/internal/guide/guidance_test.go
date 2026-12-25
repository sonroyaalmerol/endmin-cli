package guide

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/guidance"
)

type hintHost struct {
	Host
	id, task string
}

func (h *hintHost) LastRequest() (string, string, bool) {
	return h.id, h.task, true
}

func TestSkillHintsFollowEachSessionAcrossRequests(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"alpha", "beta"} {
		dir := filepath.Join(root, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\ndescription: Inspect reports\n---\nBody\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h := &hintHost{}
	s := &Session{Guide: guidance.New(guidance.Config{Roots: []string{root}}), host: h}
	for _, tc := range []struct{ session, id, task, want string }{
		{"a", "1", "use alpha", "alpha"},
		{"a", "1", "use alpha", ""},
		{"a", "2", "use alpha and beta", "beta"},
		{"b", "2", "use alpha and beta", "alpha, beta"},
		{"a", "3", "use beta", ""},
	} {
		h.id, h.task = tc.id, tc.task
		got := s.WithSkillHint(tc.session, "body")
		if tc.want == "" && got != "body" || tc.want != "" && !strings.Contains(got, "Potential matches for this task: "+tc.want+".") {
			t.Errorf("session %s request %s: got %q, want hints %q", tc.session, tc.id, got, tc.want)
		}
	}
}
