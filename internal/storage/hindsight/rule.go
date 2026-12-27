package hindsight

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
)

const (
	ActionWarn   = "warn"
	ActionRefuse = "refuse"
)

const (
	SourceRepeat = "repeat"
	SourceFix    = "fix"
)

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

func RuleID(tool, argPattern, signature string) string {
	sum := sha256.Sum256([]byte(tool + "\x00" + argPattern + "\x00" + signature))
	return hex.EncodeToString(sum[:])[:12]
}
