package views

import (
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/ui/primitives"
)

type Page struct {
	Title        string
	Active       string
	Repo         string
	AssetVersion string
	StreamURL    string
	RunID        string
	HasRun       bool
	Status       StatusView
	Tenant       bool
	Username     string
	Admin        bool
	Scripts      []string
	Styles       []string
}

type RunLink struct {
	ID       string
	Task     string
	Status   string
	Active   bool
	Started  time.Time
	Ended    time.Time
	Stopped  time.Time
	Duration string
	Anchor   string
}

func (l RunLink) StopAt() time.Time {
	if !l.Ended.IsZero() {
		return l.Ended
	}
	return l.Stopped
}

func (l RunLink) State() RunState {
	return StatusView{Status: l.Status, Ended: l.Ended, EndedOK: !l.Ended.IsZero()}.State()
}

type ModelOption struct {
	ID   string
	Name string
}

type Composer struct {
	RunID    string
	Live     bool
	Closable bool
	Text     string
	Mode     string
	Cwd      string
	AddDirs  string
	Model    string
	Effort   string
	Models   []ModelOption
	Started  bool
	Error    string
}

type UsageTotals struct {
	Used       int64
	Size       int64
	Prompt     int64
	Completion int64
}

type StatusView struct {
	RunID            string
	AggRunning       int
	AggWaiting       int
	Status           string
	Driver           string
	Stage            int
	StageName        string
	Mode             string
	Model            string
	Effort           string
	Queue            int
	Pending          int
	Closable         bool
	ToolCalls        int
	FailedToolCalls  int
	Errors           int
	ChecksPassed     int
	ChecksTotal      int
	ChecksKnown      bool
	Usage            UsageTotals
	Started          time.Time
	Ended            time.Time
	Stopped          time.Time
	EndedOK          bool
	Activity         string
	ActivityKind     string
	Stages           []StageMark
	StagesVisited    int
	Artifacts        []Artifact
	DiffAdded        int
	DiffRemoved      int
	Terminals        int
	PolicyViolations int
	LastMessage      string
}

type StageMark struct {
	Label string
	State string
}

type Artifact struct {
	Label string
	Path  string
	Href  string
}

type Chrome struct {
	RunID      string
	Task       string
	Status     StatusView
	Panes      Panes
	PanesStamp uint64
}

func ArtifactHref(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if index := strings.Index(value, "/runs/"); index >= 0 {
		return "/workflow/file?path=" + url.QueryEscape(value[index+1:])
	}
	if strings.HasPrefix(value, "runs/") {
		return "/workflow/file?path=" + url.QueryEscape(value)
	}
	return ""
}

func ArtifactLabel(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "Artifact"
	}
	trimmed := strings.TrimSuffix(value, "/")
	base := path.Base(trimmed)
	if base == "." || base == "/" || base == "" {
		return value
	}
	return base
}

const (
	StateRunning   = "running"
	StateWaiting   = "waiting"
	StateIdle      = "idle"
	StateCompleted = "completed"
	StateFailed    = "failed"
)

type RunState struct {
	Key       string
	Label     string
	DotClass  string
	TextClass string
	Badge     primitives.BadgeVariant
	Pulse     bool
}

var runStates = map[string]RunState{
	StateRunning: {
		Key:       StateRunning,
		Label:     "RUNNING",
		DotClass:  "bg-endfield-volt",
		TextClass: "ef-accent-on",
		Badge:     primitives.BadgeNumeric,
		Pulse:     true,
	},
	StateWaiting: {
		Key:       StateWaiting,
		Label:     "WAITING",
		DotClass:  "bg-warning",
		TextClass: "ef-warning-on",
		Badge:     primitives.BadgeStatus,
		Pulse:     true,
	},
	StateIdle: {
		Key:       StateIdle,
		Label:     "IDLE",
		DotClass:  "bg-light-outline dark:bg-dark-outline",
		TextClass: "text-light-on-surface-variant dark:text-dark-on-surface-variant",
		Badge:     primitives.BadgeStatus,
	},
	StateCompleted: {
		Key:       StateCompleted,
		Label:     "COMPLETED",
		DotClass:  "bg-success",
		TextClass: "text-success",
		Badge:     primitives.BadgeSuccess,
	},
	StateFailed: {
		Key:       StateFailed,
		Label:     "FAILED",
		DotClass:  "bg-light-error dark:bg-dark-error",
		TextClass: "text-light-error dark:text-dark-error",
		Badge:     primitives.BadgeError,
	},
}

