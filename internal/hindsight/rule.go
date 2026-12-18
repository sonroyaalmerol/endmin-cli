package hindsight

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
)

// Actions a rule takes when its pattern matches a tool call.
const (
	ActionWarn   = "warn"
	ActionRefuse = "refuse"
)

// Where a rule came from: a repeated failure or a failure followed by a working
// call.
const (
	SourceRepeat = "repeat"
	SourceFix    = "fix"
)

// Rule is one learned check on a bridge tool call. Its pattern is a normalized
// argument shape and its hint tells the model what went wrong before.
type Rule struct {
	ID         string    `json:"id"`
	Tool       string    `json:"tool"`
	ArgPattern string    `json:"argPattern"`
	Signature  string    `json:"signature"`
	Hint       string    `json:"hint,omitempty"`
	Action     string    `json:"action"`
	Enabled    bool      `json:"enabled"`
	Seen       int       `json:"seen"`
	Hits       int       `json:"hits"`
	Helped     int       `json:"helped"`
	Source     string    `json:"source"`
	UserSet    bool      `json:"userSet,omitempty"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// RuleID names a rule by what it matches, so that seeing the same lesson again
// folds into one rule.
func RuleID(tool, argPattern, signature string) string {
	sum := sha256.Sum256([]byte(tool + "\x00" + argPattern + "\x00" + signature))
	return hex.EncodeToString(sum[:])[:12]
}
