package engine

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

type Description struct {
	Tools    []ToolSpec    `json:"tools"`
	Commands []CommandSpec `json:"commands"`
}

type ToolSpec struct {
	Name             string          `json:"name"`
	Label            string          `json:"label"`
	Description      string          `json:"description"`
	PromptSnippet    string          `json:"promptSnippet,omitempty"`
	PromptGuidelines []string        `json:"promptGuidelines,omitempty"`
	Parameters       json.RawMessage `json:"parameters"`
	ExecutionMode    string          `json:"executionMode,omitempty"`
	DefaultActive    *bool           `json:"defaultActive,omitempty"`
}

type CommandSpec struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

var defaultHandoffOutcomes = []string{"advance", "fast", "done", "blocked"}

var handoffOutcomePhrases = map[string]string{
	"advance": "continue to the next stage",
	"fast":    "Research only: the change is small and concrete; skip Design and Plan and go straight to Execute. Include a ## Plan with files, exact changes and checks",
	"done":    "the run is complete (Research for audit-only tasks, or Execute after review)",
	"blocked": "the approach cannot work; record the evidence so a recovery pass can find another safe approach",
}

func handoffOutcomeDesc(enum []string) string {
	parts := make([]string, 0, len(enum))
	for _, outcome := range enum {
		phrase, ok := handoffOutcomePhrases[outcome]
		if !ok {
			continue
		}
		parts = append(parts, outcome+": "+phrase+".")
	}
	if len(parts) == 0 {
		return ParamHandoffOutcomeDesc
	}
	return strings.Join(parts, " ")
}

const (
	ParamStartStageDesc     = "Entry stage; defaults to research. Use execute for small, concrete changes when context holds the plan."
	ParamStartContextDesc   = "Required after research: findings, decisions, or plan the entry stage builds on."
	ParamControlStageDesc   = "Target stage for jump."
	ParamControlBriefDesc   = "For jump: when skipping ahead, everything the target stage relies on; when going back, what to change or redo."
	ParamHandoffOutcomeDesc = "advance: continue to the next stage. fast: Research only: the change is small and concrete; skip Design and Plan and go straight to Execute. Include a ## Plan with files, exact changes and checks. done: the run is complete (Research for audit-only tasks, or Execute after review). blocked: the approach cannot work; record the evidence so a recovery pass can find another safe approach."
	ExecutionSequential     = "sequential"
)

const (
	schemaWorkflowStart     = `{"type":"object","required":["task"],"properties":{"task":{"type":"string","minLength":1,"maxLength":%d},"stage":{"type":"string","enum":["research","design","plan","execute"],"description":%s},"context":{"type":"string","maxLength":%d,"description":%s}}}`
	schemaWorkflowControl   = `{"type":"object","required":["action"],"properties":{"action":{"type":"string","enum":["jump","pause","resume","stop"]},"stage":{"type":"string","enum":["research","design","plan","execute"],"description":%s},"brief":{"type":"string","maxLength":%d,"description":%s}}}`
	schemaWorkflowHandoff   = `{"type":"object","required":["markdown","outcome"],"properties":{"markdown":{"type":"string","minLength":1},"outcome":{"type":"string","enum":%s,"description":%s}}}`
	schemaDiscoverWorker    = `{"type":"object","required":["prompt"],"properties":{"prompt":{"type":"string","minLength":1,"maxLength":8000,"description":%s},"model":{"type":"string","minLength":1,"maxLength":200,"description":%s},"stage":{"type":"string","enum":["discover","review"],"description":%s},"runId":{"type":"string","pattern":"^run-[A-Za-z0-9]{6}$","description":%s},"reviewPaths":{"type":"array","items":{"type":"string","minLength":1,"maxLength":240},"minItems":1,"maxItems":16,"description":%s}},"additionalProperties":false}`
	schemaImplementWorker   = `{"type":"object","required":["prompt"],"properties":{"prompt":{"type":"string","minLength":1,"maxLength":16384,"description":%s},"runId":{"type":"string","pattern":"^run-[A-Za-z0-9]{6}$","description":%s}}}`
	schemaRefineWorker      = `{"type":"object","properties":{"focus":{"type":"string","maxLength":4000,"description":%s},"runId":{"type":"string","pattern":"^run-[A-Za-z0-9]{6}$","description":%s}}}`
	schemaWorkflowRead      = `{"type":"object","additionalProperties":false,"required":["path"],"properties":{"path":{"type":"string","minLength":1},"offset":{"type":"integer","minimum":1},"limit":{"type":"integer","minimum":1}}}`
	schemaWorkflowLs        = `{"type":"object","additionalProperties":false,"required":["path"],"properties":{"path":{"type":"string","minLength":1}}}`
	schemaWorkflowGrep      = `{"type":"object","additionalProperties":false,"required":["pattern"],"properties":{"pattern":{"type":"string","minLength":1},"path":{"type":"string"}}}`
	schemaWorkflowKnowledge = `{"type":"object","additionalProperties":false,"required":["query"],"properties":{"query":{"type":"string","minLength":1,"maxLength":500},"k":{"type":"integer","minimum":1,"maximum":10},"scope":{"type":"string","enum":["run","project"]}}}`
	schemaCodeSymbols       = `{"type":"object","additionalProperties":false,"required":["query"],"properties":{"query":{"type":"string","minLength":1,"maxLength":200},"limit":{"type":"integer","minimum":1,"maximum":100}}}`
	schemaGetSymbols        = `{"type":"object","additionalProperties":false,"required":["path"],"properties":{"path":{"type":"string","minLength":1},"query":{"type":"string"},"kinds":{"type":"array","items":{"type":"string","enum":["func","method","type"]}},"limit":{"type":"integer","minimum":1,"maximum":500}}}`
	schemaCodeSymbol        = `{"type":"object","additionalProperties":false,"required":["symbol"],"properties":{"symbol":{"type":"string","minLength":1,"maxLength":300}}}`
	schemaCodeGraph         = `{"type":"object","additionalProperties":false,"required":["symbol"],"properties":{"symbol":{"type":"string","minLength":1,"maxLength":300},"depth":{"type":"integer","minimum":1,"maximum":5}}}`
	schemaCodeImpact        = `{"type":"object","additionalProperties":false,"properties":{"files":{"type":"array","items":{"type":"string","minLength":1},"maxItems":50},"symbols":{"type":"array","items":{"type":"string","minLength":1},"maxItems":50},"diff":{"type":"boolean"}}}`
	schemaWorkflowCheck     = `{"type":"object","additionalProperties":false,"properties":{"checks":{"type":"array","items":{"type":"string","minLength":1,"maxLength":80},"maxItems":16},"scope":{"type":"string","enum":["impacted","all"]},"coverage":{"type":"boolean"}}}`
	schemaWorkflowEvidence  = `{"type":"object","additionalProperties":false,"properties":{"id":{"type":"string","minLength":1,"maxLength":80}}}`
)

