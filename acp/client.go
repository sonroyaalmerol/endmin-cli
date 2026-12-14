package acp

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/borrowcheck"
)

type ClientHandler interface {
	RequestPermission(ctx context.Context, req PermissionRequest) (PermissionOutcome, error)
	ReadTextFile(ctx context.Context, req ReadTextFileParams) (ReadTextFileResult, error)
	WriteTextFile(ctx context.Context, req WriteTextFileParams) error
	SessionUpdate(ctx context.Context, update SessionUpdateEnvelope)
}

type PermissionHandler func(ctx context.Context, req PermissionRequest) (PermissionOutcome, error)

type ReadTextFileHandler func(ctx context.Context, req ReadTextFileParams) (ReadTextFileResult, error)

type WriteTextFileHandler func(ctx context.Context, req WriteTextFileParams) error

type SessionUpdateHandler func(ctx context.Context, update SessionUpdateEnvelope)

type SteeringSource interface {
	TakeSteering(ctx context.Context, req TakeSteeringParams) (TakeSteeringResult, error)
}

type SteeringHandler func(ctx context.Context, req TakeSteeringParams) (TakeSteeringResult, error)

type ClientHandlers struct {
	Permission PermissionHandler
	Read       ReadTextFileHandler
	Write      WriteTextFileHandler
	Update     SessionUpdateHandler
	Steering   SteeringHandler
}

func (h ClientHandlers) RequestPermission(ctx context.Context, req PermissionRequest) (PermissionOutcome, error) {
	if h.Permission == nil {
		return Cancelled(), nil
	}
	return h.Permission(ctx, req)
}

func (h ClientHandlers) ReadTextFile(ctx context.Context, req ReadTextFileParams) (ReadTextFileResult, error) {
	if h.Read == nil {
		return ReadTextFileResult{}, errorf(CodeMethodNotFound, "read_text_file unsupported")
	}
	return h.Read(ctx, req)
}

func (h ClientHandlers) WriteTextFile(ctx context.Context, req WriteTextFileParams) error {
	if h.Write == nil {
		return errorf(CodeMethodNotFound, "write_text_file unsupported")
	}
	return h.Write(ctx, req)
}

func (h ClientHandlers) SessionUpdate(ctx context.Context, update SessionUpdateEnvelope) {
	if h.Update != nil {
		h.Update(ctx, update)
	}
}

func (h ClientHandlers) TakeSteering(ctx context.Context, req TakeSteeringParams) (TakeSteeringResult, error) {
	if h.Steering == nil {
		return TakeSteeringResult{}, errorf(CodeMethodNotFound, "steering unsupported")
	}
	return h.Steering(ctx, req)
}

type Agent struct {
	conn    *Conn
	handler ClientHandler

	mu   sync.RWMutex
	info InitializeResult
}

func NewAgent(conn *Conn, handler ClientHandler) *Agent {
	a := &Agent{conn: conn, handler: handler}
	conn.SetRequestHandler(a.handleRequest)
	conn.SetNotificationHandler(a.handleNotification)
	return a
}

func (a *Agent) Conn() *Conn {
	return a.conn
}

func (a *Agent) Info() InitializeResult {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.info
}

func (a *Agent) Initialize(ctx context.Context, params InitializeParams) (InitializeResult, error) {
	if params.ProtocolVersion == 0 {
		params.ProtocolVersion = ProtocolVersion
	}
	if params.ClientCapabilities.FS == nil {
		params.ClientCapabilities.FS = &FileSystemCapabilities{ReadTextFile: true, WriteTextFile: true}
	}
	var result InitializeResult
	if err := a.conn.Call(ctx, MethodInitialize, params, &result); err != nil {
		return InitializeResult{}, err
	}
	a.mu.Lock()
	a.info = result
	a.mu.Unlock()
	return result, nil
}

func (a *Agent) Authenticate(ctx context.Context, methodID string) error {
	return a.conn.Call(ctx, MethodAuthenticate, AuthenticateParams{MethodID: methodID}, nil)
}

func (a *Agent) NewSession(ctx context.Context, params NewSessionParams) (NewSessionResult, error) {
	if params.McpServers == nil {
		params.McpServers = []McpServer{}
	}
	var result NewSessionResult
	if err := a.conn.Call(ctx, MethodSessionNew, params, &result); err != nil {
		return NewSessionResult{}, err
	}
	return result, nil
}

func (a *Agent) LoadSession(ctx context.Context, params LoadSessionParams) (LoadSessionResult, error) {
	if params.McpServers == nil {
		params.McpServers = []McpServer{}
	}
	var result LoadSessionResult
	if err := a.conn.Call(ctx, MethodSessionLoad, params, &result); err != nil {
		return LoadSessionResult{}, err
	}
	return result, nil
}

