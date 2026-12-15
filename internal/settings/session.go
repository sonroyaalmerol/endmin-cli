package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

const (
	recordHeader     = "header"
	recordBlock      = "block"
	recordCheckpoint = "checkpoint"
	recordTurn       = "turn"
	recordClose      = "close"
	recordName       = "name"

	turnStart = "start"
	turnEnd   = "end"

	headerVersion = 1
	titleLimit    = 120
	channelBuffer = 1024
	listLimit     = 500
	lockSuffix    = ".lock"
	journalSuffix = ".jsonl"
	dirPrefix     = "--"
	dirSeparator  = "-"
)

var (
	ErrSessionInUse = fmt.Errorf("session: journal is open in another process: %w", base.ErrLocked)
	ErrInvalid      = errors.New("session: invalid journal")
	ErrNoDir        = errors.New("session: store directory is required")
)

var dirNameReplacer = strings.NewReplacer("/", dirSeparator, `\`, dirSeparator, ":", "")

type SessionHeader struct {
	Version int       `json:"v"`
	ID      string    `json:"id"`
	Created time.Time `json:"created"`
	Cwd     string    `json:"cwd"`
	AddDirs []string  `json:"addDirs,omitempty"`
	Title   string    `json:"title,omitempty"`
}

type SessionLog struct {
	Header      SessionHeader
	Blocks      []json.RawMessage
	Checkpoint  json.RawMessage
	Interrupted bool
	Clean       bool
}

type SessionInfo struct {
	Path     string
	ID       string
	Cwd      string
	Title    string
	Created  time.Time
	Modified time.Time
	Size     int64
	InUse    bool
}

type SessionStore struct {
	Dir string
}
