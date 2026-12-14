package rpc

import (
	"encoding/json"

	"github.com/sonroyaalmerol/endmin-cli/core"
)

const (
	CommandStartRun          = "start_run"
	CommandAbort             = "abort"
	CommandSteer             = "steer"
	CommandFollowUp          = "follow_up"
	CommandClearQueue        = "clear_queue"
	CommandSetSteeringMode   = "set_steering_mode"
	CommandSetFollowUpMode   = "set_follow_up_mode"
	CommandPermissionRespond = "permission_response"
	CommandUIResponse        = "ui_response"
	CommandGetState          = "get_state"
	CommandGetRuns           = "get_runs"
	CommandSetModel          = "set_model"
	CommandSetEffort         = "set_effort"
	CommandGetModels         = "get_models"
	CommandGetConfig         = "get_config"
	CommandSetConfig         = "set_config"
	CommandUnsetConfig       = "unset_config"
	CommandSetSecret         = "set_secret"
	CommandDeleteSecret      = "delete_secret"
	CommandGetModelConfig    = "get_model_config"
	CommandSetModelConfig    = "set_model_config"
	CommandCloseRun          = "close_run"
	CommandShutdown          = "shutdown"
	CommandPrompt            = "prompt"
	CommandParse             = "parse"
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
	Models []core.Model `json:"models"`
}

type runsData struct {
	Runs []core.State `json:"runs"`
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