func (a *Agent) ResumeSession(ctx context.Context, params ResumeSessionParams) (ResumeSessionResult, error) {
	if params.McpServers == nil {
		params.McpServers = []McpServer{}
	}
	var result ResumeSessionResult
	if err := a.conn.Call(ctx, MethodSessionResume, params, &result); err != nil {
		return ResumeSessionResult{}, err
	}
	return result, nil
}

func (a *Agent) Prompt(ctx context.Context, params PromptParams) (PromptResult, error) {
	var result PromptResult
	if err := a.conn.Call(ctx, MethodSessionPrompt, params, &result); err != nil {
		return PromptResult{}, err
	}
	return result, nil
}

func (a *Agent) Cancel(sessionID string) error {
	return a.conn.Notify(MethodSessionCancel, CancelParams{SessionID: sessionID})
}

func (a *Agent) SetMode(ctx context.Context, sessionID, modeID string) error {
	return a.conn.Call(ctx, MethodSessionSetMode, SetModeParams{SessionID: sessionID, ModeID: modeID}, nil)
}

func (a *Agent) SetModel(ctx context.Context, sessionID, modelID string) error {
	return a.conn.Call(ctx, MethodSessionSetModel, SetModelParams{SessionID: sessionID, ModelID: modelID}, nil)
}

func (a *Agent) SetConfigOption(ctx context.Context, sessionID, configID, value string) (SetConfigOptionResult, error) {
	var result SetConfigOptionResult
	err := a.conn.Call(ctx, MethodSessionSetConfig, SetConfigOptionParams{SessionID: sessionID, ConfigID: configID, Value: value}, &result)
	return result, err
}

func (a *Agent) CloseSession(ctx context.Context, sessionID string) error {
	return a.conn.Call(ctx, MethodSessionClose, CloseSessionParams{SessionID: sessionID}, nil)
}

func (a *Agent) handleRequest(ctx context.Context, method string, params json.RawMessage) (any, *RPCError) {
	switch method {
	case MethodRequestPermission:
		var req PermissionRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, errorf(CodeInvalidParams, "%s", err.Error())
		}
		if a.handler == nil {
			return PermissionResponse{Outcome: Cancelled()}, nil
		}
		outcome, err := a.handler.RequestPermission(ctx, req)
		if err != nil {
			return nil, errorf(CodeInternalError, "%s", err.Error())
		}
		return PermissionResponse{Outcome: outcome}, nil
	case MethodReadTextFile:
		var req ReadTextFileParams
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, errorf(CodeInvalidParams, "%s", err.Error())
		}
		if a.handler == nil {
			return nil, errorf(CodeMethodNotFound, "read_text_file unsupported")
		}
		result, err := a.handler.ReadTextFile(ctx, req)
		if err != nil {
			return nil, errorf(CodeInternalError, "%s", err.Error())
		}
		return result, nil
	case MethodWriteTextFile:
		var req WriteTextFileParams
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, errorf(CodeInvalidParams, "%s", err.Error())
		}
		if a.handler == nil {
			return nil, errorf(CodeMethodNotFound, "write_text_file unsupported")
		}
		if err := a.handler.WriteTextFile(ctx, req); err != nil {
			return nil, errorf(CodeInternalError, "%s", err.Error())
		}
		return struct{}{}, nil
	case MethodTakeSteering:
		var req TakeSteeringParams
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, errorf(CodeInvalidParams, "%s", err.Error())
		}
		if a.handler == nil {
			return nil, errorf(CodeMethodNotFound, "steering unsupported")
		}
		source, ok := a.handler.(SteeringSource)
		if !ok {
			return nil, errorf(CodeMethodNotFound, "steering unsupported")
		}
		result, err := source.TakeSteering(ctx, req)
		if err != nil {
			var rpcErr *RPCError
			if errors.As(err, &rpcErr) {
				return nil, rpcErr
			}
			return nil, errorf(CodeInternalError, "%s", err.Error())
		}
		return result, nil
	default:
		return nil, errorf(CodeMethodNotFound, "method not found: %s", method)
	}
}

func (a *Agent) handleNotification(ctx context.Context, method string, params json.RawMessage) {
	if method != MethodSessionUpdate || a.handler == nil {
		return
	}
	done := borrowcheck.Guard("session update params", params)
	defer done()
	var envelope struct {
		SessionID string   `json:"sessionId"`
		Update    borrowed `json:"update"`
	}
	if err := json.Unmarshal(params, &envelope); err != nil {
		return
	}
	var kind string
	if len(envelope.Update) > 0 {
		decoded, err := updateKind(envelope.Update)
		if err != nil {
			return
		}
		kind = decoded
	}
	updateDone := borrowcheck.Guard("session update", envelope.Update)
	a.handler.SessionUpdate(ctx, SessionUpdateEnvelope{
		SessionID: envelope.SessionID,
		Update:    SessionUpdate{Kind: kind, Raw: json.RawMessage(envelope.Update)},
	})
	updateDone()
}
