package worker

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/hindsight"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
)

const (
	feedTail        = 12
	feedRecentMax   = feedTail * 4
	feedWidgetTail  = 3
	feedFlushDelay  = 400 * time.Millisecond
	feedTickerEvery = 5 * time.Second
	clipWidth       = 160
	defaultLogLimit = 15

	widgetKey          = "workflow-workers"
	feedHeaderFmt      = "# %s\n# started %s\n"
	feedFinishedFmt    = "# finished %s (%ds): %s\n"
	feedFinishedPrefix = "# finished"
	feedStatusFmt      = "%s · %ds · %d steps"
	isoFormat          = "2006-01-02T15:04:05.000Z07:00"
	stampFormat        = "15:04:05"
	logTimeFormat      = "3:04:05 PM"
)

// How a worker's feed ends.
const (
	Done   = "done"
	Killed = "killed"
	failed = "failed"
)

// Outcome is how a worker that returned err ended.
func Outcome(err error) string {
	switch {
	case err == nil:
		return Done
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return Killed
	}
	return Failure(err.Error())
}

// Failure is the outcome of a worker that failed because of reason.
func Failure(reason string) string {
	if strings.TrimSpace(reason) == "" {
		return failed
	}
	return failed + ": " + base.Clip(reason, clipWidth)
}

// Monitor shows the workers of one session while they run: each as a block of
// its own in a UI that has a Sink, all of them together in the status widget,
// and in a log file per worker that stays.
type Monitor struct {
	ui       spec.UI
	agentDir string
	mu       sync.Mutex
	order    []string
	lines    map[string][]string
	// guide and workflow say what guidance every worker gets.
	guide    *guidance.Guide
	workflow string
	// hindsight is the engine the workers learn from.
	hindsight func() *hindsight.Engine
	// over is what the next worker of a role is told of the last one's
	// length.
	over map[spec.Role]string
}

// NewMonitor shows workers in ui and keeps their logs under agentDir. Without
// a ui only the logs are written, and without an agentDir no logs.
func NewMonitor(ui spec.UI, agentDir string) *Monitor {
	return &Monitor{ui: ui, agentDir: agentDir, lines: map[string][]string{}}
}

// Guided makes every worker the monitor starts get the user's guidance for
// its role in workflow, and the tool to read skills.
func (m *Monitor) Guided(guide *guidance.Guide, workflow string) *Monitor {
	m.guide, m.workflow = guide, workflow
	return m
}

func (m *Monitor) set(id string, lines []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.lines[id]; !exists {
		m.order = append(m.order, id)
	}
	m.lines[id] = lines
	m.renderLocked()
}

func (m *Monitor) remove(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.lines[id]; !exists {
		return
	}
	delete(m.lines, id)
	m.order = slices.DeleteFunc(m.order, func(s string) bool { return s == id })
	m.renderLocked()
}

func (m *Monitor) renderLocked() {
	if m.ui == nil || !m.ui.HasUI() {
		return
	}
	var lines []string
	for _, id := range m.order {
		lines = append(lines, m.lines[id]...)
	}
	m.ui.SetWidget(widgetKey, lines)
}

// Start announces a worker of role that runs on the model named key, and
// returns the feed its steps go to. notes, such as the models that were
// skipped, open its log. Finish the feed when the worker is done.
func (m *Monitor) Start(role spec.Role, key string, onUpdate adapter.Update, notes ...string) *Feed {
	now := time.Now()
	label := role.Spec().Label
	if _, id, ok := strings.Cut(key, "/"); ok {
		label += " " + id
	}
	f := &Feed{
		monitor:  m,
		onUpdate: onUpdate,
		id:       workerID(label),
		label:    label,
		model:    key,
		role:     role,
		started:  now,
		stop:     make(chan struct{}),
	}
	if m.agentDir != "" {
		f.path = createLog(LogDirectory(m.agentDir), role, now)
	}
	f.appendLine(fmt.Sprintf(feedHeaderFmt, label, now.UTC().Format(isoFormat)))
	f.wg.Go(f.runTicker)
	// The UI learns of the worker before its first step, which can take a
	// while.
	f.send(Activity{LoopEvent: toolloop.LoopEvent{Kind: Started}})
	f.publish()
	for _, note := range notes {
		f.Add(note)
	}
	return f
}

