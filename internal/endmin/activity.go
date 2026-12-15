package endmin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

type Update func(text string)

const (
	feedTail        = 12
	feedRecentMax   = feedTail * 4
	feedWidgetTail  = 3
	feedFlushDelay  = 400 * time.Millisecond
	feedTickerEvery = 5 * time.Second
	clipWidth       = 160
	defaultLogLimit = 15
)

type Widgets struct {
	mu    sync.Mutex
	order []string
	lines map[string][]string
}

var DefaultWidgets = NewWidgets()

func NewWidgets() *Widgets {
	return &Widgets{lines: map[string][]string{}}
}

func (ws *Widgets) Set(id string, lines []string) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if ws.lines == nil {
		ws.lines = map[string][]string{}
	}
	if _, exists := ws.lines[id]; !exists {
		ws.order = append(ws.order, id)
	}
	ws.lines[id] = lines
}

func (ws *Widgets) Delete(id string) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if _, exists := ws.lines[id]; !exists {
		return
	}
	delete(ws.lines, id)
	ws.order = slices.DeleteFunc(ws.order, func(s string) bool { return s == id })
}

func (ws *Widgets) Lines() []string {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	var out []string
	for _, id := range ws.order {
		out = append(out, ws.lines[id]...)
	}
	return out
}

func (ws *Widgets) Render(ui spec.UI) {
	if ui == nil || !ui.HasUI() {
		return
	}
	lines := ws.Lines()
	if len(lines) == 0 {
		ui.SetWidget(WidgetKey, nil)
		return
	}
	ui.SetWidget(WidgetKey, lines)
}

type Feed struct {
	emitMu     sync.Mutex
	mu         sync.Mutex
	ui         spec.UI
	widgets    *Widgets
	onUpdate   Update
	id         string
	label      string
	model      string
	path       string
	started    time.Time
	recent     []string
	count      int
	flushed    time.Time
	trailing   *time.Timer
	finished   bool
	finishOnce sync.Once
	wg         sync.WaitGroup
	stop       chan struct{}
}

func LogDirectory(agentDir string) string {
	return filepath.Join(agentDir, "workflow-logs")
}

func StandaloneLogPath(agentDir string, now time.Time, r spec.Role) string {
	stamp := strings.NewReplacer(":", "-", ".", "-").Replace(now.UTC().Format(ISOFormat))
	return filepath.Join(LogDirectory(agentDir), fmt.Sprintf("%s-%s.log", stamp, r))
}

func CreateFeed(ui spec.UI, widgets *Widgets, label, logPath string, onUpdate Update) *Feed {
	if widgets == nil {
		widgets = NewWidgets()
	}
	now := time.Now()
	f := &Feed{
		ui:       ui,
		widgets:  widgets,
		onUpdate: onUpdate,
		id:       fmt.Sprintf("%s-%d-%s", label, now.UnixMilli(), randomID()),
		label:    label,
		path:     logPath,
		started:  now,
		stop:     make(chan struct{}),
	}
	dirErr := os.MkdirAll(filepath.Dir(logPath), 0o700)
	if dirErr == nil {
		f.appendLine(fmt.Sprintf(FeedHeaderFmt, label, now.UTC().Format(ISOFormat)))
	}
	f.wg.Go(f.runTicker)
	f.publish()
	return f
}

// WorkerStarted is the kind of the activity a feed sends once it knows its
// model, so a UI learns of every worker, including ones that stream no
// steps, such as agy subprocesses.
const WorkerStarted = "start"

// SetModel records the model key the worker runs on and announces the
// worker with it.
func (f *Feed) SetModel(key string) {
	f.mu.Lock()
	f.model = key
	f.mu.Unlock()
	f.sendActivity(WorkerActivity{LoopEvent: llm.LoopEvent{Kind: WorkerStarted}})
}

func (f *Feed) Path() string {
	return f.path
}

