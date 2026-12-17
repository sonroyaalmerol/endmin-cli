// Package wire is the protocol between the daemon and its frontends: CBOR
// frames over any stream, a unix socket on this machine or a network
// connection from the other side of the world.
//
// It is made for a link where every round trip is slow. A frontend never
// asks the daemon anything while it draws: it subscribes to topics, gets a
// snapshot, and from then on the daemon pushes every change, so the frontend
// answers every question from what it holds. Requests are only for what
// changes something or takes long anyway, are answered in any order, and
// never hold up each other. A frontend that loses the link attaches again
// from the last event it has and gets only what it missed.
package wire

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/agent"
	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

// Version changes when a daemon and a frontend of different versions would
// misunderstand each other.
const Version = 1

// Frame is one line in either direction. A request has Method and, unless
// nobody waits for the answer, ID; its response repeats the ID with Result
// or Error. A push has Push and comes unasked.
type Frame struct {
	ID     uint64 `cbor:"1,keyasint,omitempty"`
	Method string `cbor:"2,keyasint,omitempty"`
	Params Raw    `cbor:"3,keyasint,omitempty"`
	Result Raw    `cbor:"4,keyasint,omitempty"`
	Error  *Error `cbor:"5,keyasint,omitempty"`
	Push   string `cbor:"6,keyasint,omitempty"`
	// Key says which run, or which folder, a push is about.
	Key  string `cbor:"7,keyasint,omitempty"`
	Data Raw    `cbor:"8,keyasint,omitempty"`
}

// Pushes. Each topic push carries the whole new value, which replaces the
// one the frontend holds.
const (
	// PushEvents carries the []core.Event a run attached to published next,
	// in order. Text streamed while the link was busy comes joined.
	PushEvents = "events"
	// PushRun carries a RunState of an attached run whenever it changed.
	PushRun = "run"
	// PushRuns carries every run, []core.State, whenever one changed.
	PushRuns = "runs"
	// PushConfig carries a Config whenever the settings changed.
	PushConfig = "config"
	// PushWorkspace carries the Workspace of the folder in Key.
	PushWorkspace = "workspace"
	// PushSessions carries Sessions whenever the saved sessions changed.
	PushSessions = "sessions"
	// PushSetup carries a setup.Status whenever the setup moved on.
	PushSetup = "setup"
	// PushNotice carries a Notice: something that failed after the frontend
	// stopped waiting for it, such as a write it was told would be done.
	PushNotice = "notice"
)

// Methods.
const (
	Hello  = "hello"
	Ping   = "ping"
	Cancel = "cancel"
	// Stop ends the daemon, and every run with it. It is the one request a
	// daemon takes before hello, so a frontend of any version can stop it.
	Stop = "stop"

	// Subscribe starts the pushes of a topic; the result is its first value.
	Subscribe   = "subscribe"
	Unsubscribe = "unsubscribe"

	RunStart    = "run.start"
	RunAttach   = "run.attach"
	RunDetach   = "run.detach"
	RunSteer    = "run.steer"
	RunFollowUp = "run.follow_up"
	RunClear    = "run.clear_queue"
	RunAbort    = "run.abort"
	RunClose    = "run.close"
	RunPermit   = "run.permission"
	RunAnswer   = "run.ui"
	RunModel    = "run.model"
	RunUnpin    = "run.unpin"
	RunEffort   = "run.effort"
	// RunRestore starts a saved run again and attaches to it.
	RunRestore = "run.restore"
	RunRename  = "run.rename"
	// RunSteeringMode and RunFollowUpMode set how queued messages go.
	RunSteeringMode = "run.steering_mode"
	RunFollowUpMode = "run.follow_up_mode"
	// RunForget removes a saved run that is not going on.
	RunForget = "run.forget"

	ModelsList  = "models.list"
	ModelsQuota = "models.quota"

	ConfigSet           = "config.set"
	ConfigUnset         = "config.unset"
	ConfigSetChain      = "config.set_chain"
	ConfigResetChain    = "config.reset_chain"
	ConfigResetChains   = "config.reset_chains"
	ConfigCatalog       = "config.catalog"
	ConfigLogin         = "config.login"
	ConfigLogout        = "config.logout"
	ConfigOAuthStart    = "config.oauth.start"
	ConfigOAuthComplete = "config.oauth.complete"
	ConfigOAuthWait     = "config.oauth.wait"
	ConfigOAuthPick     = "config.oauth.pick"
	ConfigAgyToken      = "config.agy.token"
	ConfigAgyLogout     = "config.agy.logout"
	ConfigAgyUpdate     = "config.agy.update"
	ConfigSecretSet     = "config.secret.set"
	ConfigSecretDelete  = "config.secret.delete"
	ConfigModelsGet     = "config.models.get"
	ConfigModelsSet     = "config.models.set"

	MetricsSnapshot   = "metrics.snapshot"
	MetricsRun        = "metrics.run"
	MetricsSession    = "metrics.session"
	MetricsRunIDs     = "metrics.run_ids"
	MetricsSessionIDs = "metrics.session_ids"
	MetricsEvents     = "metrics.events"
	MetricsStored     = "metrics.stored"
	MetricsReadRun    = "metrics.read_run"

	SessionsCreate = "sessions.create"
	SessionsOpen   = "sessions.open"
	JournalWrite   = "journal.write"
	JournalClose   = "journal.close"

	FSFiles = "fs.files"

	// The setup is drawn from its topic. SetupStart takes a step, and
	// SetupAnswer answers the question it then has.
	SetupStart  = "setup.start"
	SetupAnswer = "setup.answer"
	// SetupLeave puts a step off, and SetupSkip says it is not wanted.
	SetupLeave = "setup.leave"
	SetupSkip  = "setup.skip"
	// SetupSeen says the user has been through it.
	SetupSeen = "setup.seen"

	// GitSignIn answers git's question for a password, and GitRefused says
	// one did not work. Only frontends of the daemon's machine may ask.
	GitSignIn  = "git.sign_in"
	GitRefused = "git.refused"
)