// Feed is what one worker does, as it happens.
type Feed struct {
	emitMu     sync.Mutex
	mu         sync.Mutex
	monitor    *Monitor
	onUpdate   adapter.Update
	id         string
	label      string
	model      string
	role       spec.Role
	path       string
	started    time.Time
	recent     []string
	doing      string
	count      int
	flushed    time.Time
	trailing   *time.Timer
	finished   bool
	finishOnce sync.Once
	wg         sync.WaitGroup
	stop       chan struct{}
}

// LogDirectory is where the logs of workers are kept.
func LogDirectory(agentDir string) string {
	return filepath.Join(agentDir, "workflow-logs")
}

// createLog makes an empty log file for a worker that starts now, and returns
// its path, or none when it cannot: a worker runs without a log as well.
func createLog(dir string, role spec.Role, now time.Time) string {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return ""
	}
	stamp := strings.NewReplacer(":", "-", ".", "-").Replace(now.UTC().Format(isoFormat))
	for n := 1; n < 100; n++ {
		name := fmt.Sprintf("%s-%s.log", stamp, role)
		if n > 1 {
			name = fmt.Sprintf("%s-%d-%s.log", stamp, n, role)
		}
		path := filepath.Join(dir, name)
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil || file.Close() != nil {
			return ""
		}
		return path
	}
	return ""
}

// workerIDs tells apart workers with the same label.
var workerIDs atomic.Int64

func workerID(label string) string {
	return fmt.Sprintf("%s-%d-%d", label, time.Now().UnixMilli(), workerIDs.Add(1))
}

// Started is the kind of the first activity of every worker.
const Started = "start"

// Path is the worker's log file; empty when none is kept.
func (f *Feed) Path() string {
	return f.path
}

// RecentTools gives a continuation a bounded trail of calls from the previous worker.
func (f *Feed) RecentTools() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var calls []string
	for _, line := range f.recent {
		if strings.HasPrefix(line, "→ ") {
			name, _, _ := strings.Cut(strings.TrimPrefix(line, "→ "), " ")
			calls = append(calls, name)
		}
	}
	return strings.Join(calls[max(0, len(calls)-feedTail):], ", ")
}

