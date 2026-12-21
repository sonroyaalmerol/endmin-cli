package toolloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/sandbox"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/localshell"
)

const (
	BackgroundToolName = guard.Background

	BackgroundStart  = "start"
	BackgroundOutput = "output"
	BackgroundStop   = "stop"
	BackgroundList   = "list"

	maxBackgroundJobs     = 16
	defaultBackgroundWait = 3 * time.Second
	maxBackgroundWait     = 10 * time.Minute
	backgroundPoll        = 100 * time.Millisecond

	backgroundDescription = "Run a long-lived process, such as a dev server, file watcher or database, in the background of the workspace root, and look at or stop it. " +
		"start runs command and returns its job id with what it printed so far; with until it waits, up to timeoutMs, for that text to appear in the output or for the process to exit. " +
		"output returns what the job printed since the last look and whether it still runs. stop ends the job and every process it started. list shows every job. " +
		"Jobs end with the session, and a job ends with everything it started once its command exits, so run servers in the foreground mode of their command, and containers, such as a database for tests, with docker run --rm and no -d. " +
		"Never background a command in bash with &, nohup, setsid or disown: bash kills what a command leaves running."
	backgroundSchema = `{"type":"object","additionalProperties":false,"required":["action"],"properties":{"action":{"type":"string","enum":["start","output","stop","list"]},"command":{"type":"string"},"id":{"type":"string"},"until":{"type":"string"},"timeoutMs":{"type":"integer","minimum":1}}}`

	errBackgroundClosed = "the session that owned the background jobs has ended"
)

var errBackgroundUnknown = errors.New("no such background job; call background with action list to see the jobs")

type backgroundArgs struct {
	Action    string `json:"action"`
	Command   string `json:"command,omitempty"`
	ID        string `json:"id,omitempty"`
	Until     string `json:"until,omitempty"`
	TimeoutMS int    `json:"timeoutMs,omitempty"`
}

type Background struct {
	mu     sync.Mutex
	wg     sync.WaitGroup
	jobs   map[string]*backgroundJob
	order  []string
	seq    int
	closed bool
}

type backgroundJob struct {
	id      string
	command string
	started time.Time
	log     *os.File
	cmd     *exec.Cmd
	tree    *process.ProcTree
	marker  string
	temp    *process.Temp
	watch   *process.Watch
	done    chan struct{}

	mu      sync.Mutex
	reaped  bool
	stopped bool
	code    int
	failure error
	shown   int64
}

func NewBackground() *Background {
	return &Background{jobs: map[string]*backgroundJob{}}
}

func (b *Background) Close() error {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	b.closed = true
	jobs := make([]*backgroundJob, 0, len(b.order))
	for _, id := range b.order {
		jobs = append(jobs, b.jobs[id])
	}
	b.jobs, b.order = map[string]*backgroundJob{}, nil
	b.mu.Unlock()
	errs := make([]error, len(jobs))
	var stops sync.WaitGroup
	for i, job := range jobs {
		stops.Go(func() { errs[i] = errors.Join(job.stop(), job.discard()) })
	}
	stops.Wait()
	b.wg.Wait()
	return errors.Join(errs...)
}

func backgroundTool(w workspace) Tool {
	return Tool{
		Name:        BackgroundToolName,
		Description: backgroundDescription,
		Parameters:  json.RawMessage(backgroundSchema),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			var parsed backgroundArgs
			if err := DecodeArgs(args, &parsed); err != nil {
				return "", err
			}
			b := w.background
			switch parsed.Action {
			case BackgroundStart:
				return b.start(ctx, w, parsed)
			case BackgroundOutput:
				job, err := b.job(parsed.ID)
				if err != nil {
					return "", err
				}
				return job.report()
			case BackgroundStop:
				job, err := b.remove(parsed.ID)
				if err != nil {
					return "", err
				}
				stopErr := job.stop()
				report, reportErr := job.report()
				return report, errors.Join(stopErr, reportErr, job.discard())
			case BackgroundList:
				return b.list(), nil
			}
			return "", fmt.Errorf("unknown action %q; use start, output, stop or list", parsed.Action)
		},
	}
}

