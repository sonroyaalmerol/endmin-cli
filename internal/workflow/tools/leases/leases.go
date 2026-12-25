// Package leases is the tools a session starts and stops leases with: what
// it needs for a while, such as a database for its tests, which the harness
// stops by itself once one of the lease's conditions holds.
package leases

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/lease"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// The tools.
const (
	StartName = lease.StartTool
	StopName  = lease.StopTool
)

const (
	paramWhat     = "What it is and where, such as postgres 16 for the integration tests, on this machine."
	paramTarget   = "local, or an ssh host; default local."
	paramStart    = "The command that starts it and returns once it is started, such as docker run -d --rm --name endmin-pg-tests postgres:16."
	paramReady    = "A read-only command that exits 0 once it is ready to use; the harness runs it until it does."
	paramStop     = "The command that stops it and removes what it left, such as docker rm -f endmin-pg-tests."
	paramGone     = "A read-only command that exits 0 once it is gone."
	paramUntil    = "What ends the lease; the first that holds does. Leave it out to end it with the run it is for: the run that called yours when one did, else yours."
	paramKind     = "run_ends: a run ended, named in run as self, caller, or a run's id. home: every workflow ended. conversation_closes: the user closed the conversation. after: minutes have passed."
	paramStopWhen = "When the run it is for should stop it, for what only its model can tell, starting with once, such as: once the integration tests pass. The harness tells that run, and still stops it with the run if it never does."
	paramID       = "The lease's id, as lease_start returned it."
	startedFmt    = "Lease started. %s Do not stop it any other way."
	stoppedFmt    = "Lease %s stopped: %s."
	errNoHost     = "no host keeps leases here"
)

var startDescription = prompt.New("leases/start/description", "Start something the work needs for a while, such as a database or a container for tests, or a namespace on a test cluster, and tell the harness how to stop it and when. The user approves start and stop together; the harness runs the start, waits until ready says it is up, and runs the stop by itself once a condition in until holds, or when the user or you stop it. Not for changes meant to stay.")

var stopDescription = prompt.New("leases/stop/description", "Stop a lease now, before its conditions end it: the harness runs its stop command.")

var startPrompt = prompt.New("leases/prompt", "## Leases\n\n"+
	"What the work needs only for a while, such as a database or a container for its tests or a namespace on a test cluster, is a lease: start it with {{tool \"lease_start\"}}, never with a command of your own that leaves something running. "+
	"Give the command that starts it, the one that stops it, and in {{arg \"lease_start\" \"until\"}} what ends it; the harness runs the stop by itself once that holds, also after a restart, so neither you nor another workflow takes it down. "+
	"One you start for the workflow that called you is that workflow's, and ends with its run unless you say otherwise. "+
	"When only a model can tell it is no longer needed, such as once the tests pass, say so in {{arg \"lease_start\" \"stop_when\"}}: the run it is for is told to stop it with {{tool \"lease_stop\"}}, and the harness stops it with that run if it does not. "+
	"When you hold a lease, stop it with {{tool \"lease_stop\"}} as soon as it is no longer needed. Changes meant to stay are not leases.")

// Lendings are the lease tools, for every type.
func Lendings() []adapter.Lending {
	return []adapter.Lending{
		{Tool: func(deps adapter.Deps) adapter.Tool { return Start(deps.Leases) }},
		{Tool: func(deps adapter.Deps) adapter.Tool { return Stop(deps.Leases) }},
	}
}

var startSchema = func() json.RawMessage {
	kinds := make([]string, len(lease.Kinds))
	for i, k := range lease.Kinds {
		kinds[i] = string(k)
	}
	raw, err := json.Marshal(map[string]any{
		"type": "object", "additionalProperties": false, "required": []string{"what", "start", "stop"},
		"properties": map[string]any{
			"what":      map[string]any{"type": "string", "description": paramWhat},
			"target":    map[string]any{"type": "string", "description": paramTarget},
			"start":     map[string]any{"type": "string", "description": paramStart},
			"ready":     map[string]any{"type": "string", "description": paramReady},
			"stop":      map[string]any{"type": "string", "description": paramStop},
			"gone":      map[string]any{"type": "string", "description": paramGone},
			"stop_when": map[string]any{"type": "string", "description": paramStopWhen},
			"until": map[string]any{"type": "array", "description": paramUntil, "items": map[string]any{
				"type": "object", "additionalProperties": false, "required": []string{"kind"},
				"properties": map[string]any{
					"kind":    map[string]any{"type": "string", "enum": kinds, "description": paramKind},
					"run":     map[string]any{"type": "string"},
					"minutes": map[string]any{"type": "integer", "minimum": 1},
				},
			}},
		},
	})
	if err != nil {
		panic(err) // a map of strings always marshals
	}
	return raw
}()

var startSpec = adapter.Register(adapter.ToolSpec{Name: StartName, Label: "Start a lease", Description: startDescription.Text(), Parameters: startSchema, Prompt: startPrompt.Text(), Deferred: true})

// Start is lease_start over host.
func Start(host lease.Host) toolkit.Tool {
	return toolkit.Tool{
		Spec: startSpec,
		Run: func(ctx context.Context, raw json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			var spec lease.Spec
			if err := toolkit.Decode(raw, &spec); err != nil {
				return toolkit.Fail("%s", err), nil
			}
			if err := spec.Check(); err != nil {
				return toolkit.Fail("%s", err), nil
			}
			if host == nil {
				return toolkit.Fail("%s", errNoHost), nil
			}
			l, err := host.Start(ctx, spec)
			if err != nil {
				return toolkit.Fail("%s", err), nil
			}
			return toolkit.Text(fmt.Sprintf(startedFmt, l.Told())), nil
		},
	}
}

var stopSpec = adapter.Register(adapter.ToolSpec{Name: StopName, Label: "Stop a lease", Description: stopDescription.Text(), Deferred: true, Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["id"],"properties":{"id":{"type":"string","description":` + quote(paramID) + `}}}`)})

// Stop is lease_stop over host.
func Stop(host lease.Host) toolkit.Tool {
	return toolkit.Tool{
		Spec: stopSpec,
		Run: func(ctx context.Context, raw json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			var p struct {
				ID string `json:"id"`
			}
			if err := toolkit.Decode(raw, &p); err != nil {
				return toolkit.Fail("%s", err), nil
			}
			if host == nil {
				return toolkit.Fail("%s", errNoHost), nil
			}
			l, err := host.Stop(ctx, strings.TrimSpace(p.ID))
			if err != nil {
				return toolkit.Fail("%s", err), nil
			}
			return toolkit.Text(fmt.Sprintf(stoppedFmt, l.ID, l.What)), nil
		},
	}
}

func quote(s string) string {
	raw, err := json.Marshal(s)
	if err != nil {
		panic(err) // a string always marshals
	}
	return string(raw)
}