// Add records a line about the worker that is not a step of its loop.
func (f *Feed) Add(line string) {
	f.mu.Lock()
	f.count++
	f.recent = append(f.recent, line)
	if len(f.recent) > feedRecentMax {
		f.recent = f.recent[len(f.recent)-feedRecentMax:]
	}
	f.appendLine(time.Now().UTC().Format(stampFormat) + " " + line + "\n")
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

// Sink is implemented by a UI that shows worker output live.
type Sink interface {
	WorkerActivity(Activity)
	// WorkerAlive says a worker's model is answering, between its steps. It
	// is called for every piece of the answer.
	WorkerAlive()
}

// Activity is one live step of a worker run, tagged with the run it
// belongs to. Done marks the run's end, with Summary as its outcome.
type Activity struct {
	Worker  string `json:"worker"`
	Label   string `json:"label"`
	Model   string `json:"model,omitempty"`
	Done    bool   `json:"done,omitempty"`
	Summary string `json:"summary,omitempty"`
	toolloop.LoopEvent
}

// workerEventTextMax caps the text one live event carries: enough for a
// full diff preview, small enough to keep the event stream light.
const workerEventTextMax = 16 << 10

const refusalLogChars = 300

// Event records one loop step: tool calls go to the activity log, and every
// step reaches a UI that shows worker output live. A nil feed ignores it.
func (f *Feed) Event(event toolloop.LoopEvent) {
	if f == nil {
		return
	}
	if event.Kind == toolloop.LoopToolStart {
		f.Add("→ " + event.Name + " " + base.Clip(event.Text, 120))
	}
	if event.Failed {
		f.Add("✗ " + event.Name + " " + base.Clip(event.Text, refusalLogChars))
	}
	if event.Kind == toolloop.LoopRefused {
		return
	}
	if len(event.Text) > workerEventTextMax {
		cut := strings.LastIndexByte(event.Text[:workerEventTextMax], '\n')
		if cut > 0 {
			event.Text = event.Text[:cut] + "\n…"
		} else {
			event.Text = base.ClipBytes(event.Text, workerEventTextMax)
		}
	}
	f.send(Activity{LoopEvent: event})
}

// progress records what a running tool says it is doing, when that is new, and
// that it is still at it.
func (f *Feed) progress(text string) {
	f.mu.Lock()
	same := text == f.doing
	f.doing = text
	f.mu.Unlock()
	if !same {
		f.Add("… " + text)
	}
	f.alive()
}

func (f *Feed) alive() {
	if sink, ok := f.monitor.ui.(Sink); ok {
		sink.WorkerAlive()
	}
}

func (f *Feed) send(activity Activity) {
	sink, ok := f.monitor.ui.(Sink)
	if !ok {
		return
	}
	activity.Worker, activity.Label, activity.Model = f.id, f.label, f.model
	sink.WorkerActivity(activity)
}

// Finish ends the feed with what came of the worker: Done, Killed or
// Failure(...), or Outcome of its error.
func (f *Feed) Finish(summary string) {
	f.finishOnce.Do(func() {
		f.finish(summary)
		f.send(Activity{Done: true, Summary: summary, LoopEvent: toolloop.LoopEvent{Failed: summary != Done}})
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
	f.monitor.remove(f.id)
	f.emitMu.Unlock()
	finished := time.Now()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.appendLine(fmt.Sprintf(feedFinishedFmt, finished.UTC().Format(isoFormat), elapsedSeconds(f.started, finished), summary))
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
	f.monitor.set(f.id, widget)
	if f.onUpdate != nil {
		f.onUpdate(text)
	}
}

func (f *Feed) snapshotLocked() ([]string, string) {
	header := fmt.Sprintf(feedStatusFmt, f.label, elapsedSeconds(f.started, time.Now()), f.count)
	widget := make([]string, 0, feedWidgetTail+1)
	widget = append(widget, "⚙ "+header)
	for _, line := range tailOf(f.recent, feedWidgetTail) {
		widget = append(widget, "   "+line)
	}
	text := make([]string, 0, feedTail+2)
	text = append(text, header)
	text = append(text, tailOf(f.recent, feedTail)...)
	if f.path != "" {
		text = append(text, "log: "+f.path)
	}
	return widget, strings.Join(text, "\n")
}

func (f *Feed) appendLine(text string) {
	if f.path == "" {
		return
	}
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
			if entry.IsDir() || !strings.HasSuffix(strings.TrimSuffix(entry.Name(), storage.Suffix), ".log") {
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
	label := modTime.Format(logTimeFormat) + " "
	if !strings.Contains(string(content), feedFinishedPrefix) {
		label += "● running "
	}
	return label + head + " — " + logTail(path)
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

// LogsCommand is the slash command that opens a worker's log.
const LogsCommand = "workflow-workers"

// LogsCommandSpec describes LogsCommand for a workflow's list of commands.
var LogsCommandSpec = adapter.CommandSpec{Name: LogsCommand, Description: "Browse the activity logs of the workers"}

// BrowseLogs lets the user pick a recent worker log and opens it.
func (m *Monitor) BrowseLogs(ctx context.Context) error {
	logs, err := RecentLogs(m.agentDir, defaultLogLimit)
	if err != nil {
		return err
	}
	if len(logs) == 0 {
		m.ui.Notify(spec.LevelInfo, "No worker activity logs yet.")
		return nil
	}
	labels := make([]string, 0, len(logs))
	paths := make(map[string]string, len(logs))
	for _, log := range logs {
		content, err := storage.ReadFile(log.Path)
		if err != nil {
			return err
		}
		label := LogLabel(log.Path, content, log.ModTime)
		labels = append(labels, label)
		paths[label] = log.Path
	}
	choice, ok := m.ui.Select(ctx, "Worker activity", labels)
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
	content, err := storage.ReadFile(path)
	if err != nil {
		return err
	}
	m.ui.Editor(ctx, path, string(content))
	return nil
}