func ActivityState(kind string) RunState {
	switch kind {
	case StateFailed:
		return runStates[StateFailed]
	case StateCompleted:
		return runStates[StateCompleted]
	case StateWaiting:
		return runStates[StateWaiting]
	case StateIdle:
		return runStates[StateIdle]
	default:
		return runStates[StateRunning]
	}
}

func (s StatusView) ActivityState() RunState {
	return ActivityState(s.ActivityKind)
}

func (s StatusView) State() RunState {
	if s.EndedOK || s.Status == "closed" {
		if s.Status == StateFailed {
			return runStates[StateFailed]
		}
		return runStates[StateCompleted]
	}
	switch s.Status {
	case StateRunning:
		if s.Pending > 0 {
			return runStates[StateWaiting]
		}
		return runStates[StateRunning]
	case StateFailed:
		return runStates[StateFailed]
	case StateIdle:
		if s.Pending > 0 {
			return runStates[StateWaiting]
		}
		return runStates[StateIdle]
	case StateWaiting, "pending":
		return runStates[StateWaiting]
	case StateCompleted, "done":
		return runStates[StateCompleted]
	default:
		return runStates[StateIdle]
	}
}

func (s StatusView) IsRunning() bool {
	return s.State().Key == StateRunning
}

func (s StatusView) Live() bool {
	if s.EndedOK {
		return false
	}
	switch s.Status {
	case "closed", StateFailed:
		return false
	}
	return true
}

func (s StatusView) CanAbort() bool {
	if !s.Live() {
		return false
	}
	if s.IsRunning() {
		return true
	}
	return s.State().Key == StateWaiting
}

func (s StatusView) Duration() time.Duration {
	if s.Started.IsZero() {
		return 0
	}
	end := s.StopAt()
	if end.IsZero() {
		end = time.Now()
	}
	return end.Sub(s.Started)
}

func (s StatusView) StopAt() time.Time {
	if !s.Ended.IsZero() {
		return s.Ended
	}
	return s.Stopped
}

func (s StatusView) DurationLabel() string {
	return FormatDuration(s.Duration())
}

func FormatDuration(d time.Duration) string {
	if d <= 0 {
		return "—"
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		minutes := int(d / time.Minute)
		seconds := int((d % time.Minute) / time.Second)
		return fmt.Sprintf("%dm %ds", minutes, seconds)
	}
	hours := int(d / time.Hour)
	minutes := int((d % time.Hour) / time.Minute)
	return fmt.Sprintf("%dh %dm", hours, minutes)
}

func CwdLabel(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "Choose folder"
	}
	base := path.Base(value)
	if base == "." || base == ".." || base == string(filepath.Separator) {
		return value
	}
	return base
}

func StatusOptions() []string {
	return []string{StateRunning, StateWaiting, StateIdle, StateCompleted, StateFailed}
}

func JoinList(values []string) string {
	return strings.Join(values, ", ")
}

func FormatInt(value int) string {
	return strconv.Itoa(value)
}

func (s StatusView) ModeLabel() string {
	return fallback(s.Mode, "—")
}

func (s StatusView) ModelLabel() string {
	return fallback(s.Model, "—")
}

func (s StatusView) EffortLabel() string {
	return fallback(s.Effort, "—")
}

func (s StatusView) QueueLabel() string {
	return strconv.Itoa(s.Queue)
}

func (s StatusView) TotalTokensLabel() string {
	sum := s.Usage.Prompt + s.Usage.Completion
	if sum <= 0 {
		return "—"
	}
	return FormatTokens(sum)
}

func DurationAttrs(started, ended time.Time) templ.Attributes {
	attrs := templ.Attributes{}
	if !started.IsZero() {
		attrs["data-started"] = started.UTC().Format(time.RFC3339Nano)
	}
	if !ended.IsZero() {
		attrs["data-ended"] = ended.UTC().Format(time.RFC3339Nano)
	}
	return attrs
}

func (s StatusView) ContextLabel() string {
	if s.Usage.Size <= 0 {
		return "—"
	}
	return FormatTokens(s.Usage.Used) + " / " + FormatTokens(s.Usage.Size)
}