func (f *Feed) Add(line string) {
	f.mu.Lock()
	f.count++
	f.recent = append(f.recent, line)
	if len(f.recent) > feedRecentMax {
		f.recent = f.recent[len(f.recent)-feedRecentMax:]
	}
	f.appendLine(time.Now().UTC().Format(StampFormat) + " " + line + "\n")
	flushNow := time.Since(f.flushed) > feedFlushDelay
	if !flushNow && f.trailing == nil {
		var timer *time.Timer
		timer = time.AfterFunc(feedFlushDelay, func() {
			f.mu.Lock()
			if f.trailing == timer {
				f.trailing = nil
			}
			f.mu.Unlock()
			f.publish()
		})
		f.trailing = timer
	}
	f.mu.Unlock()
	if flushNow {
		f.publish()
	}
}

// WorkerSink is implemented by a UI that shows worker output live.
type WorkerSink interface {
	WorkerActivity(WorkerActivity)
}

// WorkerActivity is one live step of a worker run, tagged with the run it
// belongs to. Done marks the run's end, with Summary as its outcome.
type WorkerActivity struct {
	Worker  string `json:"worker"`
	Label   string `json:"label"`
	Model   string `json:"model,omitempty"`
	Done    bool   `json:"done,omitempty"`
	Summary string `json:"summary,omitempty"`
	llm.LoopEvent
}

// workerEventTextMax caps the text one live event carries: enough for a
// full diff preview, small enough to keep the event stream light.
const workerEventTextMax = 16 << 10

// Event records one loop step: tool calls go to the activity log, and every
// step reaches a UI that shows worker output live. A nil feed ignores it.
func (f *Feed) Event(event llm.LoopEvent) {
	if f == nil {
		return
	}
	if event.Kind == llm.LoopToolStart {
		f.Add(Arrow + event.Name + " " + clip(event.Text, 120))
	}
	if len(event.Text) > workerEventTextMax {
		cut := strings.LastIndexByte(event.Text[:workerEventTextMax], '\n')
		event.Text = event.Text[:max(cut, 0)] + "\n" + Ellipsis
	}
	f.sendActivity(WorkerActivity{LoopEvent: event})
}

func (f *Feed) sendActivity(activity WorkerActivity) {
	sink, ok := f.ui.(WorkerSink)
	if !ok {
		return
	}
	f.mu.Lock()
	activity.Worker, activity.Label, activity.Model = f.id, f.label, f.model
	f.mu.Unlock()
	sink.WorkerActivity(activity)
}

func (f *Feed) Finish(summary string) {
	f.finishOnce.Do(func() {
		f.finish(summary)
		f.sendActivity(WorkerActivity{Done: true, Summary: summary, LoopEvent: llm.LoopEvent{Failed: summary != FeedDone}})
	})
}

func (f *Feed) finish(summary string) {
	f.mu.Lock()
	if f.trailing != nil {
		f.trailing.Stop()
		f.trailing = nil
	}
	f.mu.Unlock()
	close(f.stop)
	f.wg.Wait()
	f.publish()
	f.emitMu.Lock()
	f.mu.Lock()
	f.finished = true
	f.mu.Unlock()
	f.widgets.Delete(f.id)
	f.widgets.Render(f.ui)
	f.emitMu.Unlock()
	finished := time.Now()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.appendLine(fmt.Sprintf(FeedFinishedFmt, finished.UTC().Format(ISOFormat), elapsedSeconds(f.started, finished), summary))
}

func (f *Feed) runTicker() {
	ticker := time.NewTicker(feedTickerEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			f.publish()
		case <-f.stop:
			return
		}
	}
}

func (f *Feed) publish() {
	f.emitMu.Lock()
	defer f.emitMu.Unlock()
	f.mu.Lock()
	if f.finished {
		f.mu.Unlock()
		return
	}
	f.flushed = time.Now()
	widget, text := f.snapshotLocked()
	f.mu.Unlock()
	f.widgets.Set(f.id, widget)
	f.widgets.Render(f.ui)
	if f.onUpdate != nil {
		f.onUpdate(text)
	}
}

