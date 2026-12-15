package endmin

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/scope"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/worker"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/mcp"
)

type (
	Host               = ports.Host
	ModelRef           = ports.ModelRef
	Marker             = ports.Marker
	Model              = ports.Model
	Current            = ports.Current
	SendOpts           = ports.SendOpts
	Entry              = ports.Entry
	NewSessionSpec     = ports.NewSessionSpec
	Message            = ports.Message
	CompleteRequest    = ports.CompleteRequest
	CompleteResponse   = ports.CompleteResponse
	ContentBlock       = ports.ContentBlock
	ToolCall           = ports.ToolCall
	Engine             = engine.Engine
	Config             = engine.Config
	Description        = engine.Description
	InputEvent         = engine.InputEvent
	InputResult        = engine.InputResult
	ToolCallEvent      = engine.ToolCallEvent
	UsageEvent         = engine.UsageEvent
	AgentEndEvent      = engine.AgentEndEvent
	AssistantMessage   = engine.AssistantMessage
	SettledEvent       = engine.SettledEvent
	ResumeEvent        = engine.ResumeEvent
	ToolResult         = engine.ToolResult
	Update             = engine.Update
	Block              = workflow.Block
	Runner             = worker.Runner
	ExecRunner         = worker.ExecRunner
	Doer               = llm.Doer
	ModelConfig        = modelconfig.Config
	SkillSource        = worker.SkillSource
	MCPHandler         = mcp.Handler
	MCPTool            = mcp.Tool
	MCPResult          = mcp.Result
	OutputRejectedData = engine.OutputRejectedData
	OutputAcceptedData = engine.OutputAcceptedData
	VerdictData        = engine.VerdictData
	TransitionData     = engine.TransitionData
	MCPServerInfo      = mcp.ServerInfo

	KnowledgeIndexedData = engine.KnowledgeIndexedData
	KnowledgeFailedData  = engine.KnowledgeFailedData
	CheckStartedData     = engine.CheckStartedData
	CheckFinishedData    = engine.CheckFinishedData
	EvidenceReportData   = engine.EvidenceReportData
)

const (
	InputHandled   = engine.InputHandled
	InputTransform = engine.InputTransform

	ToolWorkflowStart           = engine.ToolWorkflowStart
	ToolWorkflowKnowledgeSearch = engine.ToolWorkflowKnowledgeSearch

	EventOutputRejected = engine.EventOutputRejected
	EventOutputAccepted = engine.EventOutputAccepted
	EventVerdict        = engine.EventVerdict
	EventTransition     = engine.EventTransition

	EventKnowledgeIndexed = engine.EventKnowledgeIndexed
	EventKnowledgeFailed  = engine.EventKnowledgeFailed
	EventCheckStarted     = engine.EventCheckStarted
	EventCheckFinished    = engine.EventCheckFinished
	EventEvidenceReport   = engine.EventEvidence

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

	DriverProvider = modelconfig.DriverProvider
)

var (
	New         = engine.New
	Describe    = engine.Describe
	DefaultDoer = llm.DefaultDoer
	Load        = modelconfig.Load
	MCPServe    = mcp.Serve
	StageMarker = workflow.StageMarker
	ToolSets    = engine.ToolSets
)

func NewJudge(cfg ModelConfig, models ports.Models) *scope.Checker {
	return scope.NewChecker(cfg, models)
}