func FormatTokens(value int64) string {
	if value <= 0 {
		return "0"
	}
	if value >= 1000000 {
		return fmt.Sprintf("%.1fM", float64(value)/1000000)
	}
	if value >= 1000 {
		return fmt.Sprintf("%.1fK", float64(value)/1000)
	}
	return fmt.Sprintf("%d", value)
}

type DiffLine struct {
	Op   string
	Old  int
	New  int
	Text string
}

type FileDiff struct {
	Path  string
	Added bool
	Lines []DiffLine
}

type ToolView struct {
	ID        string
	Name      string
	Kind      string
	Status    string
	Title     string
	Locations []string
	Diffs     []FileDiff
	Command   string
	Input     string
	Output    string
	Summary   string
}

type PermissionOption struct {
	ID   string
	Name string
	Kind string
}

type PermissionCard struct {
	ItemID     string
	RequestID  string
	Title      string
	Tool       string
	Options    []PermissionOption
	Resolved   bool
	Cancelled  bool
	Expired    bool
	OptionID   string
	OptionKind string
}

func (p *PermissionCard) Resolve(optionID string, cancelled bool) {
	p.Resolved = true
	p.Cancelled = cancelled
	p.Expired = false
	p.OptionID = optionID
	p.OptionKind = ""
	for _, option := range p.Options {
		if option.ID == optionID {
			p.OptionKind = option.Kind
			break
		}
	}
}

type UIRequestCard struct {
	ItemID    string
	RequestID string
	Kind      string
	Title     string
	Content   string
	Options   []string
	Resolved  bool
	Cancelled bool
	Expired   bool
	Value     string
}

type CheckView struct {
	Stage    string
	Scope    string
	Checks   []string
	Finished bool
	Passed   int
	Failed   int
	New      int
	Unknown  int
	Fixed    int
	Flaky    int
}

type PlanEntry struct {
	Status   string
	Content  string
	Priority string
}

type StreamItem struct {
	ID         string
	Kind       string
	Index      int
	Updated    uint64
	Time       time.Time
	Started    time.Time
	Session    string
	StageName  string
	Streaming  bool
	Mode       string
	Text       string
	Level      string
	Meta       string
	Lines      []string
	Plan       []PlanEntry
	Tool       *ToolView
	Permission *PermissionCard
	UI         *UIRequestCard
	Check      *CheckView
}

type FileLink struct {
	Path   string
	Name   string
	Dir    string
	Status string
	Class  string
	ToolID string
}

type Workspace struct {
	RunID    string
	Task     string
	Status   StatusView
	Chrome   Chrome
	Items    []StreamItem
	Seq      uint64
	N        int
	Runs     []RunLink
	Composer Composer
}

func (s StatusView) ActivityLabel() string {
	return fallback(s.Activity, "Working…")
}

func (s StatusView) StageTitle() string {
	name := strings.TrimSpace(s.StageName)
	if name == "" {
		return "—"
	}
	return strings.ToUpper(name[:1]) + name[1:]
}

func (s StatusView) TokensLabel() string {
	return FormatTokens(s.Usage.Prompt) + " / " + FormatTokens(s.Usage.Completion)
}

func (s StatusView) ModifiedLabel() string {
	return "+" + strconv.Itoa(s.DiffAdded) + " −" + strconv.Itoa(s.DiffRemoved)
}

func (s StatusView) StageTrail() string {
	labels := make([]string, 0, len(s.Stages))
	for _, stage := range s.Stages {
		if stage.State == "pending" {
			continue
		}
		labels = append(labels, stage.Label)
	}
	if len(labels) == 0 {
		return "—"
	}
	return strings.Join(labels, " · ")
}

func (s StatusView) ChecksLabel() string {
	if !s.ChecksKnown || s.ChecksTotal == 0 {
		return "—"
	}
	return strconv.Itoa(s.ChecksPassed) + "/" + strconv.Itoa(s.ChecksTotal)
}

func (w Workspace) Diffs() []FileDiff {
	out := []FileDiff{}
	for _, it := range w.Items {
		if it.Tool == nil {
			continue
		}
		out = append(out, it.Tool.Diffs...)
	}
	return out
}

func (w Workspace) Terminals() []ToolView {
	out := []ToolView{}
	for _, it := range w.Items {
		if it.Tool == nil {
			continue
		}
		if it.Tool.Kind == "execute" || it.Tool.Command != "" || it.Tool.Output != "" {
			out = append(out, *it.Tool)
		}
	}
	return out
}

