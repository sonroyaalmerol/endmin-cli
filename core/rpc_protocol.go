package core

import (
	"encoding/json"
)

const (
	RPCCommandStartRun          = "start_run"
	RPCCommandAbort             = "abort"
	RPCCommandSteer             = "steer"
	RPCCommandFollowUp          = "follow_up"
	RPCCommandClearQueue        = "clear_queue"
	RPCCommandSetSteeringMode   = "set_steering_mode"
	RPCCommandSetFollowUpMode   = "set_follow_up_mode"
	RPCCommandPermissionRespond = "permission_response"
	RPCCommandUIResponse        = "ui_response"
	RPCCommandGetState          = "get_state"
	RPCCommandGetRuns           = "get_runs"
	RPCCommandSetModel          = "set_model"
	RPCCommandSetEffort         = "set_effort"
	RPCCommandGetModels         = "get_models"
	RPCCommandGetConfig         = "get_config"
	RPCCommandSetConfig         = "set_config"
	RPCCommandUnsetConfig       = "unset_config"
	RPCCommandSetSecret         = "set_secret"
	RPCCommandDeleteSecret      = "delete_secret"
	RPCCommandGetModelConfig    = "get_model_config"
	RPCCommandSetModelConfig    = "set_model_config"
	RPCCommandCloseRun          = "close_run"
	RPCCommandShutdown          = "shutdown"
	RPCCommandPrompt            = "prompt"
	RPCCommandParse             = "parse"
)

const responseType = "response"

type command struct {
	ID           json.RawMessage `json:"id,omitempty"`
	Type         string          `json:"type"`
	Text         string          `json:"text,omitempty"`
	Message      string          `json:"message,omitempty"`
	RunID        string          `json:"runId,omitempty"`
	Cwd          string          `json:"cwd,omitempty"`
	AddDirs      []string        `json:"addDirs,omitempty"`
	Model        string          `json:"model,omitempty"`
	Effort       string          `json:"effort,omitempty"`
	WorkflowType string          `json:"workflowType,omitempty"`
	Mode         string          `json:"mode,omitempty"`
	RequestID    string          `json:"requestId,omitempty"`
	OptionID     string          `json:"optionId,omitempty"`
	Key          string          `json:"key,omitempty"`
	Name         string          `json:"name,omitempty"`
	Value        string          `json:"value,omitempty"`
	OK           *bool           `json:"ok,omitempty"`
}

func (c command) text() string {
	if c.Text != "" {
		return c.Text
	}
	return c.Message
}

func (c command) ok() bool {
	if c.OK == nil {
		return true
	}
	return *c.OK
}

func (c command) idString() string {
	if c.RequestID != "" {
		return c.RequestID
	}
	if len(c.ID) == 0 {
		return ""
	}
	var value string
	if err := json.Unmarshal(c.ID, &value); err == nil {
		return value
	}
	return string(c.ID)
}

type response struct {
	ID      json.RawMessage `json:"id,omitempty"`
	Type    string          `json:"type"`
	Command string          `json:"command"`
	Success bool            `json:"success"`
	Data    any             `json:"data,omitempty"`
	Error   string          `json:"error,omitempty"`
}

type runData struct {
	RunID string `json:"runId"`
}

type modelsData struct {
	Models []Model `json:"models"`
}

type runsData struct {
	Runs []State `json:"runs"`
}

type shutdownData struct {
	Status string `json:"status"`
}

type configEntryData struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	Source string `json:"source"`
	Apply  string `json:"apply"`
}

type configData struct {
	Entries []configEntryData `json:"entries"`
	Secrets map[string]string `json:"secrets"`
}

type secretData struct {
	Name   string `json:"name"`
	Status string `json:"status,omitempty"`
}

type modelConfigData struct {
	Doc string `json:"doc"`
}
