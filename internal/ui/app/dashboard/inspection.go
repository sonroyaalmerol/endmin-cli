package dashboard

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
)

const traceLimit = 80

func contextSections(t metrics.ScopeSnapshot, records []metrics.Envelope) []section {
	var duplicates, recovered int
	var sharedBytes, recoveryBytes, wasted int64
	var waited, modelTime time.Duration
	var decisions int
	var latest metrics.CallRecord
	var scope string
	for _, env := range records {
		switch env.Kind {
		case "tool":
			var tool metrics.ToolRecord
			if json.Unmarshal(env.Data, &tool) != nil {
				continue
			}
			sharedBytes += tool.SharedBytes
			recoveryBytes += tool.RecoveredBytes
			switch tool.Repeat {
			case metrics.RepeatDuplicate:
				duplicates++
			case metrics.RepeatRecovery:
				recovered++
			}
		case "event":
			var e metrics.HarnessEvent
			if json.Unmarshal(env.Data, &e) == nil && e.Kind == metrics.EventUserWait {
				waited += e.Duration
				decisions++
			}
		case "call":
			var call metrics.CallRecord
			if json.Unmarshal(env.Data, &call) != nil {
				continue
			}
			modelTime += call.Duration
			wasted += call.WastedTokens
			if call.Context != (metrics.ContextBytes{}) {
				latest, scope = call, actor(env.Scope)
			}
		}
	}
	out := []section{
		{title: "Recorded time and failed requests", nodes: says(fmt.Sprintf("Model calls %s · %d user questions open for %s total · %d wasted tokens", modelTime.Round(time.Millisecond), decisions, waited.Round(time.Millisecond), wasted))},
		{title: "Matching file lines", nodes: says(fmt.Sprintf("Across workers %s · After compaction %s", formatBytes(sharedBytes), formatBytes(recoveryBytes)))},
		{title: "Compaction", nodes: says(fmt.Sprintf("%d compactions · %s tokens saved", t.Compactions, Tokens(t.CompactionTokensSaved)))},
		{title: "Reads and searches in recorded events", nodes: says(fmt.Sprintf("Duplicate calls %d · Repeated after compaction %d", duplicates, recovered))},
	}
	b := latest.Context
	if b == (metrics.ContextBytes{}) {
		return append(out, section{title: "Prompt", nodes: says("No prompt breakdown recorded for this scope.")})
	}
	summary := []string{scope + " · " + modelName(latest.Provider, latest.RequestModel)}
	if b.Offered > 0 {
		summary = append(summary, fmt.Sprintf("%d tools offered", b.Offered))
	}
	if b.Source+b.Memory+b.Working > 0 {
		summary = append(summary, fmt.Sprintf("Included in totals · Source %s · Memory %s · Working context %s", formatBytes(b.Source), formatBytes(b.Memory), formatBytes(b.Working)))
	}
	if latest.PromptTokens > 0 {
		summary = append(summary, fmt.Sprintf("Prompt %d tokens", latest.PromptTokens))
	}
	if latest.ContextWindow > 0 {
		summary = append(summary, fmt.Sprintf("Window %d tokens", latest.ContextWindow))
	}
	if latest.ReplyLimit > 0 {
		summary = append(summary, fmt.Sprintf("Reply limit %d tokens", latest.ReplyLimit))
	}
	if latest.Error != "" {
		summary = append(summary, "Request failed")
	}
	return append([]section{
		{title: "Latest request with a prompt breakdown", nodes: says(summary...)},
		{title: "Prompt size by source", nodes: bars([]barItem{
			{Label: "System", Value: float64(b.System)},
			{Label: "Tool schemas", Value: float64(b.Schemas)},
			{Label: "Conversation", Value: float64(b.Dialogue)},
			{Label: "Tool results", Value: float64(b.ToolResults)},
		}, func(n float64) string { return formatBytes(int64(n)) })},
	}, out...)
}

func actor(scope metrics.CallScope) string {
	name := strings.TrimSpace(scope.Stage + " " + scope.Role)
	if name == "" {
		name = scope.Operation
	}
	if name == "" {
		return "session"
	}
	return name
}

func modelName(provider, model string) string {
	return strings.Trim(provider+"/"+model, "/")
}

func traceSections(records []metrics.Envelope) []section {
	var lines []string
	for _, env := range slices.Backward(records) {
		text := eventText(env)
		if text == "" {
			continue
		}
		lines = append(lines, env.Timestamp.Local().Format(time.TimeOnly)+" · "+actor(env.Scope)+" · "+text)
		if len(lines) == traceLimit {
			break
		}
	}
	if len(lines) == 0 {
		lines = []string{"No trace events recorded for this scope."}
	}
	return []section{{title: fmt.Sprintf("Execution trace · newest first · up to %d events", traceLimit), nodes: says(lines...)}}
}

func eventText(env metrics.Envelope) string {
	switch env.Kind {
	case "call":
		var r metrics.CallRecord
		if json.Unmarshal(env.Data, &r) == nil {
			status := r.FinishReason
			if r.Error != "" {
				status = "failed"
			}
			return fmt.Sprintf("%s %s · %d in / %d out · %s", modelName(r.Provider, r.RequestModel), status, r.PromptTokens, r.CompletionTokens, Duration(r.Duration))
		}
	case "tool":
		var r metrics.ToolRecord
		if json.Unmarshal(env.Data, &r) == nil {
			return strings.TrimSpace(fmt.Sprintf("%s %s · %s · %s %s", r.Name, r.Status, Duration(r.Duration), formatBytes(r.ResultBytes), r.Repeat))
		}
	case "compaction":
		var r metrics.CompactionRecord
		if json.Unmarshal(env.Data, &r) == nil {
			return fmt.Sprintf("Compaction %s · %d to %d tokens", r.Trigger, r.TokensBefore, r.TokensAfter)
		}
	case "retry":
		var r metrics.RetryRecord
		if json.Unmarshal(env.Data, &r) == nil {
			return fmt.Sprintf("Retry %d · %s · wait %s", r.Attempt, modelName(r.Provider, r.RequestModel), Duration(r.WaitDuration))
		}
	case "failover":
		var r metrics.FailoverRecord
		if json.Unmarshal(env.Data, &r) == nil {
			return fmt.Sprintf("Switch %s to %s", modelName(r.FromProvider, r.FromModel), modelName(r.ToProvider, r.ToModel))
		}
	case "cache_transition":
		var r metrics.CacheTransition
		if json.Unmarshal(env.Data, &r) == nil {
			return "Cache " + r.Kind
		}
	case "event":
		var r metrics.HarnessEvent
		if json.Unmarshal(env.Data, &r) == nil {
			return strings.TrimSpace(r.Kind + " " + r.Subject)
		}
	}
	return ""
}