type Panes struct {
	Files     []FileLink
	Terminals []ToolView
	Checks    []CheckView
	Diffs     []FileDiff
}

func (w Workspace) Panes() Panes {
	return Panes{
		Files:     w.Files(),
		Terminals: w.Terminals(),
		Checks:    w.Checks(),
		Diffs:     w.Diffs(),
	}
}

func (w Workspace) Checks() []CheckView {
	out := []CheckView{}
	for _, it := range w.Items {
		if it.Check != nil {
			out = append(out, *it.Check)
		}
	}
	return out
}

func (w Workspace) Files() []FileLink {
	out := []FileLink{}
	seen := map[string]int{}
	add := func(path, toolID string) {
		if strings.TrimSpace(path) == "" {
			return
		}
		if _, ok := seen[path]; ok {
			return
		}
		seen[path] = len(out)
		out = append(out, FileLink{Path: path, Name: BaseName(path), Dir: DirName(path), Status: "M", Class: "m", ToolID: toolID})
	}
	for _, it := range w.Items {
		if it.Tool == nil {
			continue
		}
		for _, diff := range it.Tool.Diffs {
			if strings.TrimSpace(diff.Path) == "" {
				continue
			}
			if index, ok := seen[diff.Path]; ok {
				if diff.Added {
					out[index].Status = "A"
					out[index].Class = "a"
				}
				continue
			}
			status, class := "M", "m"
			if diff.Added {
				status, class = "A", "a"
			}
			seen[diff.Path] = len(out)
			out = append(out, FileLink{Path: diff.Path, Name: BaseName(diff.Path), Dir: DirName(diff.Path), Status: status, Class: class, ToolID: it.Tool.ID})
		}
		for _, location := range it.Tool.Locations {
			add(strings.SplitN(location, ":", 2)[0], it.Tool.ID)
		}
	}
	return out
}

func BreakPath(value string) templ.Component {
	escaped := html.EscapeString(value)
	return templ.Raw(strings.ReplaceAll(escaped, "/", "/<wbr>"))
}

func BaseName(value string) string {
	return path.Base(strings.TrimSpace(value))
}

func DirName(value string) string {
	dir := path.Dir(strings.TrimSpace(value))
	if dir == "." || dir == "/" {
		return ""
	}
	return dir
}

func fallback(value, other string) string {
	if strings.TrimSpace(value) != "" {
		return value
	}
	return other
}

func Truncate(value string, limit int) string {
	if limit <= 0 || len(value) <= limit {
		return value
	}
	return value[:limit] + "…"
}

func ToolKindLabel(kind, name, title string) string {
	if kind != "" && kind != "other" {
		return kind
	}
	return fallback(name, fallback(title, "tool"))
}

func ShortTask(value string) string {
	value = strings.Join(strings.Fields(value), " ")
	if len(value) <= 48 {
		return value
	}
	return value[:47] + "…"
}

type WorkflowRun struct {
	ID        string
	Task      string
	Stage     string
	Flags     []string
	Updated   string
	Files     int
	HasState  bool
	Completed bool
	Paused    bool
	Cancelled bool
	Outcome   string
}

func (r WorkflowRun) FlagsLabel() string {
	if len(r.Flags) == 0 {
		return "—"
	}
	return strings.Join(r.Flags, " · ")
}

type WorkflowFile struct {
	Key     string
	Name    string
	Dir     string
	Size    int64
	Mode    string
	Updated string
}

func (f WorkflowFile) SizeLabel() string {
	return FormatBytes(f.Size)
}

type WorkflowPage struct {
	Page
	AgentDir  string
	Error     string
	Runs      []WorkflowRun
	Contracts []WorkflowFile
	HasRuns   bool
}

type WorkflowRunPage struct {
	Page
	Run            WorkflowRun
	Files          []WorkflowFile
	KnowledgeFiles []WorkflowFile
	StateJSON      string
	StateOK        bool
	Error          string
	Knowledge      bool
}

type WorkflowFilePage struct {
	Page
	Key      string
	Name     string
	Dir      string
	Size     string
	Mode     string
	Updated  string
	Content  string
	Binary   bool
	IsDir    bool
	Entries  []WorkflowFile
	BackHref string
	BackText string
	Error    string
}

