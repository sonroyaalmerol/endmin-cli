package endmin

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

type (
	Host             = spec.Host
	ModelRef         = spec.ModelRef
	Marker           = spec.Marker
	Model            = spec.Model
	Current          = spec.Current
	SendOpts         = spec.SendOpts
	Entry            = spec.Entry
	NewSessionSpec   = spec.NewSessionSpec
	Message          = spec.Message
	CompleteRequest  = spec.CompleteRequest
	CompleteResponse = spec.CompleteResponse
	ContentBlock     = spec.ContentBlock
	ToolCall         = spec.ToolCall
	Block            = workflow.Block
	Doer             = llm.Doer
	ModelConfig      = spec.ModelConfig
	MCPHandler       = llm.MCPHandler
	MCPTool          = llm.MCPTool
	MCPResult        = llm.MCPResult
	MCPServerInfo    = llm.MCPServerInfo
)

const (
	MarkerType        = workflow.MarkerType
	WorkerReceiptType = workflow.WorkerReceiptType

	StageResearch  = workflow.StageResearch
	StageDesign    = workflow.StageDesign
	StagePlan      = workflow.StagePlan
	StageExecute   = workflow.StageExecute
	DriverProvider = spec.DriverProvider
)

var (
	DefaultDoer = llm.DefaultDoer
	Load        = spec.LoadModelConfig
	MCPServe    = llm.MCPServe
	StageMarker = workflow.StageMarker
)

func NewJudge(cfg ModelConfig, models spec.Models) *llm.ScopeChecker {
	return llm.NewScopeChecker(cfg, models)
}
