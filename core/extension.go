package core

import (
	"github.com/sonroyaalmerol/snry-agy/agent"
)

type Extension interface {
	Name() string
	OnEvent(Event)
}

type PolicyExtension interface {
	PermissionPolicy() agent.PermissionPolicy
}
