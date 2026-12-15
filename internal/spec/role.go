package spec

import (
	"slices"
	"strings"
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

var AllRoles = []Role{Primary, Scout, Reviewer, Implementer, Compactor, Classifier}

type RoleSpec struct {
	Role        Role
	Stage       StageID
	Antigravity bool
	Replaceable bool
}

func (r Role) Spec() RoleSpec {
	switch r {
	case Primary:
		return RoleSpec{Role: Primary, Antigravity: true, Replaceable: true}
	case Scout:
		return RoleSpec{Role: Scout, Stage: StageDiscover, Replaceable: true}
	case Reviewer:
		return RoleSpec{Role: Reviewer, Stage: StageReview, Antigravity: true, Replaceable: true}
	case Implementer:
		return RoleSpec{Role: Implementer, Stage: StageImplement, Antigravity: true}
	case Compactor:
		return RoleSpec{Role: Compactor, Replaceable: true}
	case Classifier:
		return RoleSpec{Role: Classifier, Replaceable: true}
	}
	return RoleSpec{Role: r}
}

func (r Role) String() string {
	return string(r)
}

func (r Role) Valid() bool {
	return slices.Contains(AllRoles, r)
}

func ParseRole(s string) (Role, bool) {
	trimmed := strings.TrimSpace(s)
	for _, r := range AllRoles {
		if trimmed == r.String() {
			return r, true
		}
	}
	return "", false
}