func (b *Background) start(ctx context.Context, w workspace, args backgroundArgs) (string, error) {
	command := strings.TrimSpace(args.Command)
	if command == "" {
		return "", errors.New("start needs the command to run")
	}
	shellCmd := localshell.Resolve(command)
	if err := guard.Allow(ctx, w.root, w.agentDir, shellCmd.Dialect, command, w.approve); err != nil {
		return "", err
	}
	if notices, deny := guard.Check(w.guard, command); deny {
		return "", errors.New(strings.Join(notices, "\n"))
	}
	filled, env, err := w.fillCommand(ctx, shellCmd.Dialect, command)
	if err != nil {
		return "", err
	}
	argv, err := sandbox.CommandArgs(ctx, w.root, localshell.Resolve(filled).Args)
	if err != nil {
		return "", err
	}
	job, err := b.add(command, w.root, argv, env)
	if err != nil {
		return "", err
	}
	job.await(ctx, args.Until, waitFor(args))
	return job.report()
}

func (b *Background) add(command, dir string, argv, env []string) (*backgroundJob, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case b.closed:
		return nil, errors.New(errBackgroundClosed)
	case len(b.jobs) >= maxBackgroundJobs:
		return nil, fmt.Errorf("%d background jobs already run; stop one first", maxBackgroundJobs)
	}
	b.seq++
	id := fmt.Sprintf("bg%d", b.seq)
	job, err := launch(id, command, dir, argv, env)
	if err != nil {
		return nil, err
	}
	b.wg.Go(job.reap)
	b.jobs[id] = job
	b.order = append(b.order, id)
	return job, nil
}

func waitFor(args backgroundArgs) time.Duration {
	if args.TimeoutMS > 0 {
		return min(time.Duration(args.TimeoutMS)*time.Millisecond, maxBackgroundWait)
	}
	if args.Until != "" {
		return 30 * time.Second
	}
	return defaultBackgroundWait
}

