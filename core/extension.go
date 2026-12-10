package core

import (
	"github.com/sonroyaalmerol/endmin-cli/agent"
)

type Extension interface {
	Name() string
	OnEvent(Event)
}

type PolicyExtension interface {
	PermissionPolicy() agent.PermissionPolicy
}