func FormatBytes(value int64) string {
	if value < 0 {
		return "—"
	}
	switch {
	case value >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(value)/(1<<20))
	case value >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(value)/(1<<10))
	default:
		return strconv.FormatInt(value, 10) + " B"
	}
}

func FirstLine(value string) string {
	for line := range strings.SplitSeq(value, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			return line
		}
	}
	return ""
}

type RunSummary struct {
	ID        string
	Task      string
	Driver    string
	Model     string
	Tokens    string
	State     RunState
	Started   string
	StartedAt time.Time
	EndedAt   time.Time
	Duration  string
	Active    bool
}

type HistoryPage struct {
	Page
	Banner  string
	Runs    []RunSummary
	Metrics []Metric
	Filter  string
	Trace   *TracePage
	HasRuns bool
}

type FlowListPage struct {
	Page
	Banner string
	Runs   []RunSummary
}

type FlowPage struct {
	Page
	RunID        string
	Task         string
	Driver       string
	Model        string
	Duration     string
	State        RunState
	Live         bool
	SnapshotURL  string
	StreamURL    string
	TraceURL     string
	WorkspaceURL string
	StartedAt    time.Time
	EndedAt      time.Time
}

type Metric struct {
	Label string
	Value string
	Side  string
	OK    bool
}

type TraceEvent struct {
	Index   int
	Type    string
	Time    string
	Summary string
	JSON    string
}

type TracePage struct {
	RunID     string
	Task      string
	Driver    string
	Model     string
	State     RunState
	Duration  string
	StartedAt time.Time
	EndedAt   time.Time
	Events    []TraceEvent
	Types     []string
	Filter    string
	Truncated int
	Total     int
}

type ConfigPage struct {
	Page
	Driver         string
	AgentDir       string
	DefaultModel   string
	DefaultEffort  string
	DefaultCwd     string
	AddDirs        []string
	PermissionWait string
	CancelGrace    string
	Models         []ModelOption
	RoutingJSON    string
	RoutingOK      bool
	PolicyCount    int
	Tools          []string
	ToolsKnown     bool
	SettingsOn     bool
	Writable       bool
	Groups         []ConfigGroup
	Skills         []ConfigEntry
	Secrets        []ConfigSecret
	ModelForm      ConfigModelForm
	Assignments    AssignmentsCard
	Restart        ConfigRestart
	AntigravityOn  bool
	Antigravity    ConfigAntigravity
	Quick          ConfigQuickCard
}

type ConfigGroup struct {
	ID          string
	Title       string
	Description string
	Entries     []ConfigEntry
}

type ConfigEntry struct {
	Key      string
	Value    string
	Source   string
	Apply    string
	Kind     string
	Doc      string
	Default  string
	Enum     []string
	Flag     bool
	Writable bool
}

type ConfigRestart struct {
	Keys      []string
	CanSubmit bool
	Supported bool
	Tenant    bool
}

type ConfigAntigravity struct {
	Writable       bool
	SignedIn       bool
	Updated        string
	Email          string
	LoginAvailable bool
	Unavailable    bool
	Error          string
}

type ConfigQuickCard struct {
	Writable   bool
	Presets    []primitives.SelectOption
	Fields     ConfigQuickFieldSet
	Result     ConfigQuickOutcome
	DriverHint string
	Error      string
}

type ConfigQuickFieldSet struct {
	Preset  string
	Label   string
	Custom  bool
	Key     ConfigQuickField
	Name    ConfigQuickField
	BaseURL ConfigQuickField
	Error   string
}

type ConfigQuickField struct {
	ID          string
	Label       string
	Name        string
	Type        string
	Value       string
	Placeholder string
	Hint        string
	Link        string
	LinkText    string
}

type ConfigQuickOutcome struct {
	OK      bool
	Message string
	Models  []primitives.SelectOption
	Default bool
}

type ConfigSecret struct {
	Name     string
	Hint     string
	Set      bool
	Writable bool
	Error    string
}