func (f *Feed) snapshotLocked() ([]string, string) {
	header := fmt.Sprintf(FeedStatusLabelFmt, f.label, elapsedSeconds(f.started, time.Now()), f.count)
	widget := make([]string, 0, feedWidgetTail+1)
	widget = append(widget, Gear+header)
	for _, line := range tailOf(f.recent, feedWidgetTail) {
		widget = append(widget, Indent+line)
	}
	text := make([]string, 0, feedTail+2)
	text = append(text, header)
	text = append(text, tailOf(f.recent, feedTail)...)
	text = append(text, LogPrefix+f.path)
	return widget, strings.Join(text, "\n")
}

func (f *Feed) appendLine(text string) {
	file, err := os.OpenFile(f.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	if _, err := file.WriteString(text); err != nil {
		return
	}
	if err := file.Close(); err != nil {
		return
	}
}

func elapsedSeconds(started, now time.Time) int {
	return int(math.Round(float64(now.Sub(started)) / float64(time.Second)))
}

func tailOf(items []string, n int) []string {
	if len(items) <= n {
		return items
	}
	return items[len(items)-n:]
}

func JSONLines(parse func(map[string]any) []string, feed *Feed) func(string) {
	return func(line string) {
		if !strings.HasPrefix(line, "{") {
			return
		}
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			return
		}
		for _, text := range parse(event) {
			feed.Add(text)
		}
	}
}

type AgyParser struct {
	text string
}

func NewAgyParser() *AgyParser {
	return &AgyParser{}
}

func (p *AgyParser) Parse(event map[string]any) []string {
	step, _ := event["step_update"].(map[string]any)
	if event["event"] == "result" {
		status := FinishedText
		if result, ok := event["result"].(map[string]any); ok && str(result["status"]) != "" {
			status = str(result["status"])
		}
		return []string{ResultMark + status}
	}
	if step == nil {
		return nil
	}
	switch {
	case step["step_type"] == "tool" && step["state"] == "ACTIVE":
		info, _ := step["tool_info"].(map[string]any)
		var params any
		if info != nil {
			params = info["parameters"]
		}
		return []string{Arrow + str(step["tool_name"]) + " " + clip(argsSummary(params), 120)}
	case step["step_type"] == "tool" && step["state"] == "ERROR":
		return []string{Cross + fmt.Sprintf(ToolFailedPlainFmt, str(step["tool_name"]))}
	case step["step_type"] == "agent_response":
		p.text += str(step["text_delta"])
		if step["state"] != "DONE" {
			return nil
		}
		said := strings.TrimSpace(p.text)
		p.text = ""
		if said == "" {
			return nil
		}
		return []string{Chat + clip(said, clipWidth)}
	}
	return nil
}

var argsSummaryKeys = []string{"command", "CommandLine", "path", "Path", "pattern", "query", "file", "AbsolutePath", "DirectoryPath", "SearchPath"}

func argsSummary(args any) string {
	value, ok := args.(map[string]any)
	if !ok {
		return ""
	}
	for _, key := range argsSummaryKeys {
		pick, exists := value[key]
		if !exists || pick == nil {
			continue
		}
		if s, ok := pick.(string); ok {
			return s
		}
		break
	}
	var buf strings.Builder
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return ""
	}
	return strings.TrimRight(buf.String(), "\n")
}

func str(value any) string {
	s, _ := value.(string)
	return s
}

func isJSSpace(r rune) bool {
	return unicode.IsSpace(r) || r == '\ufeff'
}

func feedSummary(err error, result Result) string {
	if err != nil {
		return FeedFailed + ": " + clip(err.Error(), clipWidth)
	}
	if result.Killed {
		return FeedKilled
	}
	if result.Code != 0 {
		return feedFailDetail(result.Stderr)
	}
	return FeedDone
}

func implementFeedSummary(result ImplementResult, runErr error) string {
	if runErr != nil {
		if errors.Is(runErr, context.Canceled) || errors.Is(runErr, context.DeadlineExceeded) {
			return FeedKilled
		}
		return FeedFailed + ": " + clip(runErr.Error(), clipWidth)
	}
	if result.Killed {
		return FeedKilled
	}
	if !result.OK {
		return feedFailDetail(result.Error)
	}
	return FeedDone
}