// Topics.
const (
	TopicRuns      = "runs"
	TopicConfig    = "config"
	TopicSessions  = "sessions"
	TopicWorkspace = "workspace"
	TopicSetup     = "setup"
)

// HelloParams opens a connection.
type HelloParams struct {
	Version int    `json:"version"`
	Client  string `json:"client"`
	// SSH is the frontend's SSH_CONNECTION, which tells where its user is
	// while it runs on the daemon's machine.
	SSH string `json:"ssh,omitempty"`
}

// HelloResult tells the frontend about the daemon. Local is true on a
// connection from this machine, where files can go by path.
type HelloResult struct {
	Version int `json:"version"`
	// Build is the daemon's release, such as v0.5.0.
	Build    string `json:"build,omitempty"`
	AgentDir string `json:"agentDir"`
	Home     string `json:"home"`
	Local    bool   `json:"local"`
}

type CancelParams struct {
	ID uint64 `json:"id"`
}

// TopicParams names a topic and, for a workspace, its folder.
type TopicParams struct {
	Topic string `json:"topic"`
	Key   string `json:"key,omitempty"`
}

// RunState is what a frontend answers questions about a run from.
// Checkpoint is left out while it did not change.
type RunState struct {
	State      core.State       `json:"state"`
	Checkpoint *core.Checkpoint `json:"checkpoint,omitempty"`
}

// Config is everything the settings pages show.
type Config struct {
	Settings  []settings.Entry          `json:"settings"`
	Chains    []settings.ConfigSlot     `json:"chains"`
	Providers []settings.ProviderStatus `json:"providers"`
	Stored    []string                  `json:"stored"`
	OAuth     []OAuthLogin              `json:"oauth"`
	Agy       AgyStatus                 `json:"agy"`
	// Secrets are the secrets set, each with a hint of its value that does
	// not give it away.
	Secrets map[string]string `json:"secrets,omitempty"`
	// Tailnet is where the daemon is on the tailnet; nil when it is not to be.
	Tailnet *Tailnet `json:"tailnet,omitempty"`
	// Errors are what could not be read, by part.
	Errors map[string]string `json:"errors,omitempty"`
}

// OAuthLogin is a way to sign in, without the doing of it.
type OAuthLogin struct {
	Name   string `json:"name"`
	Label  string `json:"label"`
	Todo   string `json:"todo"`
	Secret bool   `json:"secret"`
	// Returns says the provider's page can come back to the daemon by itself.
	Returns bool `json:"returns"`
}

// Tailnet is the daemon's place on the user's tailnet.
type Tailnet struct {
	Up bool `json:"up"`
	// Name is its full name there, and URL its web UI.
	Name string `json:"name,omitempty"`
	URL  string `json:"url,omitempty"`
	// LoginURL is where to sign it in while it is not up.
	LoginURL string `json:"loginUrl,omitempty"`
}

// SetupParams name a step, and answer its question.
type SetupParams struct {
	Step     string `json:"step"`
	Question string `json:"question,omitempty"`
	Value    string `json:"value,omitempty"`
}

// GitCredential is how git signs in to a host.
type GitCredential struct {
	Host       string `json:"host"`
	Repository string `json:"repository,omitempty"`
	User       string `json:"user,omitempty"`
	Password   string `json:"password,omitempty"`
}

// Port is where a daemon answers frontends of other machines.
const Port = 7879