type ConfigModelForm struct {
	Writable         bool
	DriverOptions    []primitives.SelectOption
	HideAPIKeyEnv    bool
	Error            string
	Saved            bool
	RawMode          bool
	RawDoc           string
	Models           []ModelOption
	Roles            []ConfigRoleChain
	Exclude          []ConfigProviderToggle
	Providers        []ConfigProviderRow
	ProviderTemplate ConfigProviderRow
	Builtins         []ConfigProviderRef
	MaxTokens        []ConfigLimitRow
	ContextWindows   []ConfigLimitRow
	SkillsMode       string
	SkillsMax        string
	EvidenceEnabled  string
	EvidenceGate     string
	EvidenceCoverage bool
	EvidencePrecise  bool
	EvidenceMaxCheck string
	EvidencePreExec  string
	ShellGuardMode   string
	FastMode         string
	FastRedStage     string
	FastAutoTune     bool
	FastYellowTokens string
	FastRedTokens    string
	FastYellowTurns  string
	FastRedTurns     string
	FastSpendBudget  string
	FastDefaults     ConfigFastDefaults
	PresetsJSON      string
	Driver           string
}

type ConfigRoleChain struct {
	Name  string
	Chain []string
}

type ConfigProviderRow struct {
	Token      string
	Name       string
	BaseURL    string
	APIKeyEnv  string
	JSONSchema bool
	Tools      bool
}

type ConfigProviderRef struct {
	Name      string
	BaseURL   string
	APIKeyEnv string
}

type ConfigProviderToggle struct {
	Name     string
	Excluded bool
}

type ConfigLimitRow struct {
	Token string
	Key   string
	Value string
}

type ConfigFastDefaults struct {
	YellowTokens string
	RedTokens    string
	YellowTurns  string
	RedTurns     string
	SpendBudget  string
}

type AssignmentsCard struct {
	Slots    []AssignmentsSlot
	Listings []ProviderListingNote
	Legacy   string
	Writable bool
	Error    string
	Saved    bool
	Dirty    bool
}

type ProviderListingNote struct {
	Label string
	Count int
	Err   string
}

type AssignmentsSlot struct {
	Name  string
	Label string
	Hint  string
	Stage bool
	Rows  []AssignmentsRow
}

type AssignmentsRow struct {
	Position int
	Key      string
	Runnable bool
	Reason   string
	CanUp    bool
	CanDown  bool
}

type AssignmentModel struct {
	Key   string
	Label string
}

type AssignmentSlotSpec struct {
	Name  string
	Label string
	Hint  string
	Stage bool
}

func AssignmentSlotSpecs() []AssignmentSlotSpec {
	return []AssignmentSlotSpec{
		{Name: modelconfig.StageResearch, Label: "Research", Hint: "The research stage runs this list in order.", Stage: true},
		{Name: modelconfig.StageDesign, Label: "Design", Hint: "The design stage runs this list in order.", Stage: true},
		{Name: modelconfig.StagePlan, Label: "Plan", Hint: "The plan stage runs this list in order.", Stage: true},
		{Name: modelconfig.StageExecute, Label: "Execute", Hint: "The execute stage runs this list in order.", Stage: true},
		{Name: role.Primary.String(), Label: "Primary (fallback for stages)", Hint: "Used by stages without their own list, and by the primary worker role."},
		{Name: role.Scout.String(), Label: "Scout", Hint: "Used by the discover stage in the worker."},
		{Name: role.Reviewer.String(), Label: "Reviewer", Hint: "Used by the review stage in the worker."},
		{Name: role.Implementer.String(), Label: "Implementer", Hint: "Used by execute and implement in the worker."},
		{Name: role.Compactor.String(), Label: "Compactor", Hint: "Summarizes long runs when the context fills up."},
		{Name: role.Classifier.String(), Label: "Classifier (scope check)", Hint: "Judges whether a turn stays inside the stage contract."},
	}
}

func AssignmentSlotNames() []string {
	specs := AssignmentSlotSpecs()
	out := make([]string, 0, len(specs))
	for _, spec := range specs {
		out = append(out, spec.Name)
	}
	return out
}

func KnownAssignmentSlot(name string) bool {
	return slices.Contains(AssignmentSlotNames(), strings.TrimSpace(name))
}

func AssignmentEditURL(slot, op string, index int) string {
	return "/config/models/assignments/edit?slot=" + url.QueryEscape(slot) + "&op=" + url.QueryEscape(op) + "&index=" + strconv.Itoa(index)
}

func AssignmentOptionsURL(slot string) string {
	return "/config/models/assignments/options?slot=" + url.QueryEscape(slot)
}

func AssignmentPosition(position int) string {
	return strconv.Itoa(position) + "."
}

const ConfigModelRowPlaceholder = "__ROW__"

