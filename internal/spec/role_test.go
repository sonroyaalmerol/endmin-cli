package spec_test

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"testing"
)

func TestParse(t *testing.T) {
	for _, tt := range []struct {
		input string
		want  spec.Role
		ok    bool
	}{
		{"primary", spec.Primary, true},
		{" scout ", spec.Scout, true},
		{"reviewer", spec.Reviewer, true},
		{"implementer", spec.Implementer, true},
		{"compactor", spec.Compactor, true},
		{"classifier", spec.Classifier, true},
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
		got, ok := spec.ParseRole(tt.input)
		if got != tt.want || ok != tt.ok {
			t.Errorf("Parse(%q) = (%q, %v), want (%q, %v)", tt.input, got, ok, tt.want, tt.ok)
		}
	}
}

func TestSpecs(t *testing.T) {
	for _, tt := range []struct {
		r           spec.Role
		stage       spec.StageID
		antigravity bool
		replaceable bool
	}{
		{spec.Primary, "", true, true},
		{spec.Scout, spec.StageDiscover, false, true},
		{spec.Reviewer, spec.StageReview, true, true},
		{spec.Implementer, spec.StageImplement, true, false},
		{spec.Compactor, "", false, true},
		{spec.Classifier, "", false, true},
	} {
		got := tt.r.Spec()
		if got.Role != tt.r || got.Stage != tt.stage || got.Antigravity != tt.antigravity || got.Replaceable != tt.replaceable {
			t.Errorf("%s.Spec() = %+v", tt.r, got)
		}
	}
	if got := (spec.Role("bogus")).Spec(); got.Role != "bogus" || got.Stage != "" || got.Antigravity || got.Replaceable {
		t.Errorf("unknown Spec() = %+v", got)
	}
}

func TestValid(t *testing.T) {
	for _, r := range spec.AllRoles {
		if !r.Valid() {
			t.Errorf("%s.Valid() = false", r)
		}
	}
	if spec.Role("bogus").Valid() || spec.Role("research").Valid() {
		t.Error("non-canonical roles must not be valid")
	}
}