type AgyStatus struct {
	Connected bool   `json:"connected"`
	Identity  string `json:"identity"`
}

// Workspace is what a frontend shows about the folder it works in.
type Workspace struct {
	Branch   string                 `json:"branch"`
	Skills   []core.SkillCommand    `json:"skills"`
	Sessions []settings.SessionInfo `json:"sessions"`
	// Runs are the saved runs of the folder that are not going on.
	Runs []core.StoredRun `json:"runs"`
}

// Sessions are the saved sessions and runs of every folder.
type Sessions struct {
	All  []settings.SessionInfo `json:"all"`
	Runs []core.StoredRun       `json:"runs"`
}

// MaxStoredRuns bounds the saved runs a topic carries, the latest first.
const MaxStoredRuns = 200

type Notice struct {
	Level   string `json:"level"`
	Message string `json:"message"`
}

// Task is a core.Task with what goes with it.
type Task struct {
	core.Task
	Images []llm.Image       `json:"images,omitempty"`
	Files  []core.Attachment `json:"files,omitempty"`
}

func NewTask(task core.Task) Task {
	return Task{Task: task, Images: task.Images, Files: task.Files}
}

func (t Task) Core() core.Task {
	task := t.Task
	task.Images, task.Files = t.Images, t.Files
	return task
}

type RunID struct {
	RunID string `json:"runId"`
}

// Stretch is how much of the text a run is streaming a frontend has: Len
// bytes of the chunks of Type in Session it got last.
type Stretch struct {
	Type    string `json:"type,omitempty"`
	Session string `json:"session,omitempty"`
	Len     int    `json:"len,omitempty"`
}

// Add counts event into the stretch.
func (s *Stretch) Add(event core.Event) {
	text, ok := ChunkText(event)
	if !ok {
		*s = Stretch{}
		return
	}
	if s.Type != event.Type || s.Session != event.SessionID {
		*s = Stretch{Type: event.Type, Session: event.SessionID}
	}
	s.Len += len(text)
}

// AttachParams asks for a run's events after Since, the last one the
// frontend has, and for the ones after to be pushed.
type AttachParams struct {
	RunID   string  `json:"runId"`
	Since   uint64  `json:"since,omitempty"`
	Stretch Stretch `json:"stretch,omitzero"`
}

// Attached is a run a frontend attached to: what it missed and where the
// run stands now.
type Attached struct {
	RunID  string       `json:"runId"`
	Events []core.Event `json:"events"`
	State  RunState     `json:"state"`
}

type InputParams struct {
	RunID  string            `json:"runId"`
	Text   string            `json:"text"`
	Images []llm.Image       `json:"images,omitempty"`
	Files  []core.Attachment `json:"files,omitempty"`
}

type PermitParams struct {
	RunID     string `json:"runId"`
	RequestID string `json:"requestId"`
	OptionID  string `json:"optionId"`
}

type AnswerParams struct {
	RunID string `json:"runId"`
	ID    string `json:"id"`
	Value string `json:"value"`
	OK    bool   `json:"ok"`
}

type ValueParams struct {
	RunID string `json:"runId,omitempty"`
	Value string `json:"value"`
}

type QuotaParams struct {
	Models []string `json:"models"`
	Fresh  bool     `json:"fresh"`
}

type KeyValue struct {
	Key   string `json:"key"`
	Value string `json:"value,omitempty"`
}

type ChainParams struct {
	Name string   `json:"name"`
	List []string `json:"list,omitempty"`
}

type OAuthParams struct {
	Name string `json:"name"`
	Code string `json:"code,omitempty"`
	// Choice is the account picked, by its place in SignedIn.Choices.
	Choice int `json:"choice,omitempty"`
}

// SignedIn is how a sign-in ended: an account, or the labels of several to
// pick one of with ConfigOAuthPick.
type SignedIn struct {
	Account string   `json:"account,omitempty"`
	Choices []string `json:"choices,omitempty"`
}

type ScopeParams struct {
	ID string `json:"id"`
}

type SessionCreate struct {
	Cwd     string   `json:"cwd"`
	AddDirs []string `json:"addDirs,omitempty"`
	Title   string   `json:"title"`
}

// JournalRef names a journal the daemon keeps for this connection.
type JournalRef struct {
	Journal uint64 `json:"journal"`
	Path    string `json:"path"`
	ID      string `json:"id"`
}

type SessionOpened struct {
	JournalRef
	Log settings.SessionLog `json:"log"`
}

// Journal writes.
const (
	JournalBlock      = "block"
	JournalCheckpoint = "checkpoint"
	JournalTurnStart  = "turn_start"
	JournalTurnEnd    = "turn_end"
	JournalName       = "name"
)

