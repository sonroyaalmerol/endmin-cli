package views

import (
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"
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
}

type RunLink struct {
	ID       string
	Task     string
	Status   string
	Active   bool
	Started  time.Time
	Duration string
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
}

type UsageTotals struct {
	Used       int64
	Size       int64
	Prompt     int64
	Completion int64
}

type StatusView struct {
	RunID           string
	Status          string
	Driver          string
	Stage           int
	StageName       string
	Mode            string
	Model           string
	Effort          string
	Queue           int
	Pending         int
	Closable        bool
	ToolCalls       int
	FailedToolCalls int
	Errors          int
	ChecksPassed    int
	ChecksTotal     int
	ChecksKnown     bool
	Usage           UsageTotals
	Started         time.Time
	Ended           time.Time
	EndedOK         bool
}

func (s StatusView) StatusLabel() string {
	if strings.TrimSpace(s.Status) == "" {
		return "IDLE"
	}
	return strings.ToUpper(s.Status)
}

func (s StatusView) Live() bool {
	return s.Status == "running" || s.Status == "idle"
}

func (s StatusView) Duration() time.Duration {
	if s.Started.IsZero() {
		return 0
	}
	end := s.Ended
	if end.IsZero() {
		end = time.Now()
	}
	return end.Sub(s.Started)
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
		return fmt.Sprintf("%.2fs", d.Seconds())
	}
	minutes := int(d / time.Minute)
	seconds := int((d % time.Minute) / time.Second)
	return fmt.Sprintf("%dm %ds", minutes, seconds)
}

func StatusOptions() []string {
	return []string{"running", "idle", "failed", "closed"}
}

func JoinList(values []string) string {
	return strings.Join(values, ", ")
}

func FormatInt(value int) string {
	return strconv.Itoa(value)
}

func (s StatusView) ContextLabel() string {
	if s.Usage.Size <= 0 {
		return "—"
	}
	return FormatTokens(s.Usage.Used) + " / " + FormatTokens(s.Usage.Size)
}

func (s StatusView) TestsLabel() string {
	if !s.ChecksKnown || s.ChecksTotal == 0 {
		return "—"
	}
	return fmt.Sprintf("%d/%d PASS", s.ChecksPassed, s.ChecksTotal)
}

func (s StatusView) TestsOK() bool {
	return s.ChecksKnown && s.ChecksTotal > 0 && s.ChecksPassed == s.ChecksTotal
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

type StreamItem struct {
	ID         string
	Kind       string
	Index      int
	Updated    uint64
	Time       time.Time
	Mode       string
	Text       string
	Level      string
	Meta       string
	Lines      []string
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
	Items    []StreamItem
	Seq      uint64
	N        int
	Runs     []RunLink
	Live     bool
	Composer Composer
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
	DiffCount int
}

func (w Workspace) Panes() Panes {
	return Panes{
		Files:     w.Files(),
		Terminals: w.Terminals(),
		Checks:    w.Checks(),
		DiffCount: len(w.Diffs()),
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

func Collapsible(text string) (summary string, lines int, long bool) {
	if text == "" {
		return "", 0, false
	}
	lines = strings.Count(text, "\n") + 1
	long = lines > 12 || len(text) > 1200
	summary = Truncate(FirstLine(text), 120)
	if summary == "" {
		summary = "Expand"
	}
	return summary, lines, long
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
	Run       WorkflowRun
	Files     []WorkflowFile
	StateJSON string
	StateOK   bool
	Error     string
	Knowledge bool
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
	ID       string
	Task     string
	Driver   string
	Model    string
	Tokens   string
	Status   string
	Started  string
	Duration string
	Active   bool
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
	Status    string
	Duration  string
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
}
