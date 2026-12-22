package acp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"
)

const ProtocolVersion = 1

const (
	MethodInitialize        = "initialize"
	MethodAuthenticate      = "authenticate"
	MethodSessionNew        = "session/new"
	MethodSessionLoad       = "session/load"
	MethodSessionResume     = "session/resume"
	MethodSessionPrompt     = "session/prompt"
	MethodSessionCancel     = "session/cancel"
	MethodSessionSetMode    = "session/set_mode"
	MethodSessionSetModel   = "session/set_model"
	MethodSessionSetConfig  = "session/set_config_option"
	MethodSessionClose      = "session/close"
	MethodSessionUpdate     = "session/update"
	MethodTakeSteering      = "_endmin/steering/take"
	MethodRequestPermission = "session/request_permission"
	MethodReadTextFile      = "fs/read_text_file"
	MethodWriteTextFile     = "fs/write_text_file"
)

type StopReason string

const (
	StopEndTurn         StopReason = "end_turn"
	StopMaxTokens       StopReason = "max_tokens"
	StopMaxTurnRequests StopReason = "max_turn_requests"
	StopRefusal         StopReason = "refusal"
	StopCancelled       StopReason = "cancelled"
)

type FileSystemCapabilities struct {
	ReadTextFile  bool `json:"readTextFile"`
	WriteTextFile bool `json:"writeTextFile"`
}

type ClientCapabilities struct {
	FS       *FileSystemCapabilities `json:"fs,omitempty"`
	Terminal bool                    `json:"terminal"`
}

type InitializeParams struct {
	ProtocolVersion    int                `json:"protocolVersion"`
	ClientCapabilities ClientCapabilities `json:"clientCapabilities"`
}

type Implementation struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type PromptCapabilities struct {
	Image           bool `json:"image"`
	Audio           bool `json:"audio"`
	EmbeddedContext bool `json:"embeddedContext"`
}

type SessionCapabilities struct {
	Resume                json.RawMessage `json:"resume,omitempty"`
	Close                 json.RawMessage `json:"close,omitempty"`
	Load                  json.RawMessage `json:"load,omitempty"`
	List                  json.RawMessage `json:"list,omitempty"`
	AdditionalDirectories json.RawMessage `json:"additionalDirectories,omitempty"`
}

type AgentCapabilities struct {
	LoadSession         bool                `json:"loadSession"`
	PromptCapabilities  PromptCapabilities  `json:"promptCapabilities"`
	SessionCapabilities SessionCapabilities `json:"sessionCapabilities"`
	Meta                json.RawMessage     `json:"_meta,omitempty"`
}

func (c AgentCapabilities) CanResume() bool {
	if len(c.SessionCapabilities.Resume) == 0 {
		return false
	}
	return strings.TrimSpace(string(c.SessionCapabilities.Resume)) != "null"
}

func (c AgentCapabilities) SystemPromptAppend() bool {
	if len(c.Meta) == 0 {
		return false
	}
	var meta struct {
		Antigravity *struct {
			SystemPrompt *struct {
				Append *json.RawMessage `json:"append"`
			} `json:"systemPrompt"`
		} `json:"antigravity"`
	}
	if err := json.Unmarshal(c.Meta, &meta); err != nil {
		return false
	}
	if meta.Antigravity == nil || meta.Antigravity.SystemPrompt == nil || meta.Antigravity.SystemPrompt.Append == nil {
		return false
	}
	return string(*meta.Antigravity.SystemPrompt.Append) != "false"
}

type AuthMethod struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type InitializeResult struct {
	ProtocolVersion   int               `json:"protocolVersion"`
	AgentCapabilities AgentCapabilities `json:"agentCapabilities"`
	AgentInfo         Implementation    `json:"agentInfo"`
	AuthMethods       []AuthMethod      `json:"authMethods"`
}

type AuthenticateParams struct {
	MethodID string `json:"methodId"`
}

type EnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type McpServer struct {
	Name    string   `json:"name"`
	Command string   `json:"command,omitempty"`
	Args    []string `json:"args,omitempty"`
	Env     []EnvVar `json:"env,omitempty"`
	URL     string   `json:"url,omitempty"`
	Headers []EnvVar `json:"headers,omitempty"`
}

type SystemPromptMeta struct {
	Append string `json:"append"`
}

type AntigravityMeta struct {
	SystemPrompt *SystemPromptMeta `json:"systemPrompt,omitempty"`
}