type JournalWriteParams struct {
	Journal uint64          `json:"journal"`
	Kind    string          `json:"kind"`
	Raw     json.RawMessage `json:"raw,omitempty"`
	Title   string          `json:"title,omitempty"`
}

type JournalCloseParams struct {
	Journal uint64 `json:"journal"`
	Clean   bool   `json:"clean"`
}

type PathParams struct {
	Path string `json:"path"`
}

// ChunkText is the text of a streamed chunk, whether its data is still a
// value or came over the wire.
func ChunkText(event core.Event) (string, bool) {
	if event.Type != string(agent.EventMessageChunk) && event.Type != string(agent.EventThoughtChunk) {
		return "", false
	}
	var block acp.ContentBlock
	switch data := event.Data.(type) {
	case agent.TextChunk:
		block = data.Content
	case Raw:
		var chunk agent.TextChunk
		if Unmarshal(data, &chunk) != nil {
			return "", false
		}
		block = chunk.Content
	default:
		return "", false
	}
	if block.Type != "text" || block.Text == "" {
		return "", false
	}
	return block.Text, true
}

// WithText is event, a streamed chunk, carrying text.
func WithText(event core.Event, text string) core.Event {
	event.Data = agent.TextChunk{Content: acp.TextBlock(text)}
	return event
}

// Error is a failed request. Code names the errors a frontend tells apart.
type Error struct {
	Code    string `json:"code,omitempty"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Message }

// Unwrap lets errors.Is find the error Code stands for.
func (e *Error) Unwrap() error { return codes[e.Code] }

var (
	// ErrGone is a folder or file that is not there any more.
	ErrGone = errors.New("gone")
	// ErrCanceled answers a request the frontend took back.
	ErrCanceled = errors.New("canceled")
	// ErrDisconnected answers a request the link dropped before its answer.
	ErrDisconnected = errors.New("the link to the daemon dropped")
	// ErrVersion answers a hello from a frontend of another version.
	ErrVersion = errors.New("the daemon speaks another version of the protocol")
)

var codes = map[string]error{
	"not_found":        core.ErrNotFound,
	"closed":           core.ErrClosed,
	"empty_task":       core.ErrEmptyTask,
	"no_primary_model": core.ErrNoPrimaryModel,
	"session_in_use":   settings.ErrSessionInUse,
	"gone":             ErrGone,
	"canceled":         ErrCanceled,
	"disconnected":     ErrDisconnected,
	"version":          ErrVersion,
}

// Fail turns err into an Error that keeps what the frontend tells apart.
func Fail(err error) *Error {
	out := &Error{Message: err.Error()}
	for code, known := range codes {
		if errors.Is(err, known) {
			out.Code = code
			break
		}
	}
	return out
}

// Missed is what of history a frontend still needs when it has every event
// up to since and have of the text that was streaming then. Text a run
// streamed is joined in its history, so the stretch the frontend has part of
// comes without that part.
func Missed(history []core.Event, since uint64, have Stretch) []core.Event {
	out := make([]core.Event, 0, len(history))
	first := true
	for _, event := range history {
		if event.Seq <= since {
			continue
		}
		if first {
			first = false
			if text, ok := ChunkText(event); ok && have.Len > 0 && event.Type == have.Type && event.SessionID == have.Session {
				if have.Len >= len(text) {
					continue
				}
				event = WithText(event, text[have.Len:])
			}
		}
		out = append(out, event)
	}
	return out
}

// Join merges the chunks of one stretch that follow each other in events,
// so a link that fell behind carries each stretch once.
func Join(events []core.Event) []core.Event {
	out := events[:0]
	for _, event := range events {
		if n := len(out); n > 0 {
			if next, ok := ChunkText(event); ok {
				last := out[n-1]
				if prev, ok := ChunkText(last); ok && last.Type == event.Type && last.SessionID == event.SessionID {
					joined := WithText(last, prev+next)
					joined.Seq = event.Seq
					out[n-1] = joined
					continue
				}
			}
		}
		out = append(out, event)
	}
	return out
}

// Event is a core.Event as it comes over the wire, its data still encoded:
// the frontend decodes it into its own types.
type Event struct {
	RunID     string    `json:"runId"`
	Type      string    `json:"type"`
	SessionID string    `json:"sessionId,omitempty"`
	Time      time.Time `json:"time"`
	Data      Raw       `json:"data,omitempty"`
	Seq       uint64    `json:"seq,omitempty"`
}

func (e Event) Core() core.Event {
	out := core.Event{RunID: e.RunID, Type: e.Type, SessionID: e.SessionID, Time: e.Time, Seq: e.Seq}
	if len(e.Data) > 0 {
		out.Data = e.Data
	}
	return out
}
