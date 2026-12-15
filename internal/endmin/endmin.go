package endmin

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

type (
	Host               = spec.Host
	ModelRef           = spec.ModelRef
	Marker             = spec.Marker
	Model              = spec.Model
	Current            = spec.Current
	SendOpts           = spec.SendOpts
	Entry              = spec.Entry
	NewSessionSpec     = spec.NewSessionSpec
	Message            = spec.Message
	CompleteRequest    = spec.CompleteRequest
	CompleteResponse   = spec.CompleteResponse
	ContentBlock       = spec.ContentBlock
	ToolCall           = spec.ToolCall
	Engine             = engine.Engine
	Config             = engine.Config
	Description        = engine.Description
	InputEvent         = engine.InputEvent
	InputResult        = engine.InputResult
	ToolCallEvent      = engine.ToolCallEvent
	UsageEvent         = engine.UsageEvent
	SettledEvent       = engine.SettledEvent
	ResumeEvent        = engine.ResumeEvent
	ToolResult         = engine.ToolResult
	Update             = engine.Update
	Block              = workflow.Block
	Runner             = worker.Runner
	ExecRunner         = worker.ExecRunner
	Doer               = llm.Doer
	ModelConfig        = spec.ModelConfig
	SkillSource        = worker.SkillSource
	MCPHandler         = llm.MCPHandler
	MCPTool            = llm.MCPTool
	MCPResult          = llm.MCPResult
	OutputRejectedData = engine.OutputRejectedData
	OutputAcceptedData = engine.OutputAcceptedData
	VerdictData        = engine.VerdictData
	MCPServerInfo      = llm.MCPServerInfo
)

const (
	InputHandled   = engine.InputHandled
	InputTransform = engine.InputTransform

	ToolWorkflowStart           = engine.ToolWorkflowStart
	ToolWorkflowKnowledgeSearch = engine.ToolWorkflowKnowledgeSearch

	EventOutputRejected = engine.EventOutputRejected
	EventOutputAccepted = engine.EventOutputAccepted
	EventVerdict        = engine.EventVerdict

	VerdictReasonUnavailable = engine.VerdictReasonUnavailable

	CmdWorkflow         = engine.CmdWorkflow
	CmdWorkflowBegin    = engine.CmdWorkflowBegin
	CmdWorkflowNext     = engine.CmdWorkflowNext
	CmdWorkflowPause    = engine.CmdWorkflowPause
	CmdWorkflowContinue = engine.CmdWorkflowContinue
	CmdWorkflowOverride = engine.CmdWorkflowOverride

	DeliverAsSteer = engine.DeliverAsSteer

	ToolDiscoverWorkerName = worker.ToolDiscoverWorkerName

	MarkerType        = workflow.MarkerType
	WorkerReceiptType = workflow.WorkerReceiptType

	StageResearch = workflow.StageResearch
	StageDesign   = workflow.StageDesign
	StagePlan     = workflow.StagePlan
	StageExecute  = workflow.StageExecute

	StopReasonError   = engine.StopReasonError
	StopReasonAborted = engine.StopReasonAborted

	DriverProvider = spec.DriverProvider
)

var (
	New         = engine.New
	Describe    = engine.Describe
	DefaultDoer = llm.DefaultDoer
	Load        = spec.LoadModelConfig
	MCPServe    = llm.MCPServe
	StageMarker = workflow.StageMarker
	ToolSets    = engine.ToolSets
)

func NewJudge(cfg ModelConfig, models spec.Models) *llm.ScopeChecker {
	return llm.NewScopeChecker(cfg, models)
}