func ConfigModelTextareaAttrs(writable bool) templ.Attributes {
	attrs := templ.Attributes{"spellcheck": "false", "autocomplete": "off"}
	if !writable {
		attrs["disabled"] = true
	}
	return attrs
}

func ConfigModelBuiltins() []ConfigProviderRef {
	builtins := modelconfig.BuiltinProviders()
	names := make([]string, 0, len(builtins))
	for name := range builtins {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]ConfigProviderRef, 0, len(names))
	for _, name := range names {
		provider := builtins[name]
		out = append(out, ConfigProviderRef{Name: name, BaseURL: provider.BaseURL, APIKeyEnv: provider.APIKeyEnv})
	}
	return out
}

func ConfigModelSelectAttrs(writable bool) templ.Attributes {
	if writable {
		return templ.Attributes{}
	}
	return templ.Attributes{"disabled": true}
}

func ConfigModelValueAttrs(value string, writable bool) templ.Attributes {
	attrs := templ.Attributes{"value": value}
	if !writable {
		attrs["disabled"] = true
	}
	return attrs
}

func ConfigTextOptions(current, emptyLabel string, values [][2]string) []primitives.SelectOption {
	options := []primitives.SelectOption{{Value: "", Label: emptyLabel, Selected: current == ""}}
	known := false
	for _, pair := range values {
		if pair[0] == current {
			known = true
		}
		options = append(options, primitives.SelectOption{Value: pair[0], Label: pair[1], Selected: pair[0] == current})
	}
	if current != "" && !known {
		options = append(options, primitives.SelectOption{Value: current, Label: current + " (stored)", Selected: true})
	}
	return options
}

func ConfigModelDriverOptions(current string) []primitives.SelectOption {
	return ConfigTextOptions(current, "default (auto)", [][2]string{{"agy", "agy"}, {"acp", "acp"}, {"api", "api"}})
}

func ConfigSkillsModeOptions(current string) []primitives.SelectOption {
	return ConfigTextOptions(current, "default (auto)", [][2]string{{"auto", "Auto"}, {"lexical", "Lexical"}, {"off", "Off"}})
}

func ConfigGateOptions(current, emptyLabel string) []primitives.SelectOption {
	return ConfigTextOptions(current, emptyLabel, [][2]string{{"strict", "Strict"}, {"warn", "Warn"}, {"off", "Off"}})
}

func ConfigTriStateOptions(current, emptyLabel string) []primitives.SelectOption {
	return ConfigTextOptions(current, emptyLabel, [][2]string{{"true", "Enabled"}, {"false", "Disabled"}})
}

func ConfigFastModeOptions(current string) []primitives.SelectOption {
	return ConfigTextOptions(current, "default (enforce)", [][2]string{{"enforce", "Enforce"}, {"warn", "Warn"}, {"off", "Off"}})
}

func ConfigFastStageOptions(current string) []primitives.SelectOption {
	return ConfigTextOptions(current, "default (design)", [][2]string{{"design", "Design"}, {"plan", "Plan"}})
}

func ConfigKeyID(key string) string {
	return strings.ReplaceAll(key, ".", "-")
}

func ConfigEntryHint(entry ConfigEntry) string {
	hint := strings.TrimSpace(entry.Doc)
	if entry.Kind == "duration" {
		return strings.TrimSpace(hint + " Go duration such as 30s or 2m.")
	}
	return hint
}

var configLabels = map[string]string{
	"driver":                   "Driver",
	"driver.command":           "Driver command",
	"agy.path":                 "agy binary path",
	"default.effort":           "Default effort",
	"permission.timeout":       "Permission timeout",
	"cancel.grace":             "Cancel grace",
	"add_dirs":                 "Additional directories",
	"fs.advertise":             "Advertise filesystem tools",
	"log.level":                "Log level",
	"web.addr":                 "Listen address",
	"web.max_runs":             "Maximum concurrent runs",
	"web.remote_config_writes": "Remote config writes",
	"skills.roots":             "Skill roots",
	"skills.enabled":           "Enabled skills",
}

func ConfigEntryLabel(key string) string {
	if label, ok := configLabels[key]; ok {
		return label
	}
	return key
}

func ConfigFormID(key string) string {
	return "setting-" + ConfigKeyID(key)
}

func ConfigInputID(key string) string {
	return "setting-value-" + ConfigKeyID(key)
}