type SessionMeta struct {
	Antigravity    *AntigravityMeta `json:"antigravity,omitempty"`
	CacheRetention string           `json:"cacheRetention,omitempty"`
}

type NewSessionParams struct {
	Cwd                   string       `json:"cwd"`
	AdditionalDirectories []string     `json:"additionalDirectories,omitempty"`
	McpServers            []McpServer  `json:"mcpServers"`
	Meta                  *SessionMeta `json:"_meta,omitempty"`
}

type SessionModel struct {
	ModelID     string `json:"modelId"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

type SessionModels struct {
	AvailableModels []SessionModel `json:"availableModels"`
	CurrentModelID  string         `json:"currentModelId,omitempty"`
}

type SessionMode struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

type SessionModes struct {
	CurrentModeID  string        `json:"currentModeId,omitempty"`
	AvailableModes []SessionMode `json:"availableModes"`
}

type ConfigOptionValue struct {
	Value       string `json:"value"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

type ConfigOption struct {
	ID           string              `json:"id"`
	Name         string              `json:"name,omitempty"`
	Category     string              `json:"category,omitempty"`
	Type         string              `json:"type,omitempty"`
	CurrentValue string              `json:"currentValue,omitempty"`
	Options      []ConfigOptionValue `json:"options,omitempty"`
}

type NewSessionResult struct {
	SessionID     string          `json:"sessionId"`
	Models        *SessionModels  `json:"models,omitempty"`
	Modes         *SessionModes   `json:"modes,omitempty"`
	ConfigOptions []ConfigOption  `json:"configOptions,omitempty"`
	Meta          json.RawMessage `json:"_meta,omitempty"`
}

type LoadSessionParams struct {
	SessionID             string      `json:"sessionId"`
	Cwd                   string      `json:"cwd"`
	AdditionalDirectories []string    `json:"additionalDirectories,omitempty"`
	McpServers            []McpServer `json:"mcpServers"`
}

type LoadSessionResult struct {
	Models        *SessionModels `json:"models,omitempty"`
	Modes         *SessionModes  `json:"modes,omitempty"`
	ConfigOptions []ConfigOption `json:"configOptions,omitempty"`
}

type ResumeSessionParams struct {
	SessionID             string       `json:"sessionId"`
	Cwd                   string       `json:"cwd"`
	AdditionalDirectories []string     `json:"additionalDirectories,omitempty"`
	McpServers            []McpServer  `json:"mcpServers"`
	Meta                  *SessionMeta `json:"_meta,omitempty"`
}

type ResumeSessionResult struct {
	Models        *SessionModels `json:"models,omitempty"`
	Modes         *SessionModes  `json:"modes,omitempty"`
	ConfigOptions []ConfigOption `json:"configOptions,omitempty"`
}

type EmbeddedResource struct {
	URI      string `json:"uri"`
	MimeType string `json:"mimeType,omitempty"`
	Text     string `json:"text,omitempty"`
	Blob     string `json:"blob,omitempty"`
}

type ContentBlock struct {
	Type     string            `json:"type"`
	Text     string            `json:"text,omitempty"`
	Data     string            `json:"data,omitempty"`
	MimeType string            `json:"mimeType,omitempty"`
	URI      string            `json:"uri,omitempty"`
	Name     string            `json:"name,omitempty"`
	Resource *EmbeddedResource `json:"resource,omitempty"`
}

func TextBlock(text string) ContentBlock {
	return ContentBlock{Type: "text", Text: text}
}

type PromptParams struct {
	SessionID string         `json:"sessionId"`
	Prompt    []ContentBlock `json:"prompt"`
}

type PromptResult struct {
	StopReason StopReason `json:"stopReason"`
	// Usage is the token usage of the turn, when the agent reports it.
	Usage *PromptUsage `json:"usage,omitempty"`
}

// PromptUsage is the per-turn token usage an agent may return with its prompt
// response. The cache counts say whether the turn read or wrote the provider's
// prompt cache.
type PromptUsage struct {
	TotalTokens       int64 `json:"totalTokens,omitempty"`
	InputTokens       int64 `json:"inputTokens,omitempty"`
	OutputTokens      int64 `json:"outputTokens,omitempty"`
	ThoughtTokens     int64 `json:"thoughtTokens,omitempty"`
	CachedReadTokens  int64 `json:"cachedReadTokens,omitempty"`
	CachedWriteTokens int64 `json:"cachedWriteTokens,omitempty"`
}

type TakeSteeringParams struct {
	SessionID string `json:"sessionId"`
}

type TakeSteeringResult struct {
	Messages []string `json:"messages"`
}

type CancelParams struct {
	SessionID string `json:"sessionId"`
}

type SetModeParams struct {
	SessionID string `json:"sessionId"`
	ModeID    string `json:"modeId"`
}

type SetModelParams struct {
	SessionID string `json:"sessionId"`
	ModelID   string `json:"modelId"`
}

type SetConfigOptionParams struct {
	SessionID string `json:"sessionId"`
	ConfigID  string `json:"configId"`
	Value     string `json:"value"`
}

type SetConfigOptionResult struct {
	ConfigOptions []ConfigOption `json:"configOptions,omitempty"`
}

type CloseSessionParams struct {
	SessionID string `json:"sessionId"`
}

type ToolCallLocation struct {
	Path string `json:"path"`
	Line *int   `json:"line,omitempty"`
}

type ToolCallContent struct {
	Type    string        `json:"type"`
	Content *ContentBlock `json:"content,omitempty"`
	Path    string        `json:"path,omitempty"`
	OldText *string       `json:"oldText,omitempty"`
	NewText string        `json:"newText,omitempty"`
}

type ToolCallUpdate struct {
	ToolCallID string             `json:"toolCallId"`
	Title      string             `json:"title,omitempty"`
	Name       string             `json:"name,omitempty"`
	Kind       string             `json:"kind,omitempty"`
	Status     string             `json:"status,omitempty"`
	Content    []ToolCallContent  `json:"content,omitempty"`
	Locations  []ToolCallLocation `json:"locations,omitempty"`
	RawInput   json.RawMessage    `json:"rawInput,omitempty"`
	RawOutput  json.RawMessage    `json:"rawOutput,omitempty"`
}

type ToolCall = ToolCallUpdate

const (
	ToolKindRead       = "read"
	ToolKindEdit       = "edit"
	ToolKindDelete     = "delete"
	ToolKindMove       = "move"
	ToolKindSearch     = "search"
	ToolKindExecute    = "execute"
	ToolKindThink      = "think"
	ToolKindFetch      = "fetch"
	ToolKindSwitchMode = "switch_mode"
	ToolKindOther      = "other"
)

const (
	ToolStatusPending    = "pending"
	ToolStatusInProgress = "in_progress"
	ToolStatusCompleted  = "completed"
	ToolStatusFailed     = "failed"
)

type PlanEntry struct {
	Content  string `json:"content"`
	Priority string `json:"priority,omitempty"`
	Status   string `json:"status,omitempty"`
}

type Plan struct {
	Entries []PlanEntry `json:"entries"`
}

type AvailableCommand struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type SessionUpdateEnvelope struct {
	SessionID string        `json:"sessionId"`
	Update    SessionUpdate `json:"update"`
}

type SessionUpdate struct {
	Kind string
	Raw  json.RawMessage
}

func (u *SessionUpdate) UnmarshalJSON(data []byte) error {
	kind, err := updateKind(data)
	if err != nil {
		return err
	}
	if !json.Valid(data) {
		if _, err := decodeUpdateKind(data); err != nil {
			return err
		}
		return errors.New("acp: invalid session update")
	}
	u.Kind = kind
	u.Raw = append(u.Raw[:0], data...)
	return nil
}

func decodeUpdateKind(data []byte) (string, error) {
	var head struct {
		SessionUpdate string `json:"sessionUpdate"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return "", err
	}
	return head.SessionUpdate, nil
}

const sessionUpdateKey = "sessionUpdate"

func updateKind(data []byte) (string, error) {
	i := skipJSONSpace(data, 0)
	if i >= len(data) || data[i] != '{' {
		return decodeUpdateKind(data)
	}
	i++
	kind := ""
	for {
		i = skipJSONSpace(data, i)
		if i >= len(data) {
			return decodeUpdateKind(data)
		}
		if data[i] == '}' {
			return kind, nil
		}
		if data[i] != '"' {
			return decodeUpdateKind(data)
		}
		keyEnd, ok := scanJSONString(data, i)
		if !ok {
			return decodeUpdateKind(data)
		}
		key := data[i+1 : keyEnd-1]
		if bytes.IndexByte(key, '\\') >= 0 {
			return decodeUpdateKind(data)
		}
		i = skipJSONSpace(data, keyEnd)
		if i >= len(data) || data[i] != ':' {
			return decodeUpdateKind(data)
		}
		i = skipJSONSpace(data, i+1)
		if i >= len(data) {
			return decodeUpdateKind(data)
		}
		valueEnd, ok := scanJSONValue(data, i)
		if !ok {
			return decodeUpdateKind(data)
		}
		if string(key) == sessionUpdateKey {
			if data[i] == '"' {
				value := data[i+1 : valueEnd-1]
				if bytes.IndexByte(value, '\\') >= 0 || !utf8.Valid(value) {
					return decodeUpdateKind(data)
				}
				kind = updateKindName(value)
			} else {
				if string(data[i:valueEnd]) != "null" {
					return decodeUpdateKind(data)
				}
			}
		} else if ambiguousSessionUpdateKey(key) {
			return decodeUpdateKind(data)
		}
		i = skipJSONSpace(data, valueEnd)
		if i >= len(data) {
			return decodeUpdateKind(data)
		}
		switch data[i] {
		case ',':
			i++
		case '}':
			return kind, nil
		default:
			return decodeUpdateKind(data)
		}
	}
}

func updateKindName(value []byte) string {
	switch string(value) {
	case UpdateAgentMessageChunk:
		return UpdateAgentMessageChunk
	case UpdateAgentThoughtChunk:
		return UpdateAgentThoughtChunk
	case UpdateUserMessageChunk:
		return UpdateUserMessageChunk
	case UpdateToolCall:
		return UpdateToolCall
	case UpdateToolCallUpdate:
		return UpdateToolCallUpdate
	case UpdatePlan:
		return UpdatePlan
	case UpdateCurrentMode:
		return UpdateCurrentMode
	case UpdateAvailableCommands:
		return UpdateAvailableCommands
	case UpdateUsage:
		return UpdateUsage
	case UpdateSessionInfo:
		return UpdateSessionInfo
	case UpdateConfigOption:
		return UpdateConfigOption
	case UpdateCompaction:
		return UpdateCompaction
	case UpdateAccount:
		return UpdateAccount
	}
	return string(value)
}

func ambiguousSessionUpdateKey(key []byte) bool {
	for _, b := range key {
		if b >= 0x80 {
			return true
		}
	}
	if len(key) != len(sessionUpdateKey) {
		return false
	}
	for i := range key {
		left := lowerASCII(key[i])
		right := lowerASCII(sessionUpdateKey[i])
		if left != right {
			return false
		}
	}
	return true
}

func lowerASCII(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func skipJSONSpace(data []byte, i int) int {
	for i < len(data) {
		switch data[i] {
		case ' ', '\t', '\n', '\r':
			i++
		default:
			return i
		}
	}
	return i
}

func scanJSONString(data []byte, i int) (int, bool) {
	i++
	for i < len(data) {
		switch data[i] {
		case '\\':
			i += 2
		case '"':
			return i + 1, true
		default:
			i++
		}
	}
	return i, false
}

func scanJSONValue(data []byte, i int) (int, bool) {
	switch data[i] {
	case '"':
		return scanJSONString(data, i)
	case '{', '[':
		return scanJSONComposite(data, i)
	default:
		start := i
		for i < len(data) {
			switch data[i] {
			case ',', '}', ']', ' ', '\t', '\n', '\r':
				return i, i > start
			}
			i++
		}
		return i, i > start
	}
}

func scanJSONComposite(data []byte, i int) (int, bool) {
	depth := 0
	for i < len(data) {
		switch data[i] {
		case '"':
			end, ok := scanJSONString(data, i)
			if !ok {
				return i, false
			}
			i = end
			continue
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth == 0 {
				return i + 1, true
			}
		}
		i++
	}
	return i, false
}

func (u SessionUpdate) MarshalJSON() ([]byte, error) {
	if len(u.Raw) == 0 {
		return []byte("{}"), nil
	}
	return u.Raw, nil
}

func (u SessionUpdate) Decode(v any) error {
	return json.Unmarshal(u.Raw, v)
}

type MessageChunk struct {
	Content ContentBlock `json:"content"`
}

type CurrentModeUpdate struct {
	CurrentModeID string `json:"currentModeId"`
}

type AvailableCommandsUpdate struct {
	AvailableCommands []AvailableCommand `json:"availableCommands"`
}

type UsageMeta struct {
	PromptTokens     int64 `json:"promptTokens"`
	CompletionTokens int64 `json:"completionTokens"`
	ReasoningTokens  int64 `json:"reasoningTokens,omitempty"`
	// CacheReadTokens counts prompt tokens the provider served from its prompt
	// cache and CacheWriteTokens counts the ones it stored for a later hit.
	CacheReadTokens  int64 `json:"cacheReadTokens,omitempty"`
	CacheWriteTokens int64 `json:"cacheWriteTokens,omitempty"`
	// CacheExpiresAt is when the provider's prompt cache entry for this
	// session expires, in Unix milliseconds. A request sent later misses the
	// cache and pays to write the whole prompt again. Zero means the provider
	// has reported no cache.
	CacheExpiresAt int64 `json:"cacheExpiresAt,omitempty"`
}

type UsageUpdate struct {
	Used int64      `json:"used"`
	Size int64      `json:"size"`
	Meta *UsageMeta `json:"_meta,omitempty"`
}

type SessionInfoUpdate struct {
	Title string `json:"title,omitempty"`
}

// CompactionUpdate reports that the agent compacted its conversation history.
// Generation is monotonic per session, so a client can tell whether the prompt
// it injected before is still in the model's context.
type CompactionUpdate struct {
	Generation uint64 `json:"generation"`
}

type ConfigOptionUpdate struct {
	ConfigOptions []ConfigOption `json:"configOptions"`
}

type AccountUpdate struct {
	SessionUpdate string `json:"sessionUpdate"`
	Provider      string `json:"provider"`
	Account       string `json:"account"`
	From          string `json:"from,omitempty"`
	Reason        string `json:"reason,omitempty"`
}

const (
	UpdateAgentMessageChunk = "agent_message_chunk"
	UpdateAgentThoughtChunk = "agent_thought_chunk"
	UpdateUserMessageChunk  = "user_message_chunk"
	UpdateToolCall          = "tool_call"
	UpdateToolCallUpdate    = "tool_call_update"
	UpdatePlan              = "plan"
	UpdateCurrentMode       = "current_mode_update"
	UpdateAvailableCommands = "available_commands_update"
	UpdateUsage             = "usage_update"
	UpdateSessionInfo       = "session_info_update"
	UpdateConfigOption      = "config_option_update"
	UpdateCompaction        = "compaction_update"
	UpdateAccount           = "account_update"
)

func (u SessionUpdate) AgentMessageChunk() (MessageChunk, bool) {
	return decodeWhen[MessageChunk](u, UpdateAgentMessageChunk)
}

func (u SessionUpdate) AgentThoughtChunk() (MessageChunk, bool) {
	return decodeWhen[MessageChunk](u, UpdateAgentThoughtChunk)
}

func (u SessionUpdate) UserMessageChunk() (MessageChunk, bool) {
	return decodeWhen[MessageChunk](u, UpdateUserMessageChunk)
}

func (u SessionUpdate) ToolCallStarted() (ToolCall, bool) {
	return decodeWhen[ToolCall](u, UpdateToolCall)
}

func (u SessionUpdate) ToolCallChanged() (ToolCallUpdate, bool) {
	return decodeWhen[ToolCallUpdate](u, UpdateToolCallUpdate)
}

func (u SessionUpdate) PlanDetail() (Plan, bool) {
	return decodeWhen[Plan](u, UpdatePlan)
}

func (u SessionUpdate) Mode() (CurrentModeUpdate, bool) {
	return decodeWhen[CurrentModeUpdate](u, UpdateCurrentMode)
}

func (u SessionUpdate) Commands() (AvailableCommandsUpdate, bool) {
	return decodeWhen[AvailableCommandsUpdate](u, UpdateAvailableCommands)
}

func (u SessionUpdate) Usage() (UsageUpdate, bool) {
	return decodeWhen[UsageUpdate](u, UpdateUsage)
}

func (u SessionUpdate) Info() (SessionInfoUpdate, bool) {
	return decodeWhen[SessionInfoUpdate](u, UpdateSessionInfo)
}

func (u SessionUpdate) Compaction() (CompactionUpdate, bool) {
	return decodeWhen[CompactionUpdate](u, UpdateCompaction)
}

func (u SessionUpdate) Config() (ConfigOptionUpdate, bool) {
	return decodeWhen[ConfigOptionUpdate](u, UpdateConfigOption)
}

func decodeWhen[T any](u SessionUpdate, kind string) (T, bool) {
	var zero T
	if u.Kind != kind || len(u.Raw) == 0 {
		return zero, false
	}
	if err := json.Unmarshal(u.Raw, &zero); err != nil {
		return zero, false
	}
	return zero, true
}

type PermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

const (
	PermissionAllowOnce    = "allow_once"
	PermissionAllowAlways  = "allow_always"
	PermissionRejectOnce   = "reject_once"
	PermissionRejectAlways = "reject_always"
)

const (
	PermissionSelected  = "selected"
	PermissionCancelled = "cancelled"
)

func IsAllowKind(kind string) bool {
	return kind == PermissionAllowOnce || kind == PermissionAllowAlways
}

func IsRejectKind(kind string) bool {
	return kind == PermissionRejectOnce || kind == PermissionRejectAlways
}

func FindOption(options []PermissionOption, id string) (PermissionOption, bool) {
	if id == "" {
		return PermissionOption{}, false
	}
	for _, option := range options {
		if option.OptionID == id {
			return option, true
		}
	}
	return PermissionOption{}, false
}

type PermissionRequest struct {
	SessionID string             `json:"sessionId"`
	ToolCall  ToolCallUpdate     `json:"toolCall"`
	Options   []PermissionOption `json:"options"`
}

type PermissionOutcome struct {
	Outcome  string `json:"outcome"`
	OptionID string `json:"optionId,omitempty"`
}

func Selected(optionID string) PermissionOutcome {
	return PermissionOutcome{Outcome: PermissionSelected, OptionID: optionID}
}

func Cancelled() PermissionOutcome {
	return PermissionOutcome{Outcome: PermissionCancelled}
}

type PermissionResponse struct {
	Outcome PermissionOutcome `json:"outcome"`
}

func (p PermissionRequest) RejectOption() (PermissionOption, bool) {
	for _, option := range p.Options {
		if IsRejectKind(option.Kind) {
			return option, true
		}
	}
	return PermissionOption{}, false
}

func (p PermissionRequest) Option(id string) (PermissionOption, bool) {
	return FindOption(p.Options, id)
}

type ReadTextFileParams struct {
	SessionID string `json:"sessionId"`
	Path      string `json:"path"`
	Line      *int   `json:"line,omitempty"`
	Limit     *int   `json:"limit,omitempty"`
}

type ReadTextFileResult struct {
	Content string `json:"content"`
}

type WriteTextFileParams struct {
	SessionID string `json:"sessionId"`
	Path      string `json:"path"`
	Content   string `json:"content"`
}

var (
	ErrClosed       = errors.New("acp: connection closed")
	ErrRelativePath = errors.New("acp: the path must be absolute")
)

const (
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603
	CodeCancelled      = -32800
	CodeAuthRequired   = -32000
	CodeNotFound       = -32002
)

type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	if e == nil {
		return "acp: rpc error"
	}
	if len(e.Data) == 0 {
		return fmt.Sprintf("acp: rpc error %d: %s", e.Code, e.Message)
	}
	return fmt.Sprintf("acp: rpc error %d: %s (%s)", e.Code, e.Message, string(e.Data))
}

func errorf(code int, format string, args ...any) *RPCError {
	return &RPCError{Code: code, Message: fmt.Sprintf(format, args...)}
}

type borrowed []byte

func (b *borrowed) UnmarshalJSON(data []byte) error {
	*b = retain(data, aliasesInput())
	return nil
}

type probeCapture struct {
	data []byte
}

func (p *probeCapture) UnmarshalJSON(data []byte) error {
	p.data = data
	return nil
}

var aliasesInput = sync.OnceValue(probeAliasing)

func probeAliasing() bool {
	buf := []byte(`{"v":{}}`)
	var probe struct {
		V probeCapture `json:"v"`
	}
	if err := json.Unmarshal(buf, &probe); err != nil || len(probe.V.data) == 0 {
		return false
	}
	pos := bytes.LastIndexByte(buf, '{')
	if pos < 0 || pos+1 >= len(buf) {
		return false
	}
	buf[pos] = '['
	aliased := probe.V.data[0] == '['
	buf[pos] = '{'
	return aliased
}

func retain(data []byte, alias bool) []byte {
	if alias {
		return data
	}
	return append([]byte(nil), data...)
}