func launch(id, command, dir string, argv, env []string) (*backgroundJob, error) {
	log, err := os.CreateTemp("", "endmin-background-*.log")
	if err != nil {
		return nil, err
	}
	env, temp, err := process.NewTemp(env)
	if err != nil {
		return nil, errors.Join(err, log.Close(), os.Remove(log.Name()))
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = log, log
	var marker string
	cmd.Env, marker = process.Mark(env)
	cmd.Env = append(cmd.Env, "PYTHONUNBUFFERED=1")
	process.PrepareCmd(cmd)
	if err := cmd.Start(); err != nil {
		return nil, errors.Join(err, log.Close(), os.Remove(log.Name()), temp.Close(true))
	}
	tree, err := process.AttachProcTree(cmd.Process)
	if err != nil {
		return nil, errors.Join(err, cmd.Process.Kill(), base.IgnoreClosed(cmd.Wait()), log.Close(), os.Remove(log.Name()), temp.Close(true))
	}
	return &backgroundJob{id: id, command: command, started: time.Now(), log: log, cmd: cmd, tree: tree, marker: marker, temp: temp, watch: process.WatchMemory(cmd.Process.Pid, tree.Kill), done: make(chan struct{})}, nil
}

func (j *backgroundJob) reap() {
	leftErr := process.KillLeftovers(j.cmd.Process.Pid, j.marker)
	j.mu.Lock()
	err := j.cmd.Wait()
	j.watch.Close()
	j.reaped = true
	j.code = j.cmd.ProcessState.ExitCode()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit != nil {
		err = nil
	}
	if note := j.watch.Note(); note != "" {
		err = errors.New(note)
	}
	j.failure = errors.Join(err, leftErr, j.temp.Close(j.code < 0))
	j.mu.Unlock()
	close(j.done)
}

func (j *backgroundJob) await(ctx context.Context, until string, limit time.Duration) {
	timer := time.NewTimer(limit)
	defer timer.Stop()
	tick := time.NewTicker(backgroundPoll)
	defer tick.Stop()
	for {
		if until != "" {
			text, err := j.printed(0)
			if err != nil || strings.Contains(text, until) {
				return
			}
		}
		select {
		case <-j.done:
			return
		case <-ctx.Done():
			return
		case <-timer.C:
			return
		case <-tick.C:
		}
	}
}

func (j *backgroundJob) printed(from int64) (text string, err error) {
	file, err := os.Open(j.log.Name())
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	if _, err := file.Seek(from, io.SeekStart); err != nil {
		return "", err
	}
	data, err := io.ReadAll(io.LimitReader(file, maxCaptureBytes))
	return string(data), err
}

func (j *backgroundJob) report() (string, error) {
	j.mu.Lock()
	from := j.shown
	j.mu.Unlock()
	text, err := j.printed(from)
	if err != nil {
		return "", err
	}
	j.mu.Lock()
	j.shown = from + int64(len(text))
	parts := []string{"job " + j.id + ": " + j.state()}
	j.mu.Unlock()
	switch {
	case text == "":
		parts = append(parts, "(no new output)")
	case len(text) >= maxCaptureBytes:
		parts = append(parts, strings.TrimRight(text, "\n"), CaptureDroppedNote)
	default:
		parts = append(parts, strings.TrimRight(text, "\n"))
	}
	return strings.Join(parts, "\n"), nil
}

func (j *backgroundJob) state() string {
	switch {
	case !j.reaped:
		return fmt.Sprintf("running for %s (pid %d): %s", time.Since(j.started).Round(time.Second), j.cmd.Process.Pid, j.command)
	case j.stopped:
		return "stopped: " + j.command
	case j.failure != nil:
		return fmt.Sprintf("ended with code %d (%v): %s", j.code, j.failure, j.command)
	}
	return fmt.Sprintf("exited with code %d after %s: %s", j.code, time.Since(j.started).Round(time.Second), j.command)
}

func (j *backgroundJob) stop() error {
	var errs []error
	j.mu.Lock()
	if !j.reaped {
		j.stopped = true
		if err := j.tree.Signal(syscall.SIGTERM); err != nil {
			errs = append(errs, base.IgnoreClosed(j.tree.Kill()))
		}
	}
	j.mu.Unlock()
	timer := time.NewTimer(process.KillGrace)
	defer timer.Stop()
	select {
	case <-j.done:
	case <-timer.C:
		j.mu.Lock()
		if !j.reaped {
			errs = append(errs, base.IgnoreClosed(j.tree.Kill()))
		}
		j.mu.Unlock()
		<-j.done
	}
	return errors.Join(append(errs, process.KillMarked(j.marker), j.tree.Close())...)
}

func (j *backgroundJob) discard() error {
	return errors.Join(j.log.Close(), os.Remove(j.log.Name()))
}
func (b *Background) job(id string) (*backgroundJob, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if job, ok := b.jobs[id]; ok {
		return job, nil
	}
	return nil, errBackgroundUnknown
}

func (b *Background) remove(id string) (*backgroundJob, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	job, ok := b.jobs[id]
	if !ok {
		return nil, errBackgroundUnknown
	}
	delete(b.jobs, id)
	for i, other := range b.order {
		if other == id {
			b.order = append(b.order[:i], b.order[i+1:]...)
			break
		}
	}
	return job, nil
}

func (b *Background) list() string {
	b.mu.Lock()
	jobs := make([]*backgroundJob, 0, len(b.order))
	for _, id := range b.order {
		jobs = append(jobs, b.jobs[id])
	}
	b.mu.Unlock()
	if len(jobs) == 0 {
		return "no background jobs"
	}
	lines := make([]string, 0, len(jobs))
	for _, job := range jobs {
		job.mu.Lock()
		lines = append(lines, job.id+": "+job.state())
		job.mu.Unlock()
	}
	return strings.Join(lines, "\n")
}
