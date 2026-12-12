package role_test

import (
	"slices"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
)

func TestParse(t *testing.T) {
	for _, tt := range []struct {
		input string
		want  role.Role
		ok    bool
	}{
		{"primary", role.Primary, true},
		{" scout ", role.Scout, true},
		{"reviewer", role.Reviewer, true},
		{"implementer", role.Implementer, true},
		{"compactor", role.Compactor, true},
		{"classifier", role.Classifier, true},
		{"research", "", false},
		{"scouts", "", false},
		{"review", "", false},
		{"implementers", "", false},
		{"compaction", "", false},
		{"", "", false},
		{"bogus", "", false},
		{"Research", "", false},
		{"worker", "", false},
	} {
		got, ok := role.Parse(tt.input)
		if got != tt.want || ok != tt.ok {
			t.Errorf("Parse(%q) = (%q, %v), want (%q, %v)", tt.input, got, ok, tt.want, tt.ok)
		}
	}
}

func TestSpecs(t *testing.T) {
	for _, tt := range []struct {
		r           role.Role
		stage       pipeline.StageID
		routerStage string
		antigravity bool
		replaceable bool
	}{
		{role.Primary, "", "", true, true},
		{role.Scout, pipeline.StageDiscover, "discover", false, true},
		{role.Reviewer, pipeline.StageReview, "review", true, true},
		{role.Implementer, pipeline.StageImplement, "execute", true, false},
		{role.Compactor, "", "", false, true},
		{role.Classifier, "", "", false, true},
	} {
		got := tt.r.Spec()
		if got.Role != tt.r || got.Stage != tt.stage || got.RouterStage != tt.routerStage || got.Antigravity != tt.antigravity || got.Replaceable != tt.replaceable {
			t.Errorf("%s.Spec() = %+v", tt.r, got)
		}
	}
	if got := (role.Role("bogus")).Spec(); got.Role != "bogus" || got.Stage != "" || got.RouterStage != "" || got.Antigravity || got.Replaceable {
		t.Errorf("unknown Spec() = %+v", got)
	}
}

func TestValidAndReplaceable(t *testing.T) {
	for _, r := range role.All {
		if !r.Valid() {
			t.Errorf("%s.Valid() = false", r)
		}
	}
	if role.Role("bogus").Valid() || role.Role("research").Valid() {
		t.Error("non-canonical roles must not be valid")
	}
	if want := []role.Role{role.Primary, role.Scout, role.Reviewer, role.Compactor, role.Classifier}; !slices.Equal(role.Replaceable(), want) {
		t.Errorf("Replaceable() = %v, want %v", role.Replaceable(), want)
	}
}