func jsonString(text string) string {
	raw, err := json.Marshal(text)
	if err != nil {
		return `""`
	}
	return string(raw)
}

func schema(format string, args ...any) json.RawMessage {
	quoted := make([]any, len(args))
	for i, arg := range args {
		switch value := arg.(type) {
		case string:
			quoted[i] = jsonString(value)
		default:
			quoted[i] = value
		}
	}
	return json.RawMessage(fmt.Sprintf(format, quoted...))
}

func inactive() *bool {
	value := false
	return &value
}

func toolSpecs(models modelconfig.Config) []ToolSpec {
	return []ToolSpec{
		{
			Name:        ToolWorkflowStart,
			Label:       workflow.ToolWorkflowStartLabel,
			Description: workflow.ToolWorkflowStartDesc,
			Parameters: schema(schemaWorkflowStart,
				workflow.HandoffBytes, ParamStartStageDesc,
				workflow.HandoffBytes, ParamStartContextDesc,
			),
		},
		{
			Name:          ToolWorkflowControl,
			Label:         workflow.ToolWorkflowControlLabel,
			Description:   workflow.ToolWorkflowControlDesc,
			DefaultActive: inactive(),
			Parameters: schema(schemaWorkflowControl,
				ParamControlStageDesc, workflow.HandoffBytes, ParamControlBriefDesc,
			),
		},
		{
			Name:          ToolWorkflowHandoff,
			Label:         workflow.ToolWorkflowHandoffLabel,
			Description:   workflow.ToolWorkflowHandoffDesc,
			DefaultActive: inactive(),
			Parameters:    handoffSchema(defaultHandoffOutcomes),
		},
		{
			Name:             worker.ToolDiscoverWorkerName,
			Label:            worker.ToolDiscoverWorkerLabel,
			Description:      worker.DiscoverWorkerDescription(models),
			PromptSnippet:    worker.ToolDiscoverWorkerSnippet,
			PromptGuidelines: []string{worker.ToolDiscoverWorkerGuidelines, worker.ToolDiscoverWorkerGuideline2},
			Parameters: schema(schemaDiscoverWorker,
				worker.ParamDiscoverPromptDesc, worker.DiscoverModelParamDesc(models), worker.ParamDiscoverStageDesc,
				worker.ParamDiscoverRunIDDesc, worker.ParamDiscoverReviewPathsDesc,
			),
			ExecutionMode: ExecutionSequential,
		},
		{
			Name:          worker.ToolImplementWorkerName,
			Label:         worker.ToolImplementWorkerLabel,
			Description:   worker.ToolImplementWorkerDescription,
			PromptSnippet: worker.ToolImplementWorkerSnippet,
			DefaultActive: inactive(),
			Parameters:    schema(schemaImplementWorker, worker.ParamImplementPromptDesc, worker.ParamImplementRunIDDesc),
		},
		{
			Name:          worker.ToolRefineWorkerName,
			Label:         worker.ToolRefineWorkerLabel,
			Description:   worker.ToolRefineWorkerDescription,
			PromptSnippet: worker.ToolRefineWorkerSnippet,
			DefaultActive: inactive(),
			Parameters:    schema(schemaRefineWorker, worker.ParamRefineFocusDesc, worker.ParamImplementRunIDDesc),
		},
		{
			Name:          ToolWorkflowRead,
			Label:         ToolWorkflowReadLabel,
			Description:   ToolWorkflowReadDesc,
			DefaultActive: inactive(),
			Parameters:    json.RawMessage(schemaWorkflowRead),
		},
		{
			Name:          ToolWorkflowLs,
			Label:         ToolWorkflowLsLabel,
			Description:   ToolWorkflowLsDesc,
			DefaultActive: inactive(),
			Parameters:    json.RawMessage(schemaWorkflowLs),
		},
		{
			Name:          ToolWorkflowGrep,
			Label:         ToolWorkflowGrepLabel,
			Description:   ToolWorkflowGrepDesc,
			DefaultActive: inactive(),
			Parameters:    json.RawMessage(schemaWorkflowGrep),
		},
		{
			Name:          ToolWorkflowKnowledgeSearch,
			Label:         ToolWorkflowKnowledgeSearchLabel,
			Description:   ToolWorkflowKnowledgeSearchDesc,
			DefaultActive: inactive(),
			Parameters:    json.RawMessage(schemaWorkflowKnowledge),
		},
		{
			Name:          ToolWorkflowCheck,
			Label:         ToolWorkflowCheckLabel,
			Description:   ToolWorkflowCheckDesc,
			DefaultActive: inactive(),
			Parameters:    json.RawMessage(schemaWorkflowCheck),
		},
		{
			Name:          ToolWorkflowEvidence,
			Label:         ToolWorkflowEvidenceLabel,
			Description:   ToolWorkflowEvidenceDesc,
			DefaultActive: inactive(),
			Parameters:    json.RawMessage(schemaWorkflowEvidence),
		},
		{
			Name:          ToolGetSymbols,
			Label:         ToolGetSymbolsLabel,
			Description:   ToolGetSymbolsDesc,
			DefaultActive: inactive(),
			Parameters:    json.RawMessage(schemaGetSymbols),
		},
		{
			Name:          ToolCodeSymbols,
			Label:         ToolCodeSymbolsLabel,
			Description:   ToolCodeSymbolsDesc,
			DefaultActive: inactive(),
			Parameters:    json.RawMessage(schemaCodeSymbols),
		},
		{
			Name:          ToolCodeDefinition,
			Label:         ToolCodeDefinitionLabel,
			Description:   ToolCodeDefinitionDesc,
			DefaultActive: inactive(),
			Parameters:    json.RawMessage(schemaCodeSymbol),
		},
		{
			Name:          ToolCodeCallers,
			Label:         ToolCodeCallersLabel,
			Description:   ToolCodeCallersDesc,
			DefaultActive: inactive(),
			Parameters:    json.RawMessage(schemaCodeGraph),
		},
		{
			Name:          ToolCodeCallees,
			Label:         ToolCodeCalleesLabel,
			Description:   ToolCodeCalleesDesc,
			DefaultActive: inactive(),
			Parameters:    json.RawMessage(schemaCodeGraph),
		},
		{
			Name:          ToolCodeImpact,
			Label:         ToolCodeImpactLabel,
			Description:   ToolCodeImpactDesc,
			DefaultActive: inactive(),
			Parameters:    json.RawMessage(schemaCodeImpact),
		},
	}
}

func commandSpecs() []CommandSpec {
	return []CommandSpec{
		{Name: CmdWorkflow, Description: workflow.CmdWorkflowDesc},
		{Name: CmdWorkflowBegin, Description: workflow.CmdWorkflowBeginDesc},
		{Name: CmdWorkflowNext, Description: workflow.CmdWorkflowNextDesc},
		{Name: CmdWorkflowPause, Description: workflow.CmdWorkflowPauseDesc},
		{Name: CmdWorkflowContinue, Description: workflow.CmdWorkflowContinueDesc},
		{Name: CmdWorkflowOverride, Description: workflow.CmdWorkflowOverrideDesc},
		{Name: CmdWorkflowWorkers, Description: worker.CmdWorkerLogsDesc},
	}
}