func feedFailDetail(msg string) string {
	if strings.TrimSpace(msg) == "" {
		return FeedFailed
	}
	return FeedFailed + ": " + clip(msg, clipWidth)
}

func clip(text string, size int) string {
	flat := collapseWhitespace(text)
	if size < 1 {
		return flat
	}
	runes := []rune(flat)
	if len(runes) <= size {
		return flat
	}
	return string(runes[:size-1]) + Ellipsis
}

func collapseWhitespace(text string) string {
	var out []rune
	space := false
	for _, r := range text {
		if isJSSpace(r) {
			space = len(out) > 0
			continue
		}
		if space {
			out = append(out, ' ')
			space = false
		}
		out = append(out, r)
	}
	return string(out)
}

func sliceRunes(text string, start, end int) string {
	runes := []rune(text)
	if start >= len(runes) {
		return ""
	}
	if end > len(runes) {
		end = len(runes)
	}
	if start >= end {
		return ""
	}
	return string(runes[start:end])
}

type LogFile struct {
	Path    string
	ModTime time.Time
}

func RecentLogs(agentDir string, limit int) ([]LogFile, error) {
	if limit <= 0 {
		limit = defaultLogLimit
	}
	var found []LogFile
	collect := func(dir string) error {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".log") {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			info, err := os.Stat(path)
			if err != nil {
				return err
			}
			found = append(found, LogFile{Path: path, ModTime: info.ModTime()})
		}
		return nil
	}
	if err := collect(LogDirectory(agentDir)); err != nil {
		return nil, err
	}
	slices.SortStableFunc(found, func(a, b LogFile) int {
		return b.ModTime.Compare(a.ModTime)
	})
	if len(found) > limit {
		found = found[:limit]
	}
	return found, nil
}

func LogLabel(path string, content []byte, modTime time.Time) string {
	head := strings.TrimPrefix(strings.SplitN(string(content), "\n", 2)[0], "# ")
	label := modTime.Format(LogTimeFormat) + " "
	if !strings.Contains(string(content), FeedFinishedPrefix) {
		label += RunningLabel
	}
	return label + head + LabelSeparator + logTail(path)
}

// logTail shortens a log path to the part after the last `runs` directory, so
// the label reads `run-id/file.log` instead of the whole agent directory. The
// path is normalised to slashes first because a Windows path uses backslashes.
func logTail(path string) string {
	slashed := filepath.ToSlash(path)
	parts := strings.Split(slashed, "/runs/")
	if len(parts) > 1 {
		return parts[len(parts)-1]
	}
	return filepath.Base(path)
}

func randomID() string {
	const hex = "0123456789abcdef"
	var b [36]byte
	for i := range b {
		b[i] = hex[rand.IntN(16)]
	}
	b[14] = '4'
	b[19] = hex[8+rand.IntN(4)]
	for _, i := range []int{8, 13, 18, 23} {
		b[i] = '-'
	}
	return string(b[:])
}

func BrowseLogs(ctx context.Context, host spec.Host, agentDir string) error {
	logs, err := RecentLogs(agentDir, defaultLogLimit)
	if err != nil {
		return err
	}
	if len(logs) == 0 {
		host.Notify(spec.LevelInfo, NoWorkerLogs)
		return nil
	}
	labels := make([]string, 0, len(logs))
	paths := make(map[string]string, len(logs))
	for _, log := range logs {
		content, err := os.ReadFile(log.Path)
		if err != nil {
			return err
		}
		label := LogLabel(log.Path, content, log.ModTime)
		labels = append(labels, label)
		paths[label] = log.Path
	}
	choice, ok := host.Select(ctx, SelectWorkerLogs, labels)
	if err := ctx.Err(); err != nil {
		return err
	}
	path := ""
	if ok {
		path = paths[choice]
	}
	if path == "" {
		return nil
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	host.Editor(ctx, path, string(content))
	return nil
}
