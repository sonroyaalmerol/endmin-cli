package role

import (
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
)

type Role string

const (
	Primary     Role = "primary"
	Scout       Role = "scout"
	Reviewer    Role = "reviewer"
	Implementer Role = "implementer"
	Compactor   Role = "compactor"
	Classifier  Role = "classifier"
)

var All = []Role{Primary, Scout, Reviewer, Implementer, Compactor, Classifier}

type Spec struct {
	Role        Role
	Stage       pipeline.StageID
	RouterStage string
	Antigravity bool
	Replaceable bool
}

func (r Role) Spec() Spec {
	switch r {
	case Primary:
		return Spec{Role: Primary, Antigravity: true, Replaceable: true}
	case Scout:
		return Spec{Role: Scout, Stage: pipeline.StageDiscover, RouterStage: string(pipeline.StageDiscover), Replaceable: true}
	case Reviewer:
		return Spec{Role: Reviewer, Stage: pipeline.StageReview, RouterStage: string(pipeline.StageReview), Antigravity: true, Replaceable: true}
	case Implementer:
		return Spec{Role: Implementer, Stage: pipeline.StageImplement, RouterStage: "execute", Antigravity: true}
	case Compactor:
		return Spec{Role: Compactor, Replaceable: true}
	case Classifier:
		return Spec{Role: Classifier, Replaceable: true}
	}
	return Spec{Role: r}
}

func (r Role) String() string {
	return string(r)
}

func (r Role) Valid() bool {
	return slices.Contains(All, r)
}

func Parse(s string) (Role, bool) {
	trimmed := strings.TrimSpace(s)
	for _, r := range All {
		if trimmed == r.String() {
			return r, true
		}
	}
	return "", false
}

func Replaceable() []Role {
	var out []Role
	for _, r := range All {
		if r.Spec().Replaceable {
			out = append(out, r)
		}
	}
	return out
}