func ConfigFormTarget(entry ConfigEntry) string {
	if entry.Key == "driver" {
		return "#config-group-driver"
	}
	return "closest form"
}

func ConfigFormTrigger(entry ConfigEntry) string {
	if entry.Kind == "enum" {
		return "change"
	}
	return "submit"
}

func ConfigSettingControlSwitch(entry ConfigEntry) primitives.SwitchProps {
	return primitives.SwitchProps{Title: "", Description: ConfigSwitchDescription(entry), Checked: ConfigBoolValue(entry), Attributes: ConfigSwitchAttrs(entry)}
}

func ConfigShowSave(entry ConfigEntry) bool {
	return entry.Kind != "bool" && entry.Kind != "enum"
}

func ConfigBoolValue(entry ConfigEntry) bool {
	return entry.Value == "true"
}

func ConfigDefaultText(entry ConfigEntry) string {
	value := strings.TrimSpace(entry.Default)
	if value == "" {
		return "default: none"
	}
	return "default: " + value
}

func ConfigEnumOptions(entry ConfigEntry) []primitives.SelectOption {
	options := make([]primitives.SelectOption, 0, len(entry.Enum))
	for _, value := range entry.Enum {
		options = append(options, primitives.SelectOption{Value: value, Label: value, Selected: value == entry.Value})
	}
	return options
}

func ConfigEffortOptions(current string) []primitives.SelectOption {
	options := []primitives.SelectOption{{Value: "", Label: "Driver default", Selected: current == ""}}
	known := false
	for _, level := range []string{"low", "medium", "high"} {
		if level == current {
			known = true
		}
		options = append(options, primitives.SelectOption{Value: level, Label: strings.ToUpper(level[:1]) + level[1:], Selected: current == level})
	}
	if current != "" && !known {
		options = append(options, primitives.SelectOption{Value: current, Label: current + " (stored)", Selected: true})
	}
	return options
}

func ConfigSwitchDescription(entry ConfigEntry) string {
	if ConfigBoolValue(entry) {
		return "Enabled"
	}
	return "Disabled"
}

func ConfigListItems(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	var items []string
	if err := json.Unmarshal([]byte(trimmed), &items); err != nil {
		return []string{trimmed}
	}
	return items
}

func ConfigInputType(entry ConfigEntry) string {
	if entry.Kind == "int" {
		return "number"
	}
	return "text"
}

func ConfigInputPlaceholder(entry ConfigEntry) string {
	switch entry.Kind {
	case "duration":
		return "30s, 2m, 1h"
	case "int":
		return "0"
	default:
		return ""
	}
}

func ConfigInputAttrs(entry ConfigEntry) templ.Attributes {
	attrs := templ.Attributes{}
	if entry.Kind == "int" {
		attrs["min"] = "0"
		attrs["step"] = "1"
	}
	return attrs
}

func ConfigSelectAttrs(entry ConfigEntry) templ.Attributes {
	attrs := templ.Attributes{}
	if !entry.Writable {
		attrs["disabled"] = true
	}
	return attrs
}

func ConfigSwitchAttrs(entry ConfigEntry) templ.Attributes {
	attrs := templ.Attributes{
		"aria-label":            ConfigEntryLabel(entry.Key),
		"data-ui-switch-input":  ConfigInputID(entry.Key),
		"data-ui-switch-submit": ConfigFormID(entry.Key),
	}
	if !entry.Writable {
		attrs["disabled"] = true
		delete(attrs, "data-ui-switch-submit")
	}
	return attrs
}

func (r ConfigRestart) ConfirmText() string {
	if r.Tenant {
		return "Restart your workspace? Every live run in it will be stopped."
	}
	return "Restart endmin-web? Every live run will be stopped."
}

func (r ConfigRestart) ConfirmLabel() string {
	if r.Tenant {
		return "Restart workspace"
	}
	return "Restart endmin-web"
}

func (r ConfigRestart) ApplyHint() string {
	if r.Tenant {
		return "Restart your workspace to apply."
	}
	return "Restart endmin-web to apply."
}

func (r ConfigRestart) Summary() string {
	switch len(r.Keys) {
	case 0:
		return ""
	case 1:
		return "1 setting changed and needs a restart: " + r.Keys[0]
	default:
		return strconv.Itoa(len(r.Keys)) + " settings changed and need a restart: " + strings.Join(r.Keys, ", ")
	}
}
