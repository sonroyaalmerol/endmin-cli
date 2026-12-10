package mwp

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/mwp/agyhost"
	"github.com/sonroyaalmerol/endmin-cli/internal/mwp/availability"
	"github.com/sonroyaalmerol/endmin-cli/internal/mwp/engine"
	"github.com/sonroyaalmerol/endmin-cli/internal/mwp/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/mwp/ports"
	"github.com/sonroyaalmerol/endmin-cli/internal/mwp/router"
	"github.com/sonroyaalmerol/endmin-cli/internal/mwp/worker"
	"github.com/sonroyaalmerol/endmin-cli/internal/mwp/workflow"
)

type (
	Host               = ports.Host
	ModelRef           = ports.ModelRef
	Marker             = ports.Marker
	Model              = ports.Model
	Current            = ports.Current
	SendOpts           = ports.SendOpts
	SendSpec           = ports.SendSpec
	Entry              = ports.Entry
	NewSessionSpec     = ports.NewSessionSpec
	Message            = ports.Message
	CompleteRequest    = ports.CompleteRequest
	CompleteResponse   = ports.CompleteResponse
	ContentBlock       = ports.ContentBlock
	ToolCall           = ports.ToolCall
	ModelInfo          = ports.ModelInfo
	ModelInfoer        = ports.ModelInfoer
	ModelClassifier    = ports.ModelClassifier
	ClassifyRequest    = ports.ClassifyRequest
	ClassifyResult     = ports.ClassifyResult
	Classifier         = engine.Classifier
	Engine             = engine.Engine
	Config             = engine.Config
	Description        = engine.Description
	ToolSpec           = engine.ToolSpec
	CommandSpec        = engine.CommandSpec
	InputEvent         = engine.InputEvent
	InputResult        = engine.InputResult
	InputAction        = engine.InputAction
	ToolCallEvent      = engine.ToolCallEvent
	AgentEndEvent      = engine.AgentEndEvent
	AssistantMessage   = engine.AssistantMessage
	SettledEvent       = engine.SettledEvent
	CompactionEvent    = engine.CompactionEvent
	CompactionResult   = engine.CompactionResult
	ToolResult         = engine.ToolResult
	Update             = engine.Update
	Block              = workflow.Block
	Runner             = worker.Runner
	RunOpts            = worker.RunOpts
	Result             = worker.Result
	ExecRunner         = worker.ExecRunner
	WorkerToolResult   = worker.ToolResult
	Doer               = availability.Doer
	Endpoints          = availability.Endpoints
	ModelConfig        = modelconfig.Config
	MCPHandler         = mcp.Handler
	MCPTool            = mcp.Tool
	MCPResult          = mcp.Result
	OutputRejectedData = engine.OutputRejectedData
	OutputAcceptedData = engine.OutputAcceptedData
	VerdictData        = engine.VerdictData
	MCPServerInfo      = mcp.ServerInfo
	MCPError           = mcp.Error
	MCPClient          = mcp.Client

	KnowledgeIndexedData = engine.KnowledgeIndexedData
	KnowledgeFailedData  = engine.KnowledgeFailedData
)

const (
	LevelInfo    = ports.LevelInfo
	LevelWarning = ports.LevelWarning
	LevelError   = ports.LevelError

	InputContinue  = engine.InputContinue
	InputHandled   = engine.InputHandled
	InputTransform = engine.InputTransform

	ToolMWPStart   = engine.ToolMWPStart
	ToolMWPControl = engine.ToolMWPControl
	ToolMWPHandoff = engine.ToolMWPHandoff

	EventOutputRejected = engine.EventOutputRejected
	EventOutputAccepted = engine.EventOutputAccepted
	EventVerdict        = engine.EventVerdict

	EventKnowledgeIndexed = engine.EventKnowledgeIndexed
	EventKnowledgeFailed  = engine.EventKnowledgeFailed

	VerdictReasonUnavailable = engine.VerdictReasonUnavailable
	VerdictReasonOutcome     = engine.VerdictReasonOutcome

	CmdMWP         = engine.CmdMWP
	CmdMWPBegin    = engine.CmdMWPBegin
	CmdMWPNext     = engine.CmdMWPNext
	CmdMWPPause    = engine.CmdMWPPause
	CmdMWPContinue = engine.CmdMWPContinue
	CmdMWPOverride = engine.CmdMWPOverride

	DeliverAsSteer      = engine.DeliverAsSteer
	BeginCommand        = engine.BeginCommand
	DispatchMWP         = engine.DispatchMWP
	NextAuto            = engine.NextAuto
	ExecutionSequential = engine.ExecutionSequential

	ToolAgyWorkerName       = worker.ToolAgyWorkerName
	ToolImplementWorkerName = worker.ToolImplementWorkerName

	MarkerType        = workflow.MarkerType
	StageStartedType  = workflow.StageStartedType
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
	New                  = engine.New
	Describe             = engine.Describe
	DefaultDoer          = availability.DefaultDoer
	DefaultEndpoints     = availability.DefaultEndpoints
	Load                 = modelconfig.Load
	Path                 = modelconfig.Path
	MCPServe             = mcp.Serve
	MCPClientFromContext = mcp.ClientFromContext
	ExposedToolNames     = agyhost.ExposedToolNames
	StageMarker          = workflow.StageMarker
	CanonicalToolName    = agyhost.CanonicalToolName
	ToolSets             = engine.ToolSets
)

func NewJudge(cfg ModelConfig, models ports.Models, agentDir string) Classifier {
	return router.NewJudge(cfg, models, agentDir)
}
