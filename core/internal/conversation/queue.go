package conversation

import (
	"slices"
	"strings"
)

type Queue struct {
	Steering []string `json:"steering"`
	FollowUp []string `json:"followUp"`
}

// Text joins every queued message, steering first, as the composer restores it.
func (q Queue) Text() string {
	return strings.Join(append(slices.Clone(q.Steering), q.FollowUp...), "\n\n")
}
