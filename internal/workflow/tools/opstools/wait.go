package opstools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/probe"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/kube/manifests"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// WaitName is the tool that waits.
const WaitName = "ops_wait"

const (
	defaultWait = 5 * time.Minute
	// longestWait stays below what the host keeps one call running for.
	longestWait      = 15 * time.Minute
	pollEvery        = 10 * time.Second
	signOfLife       = 5 * time.Second
	maxWaitLines     = 40
	commandNotFound  = 127
	waitingForPrefix = "waiting for "
	attemptTimeout   = 10 * time.Second
	noDetail         = "no response before the time ran out"
	oneModeError     = "give one thing to wait for only: a Kubernetes object, a URL, a TCP address, a command or seconds"
)

type waitArgs struct {
	Seconds                        int
	Context, Kind, Namespace, Name string
	Until, Revision                string
	Target, Command                string
	URL                            string
	Status                         int
	Contains                       string
	TCP                            string
	EverySeconds                   int `json:"every_seconds"`
	TimeoutSeconds                 int `json:"timeout_seconds"`
}

var waitDescription = prompt.New("tools/opstools/wait/description", "Wait, in one of {{lit \"five\"}} ways. Never wait with sleep, a loop or a slow command in another tool. Give one way only. "+
	"{{lit \"(1)\"}} Kubernetes object: give context, kind and name, and until ready (default) or deleted. The cluster reports each change, so it returns the moment it is so, "+
	"and early when it cannot get there. ready means rolled out for workloads, complete for Jobs, bound for claims, Synced and Healthy for an Argo CD Application, "+
	"reconciled for Flux; revision also requires that Git commit to be the one applied. "+
	"{{lit \"(2)\"}} HTTP endpoint: give url, and optionally status and contains. It is probed from this machine every few seconds until the status and body match. "+
	"{{lit \"(3)\"}} TCP port: give tcp as host:port. It is probed from this machine every few seconds until it accepts connections. "+
	"{{lit \"(4)\"}} Anything else: give command, a read-only command for target that exits {{lit \"0\"}} once the thing is so, such as systemctl is-active --quiet nginx; it is run again every few seconds. "+
	"{{lit \"(5)\"}} Plain pause: give only seconds. Prefer {{lit \"1\"}} to {{lit \"4\"}} whenever there is something to look at. "+
	"When time runs out the result says how far it got; look into it before waiting again.")

var waitSpec = adapter.Register(adapter.ToolSpec{
	Name:          WaitName,
	ExecutionMode: adapter.ExecutionParallel,
	Label:         "Wait",
	Description:   waitDescription.Text(),
	Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{` +
		`"context":{"type":"string","description":"kubeconfig context on this machine, for a Kubernetes object"},` +
		`"kind":{"type":"string","description":"Such as deployment, pod, job, pvc, applications.argoproj.io, kustomization"},` +
		`"namespace":{"type":"string"},"name":{"type":"string"},` +
		`"until":{"type":"string","enum":["ready","deleted"]},` +
		`"revision":{"type":"string","description":"Git commit that must have been applied, for an Argo CD Application or Flux Kustomization"},` +
		`"url":{"type":"string","description":"HTTP endpoint to probe"},` +
		`"status":{"type":"integer","minimum":100,"maximum":599,"description":"Expected HTTP status, default 200 to 399"},` +
		`"contains":{"type":"string","description":"Text the body must contain"},` +
		`"tcp":{"type":"string","description":"host:port that must accept connections"},` +
		targetProperty + `,` +
		`"command":{"type":"string","description":"Read-only command that exits 0 when the wait is over"},` +
		`"every_seconds":{"type":"integer","minimum":2,"maximum":300,"description":"How often to check, default 10"},` +
		`"seconds":{"type":"integer","minimum":1,"maximum":900,"description":"Plain pause"},` +
		`"timeout_seconds":{"type":"integer","minimum":5,"maximum":900,"description":"How long to wait at most, default 300"}}}`),
})

func (k *kit) wait() toolkit.Tool {
	return toolkit.Tool{
		Spec: waitSpec,
		Run: func(ctx context.Context, params json.RawMessage, update adapter.Update) (adapter.ToolResult, error) {
			var args waitArgs
			if err := toolkit.Decode(params, &args); err != nil {
				return toolkit.Fail("%v", err), nil
			}
			status := newStatus(ctx, update)
			defer status.stop()
			limit := min(seconds(args.TimeoutSeconds, defaultWait), longestWait)
			object := args.Kind != "" || args.Name != "" || args.Context != ""
			url := strings.TrimSpace(args.URL)
			tcp := strings.TrimSpace(args.TCP)
			command := strings.TrimSpace(args.Command)
			modes := 0
			for _, used := range []bool{object, url != "", tcp != "", command != "", args.Seconds > 0} {
				if used {
					modes++
				}
			}
			switch {
			case modes > 1:
				return toolkit.Fail(oneModeError), nil
			case url == "" && (args.Status != 0 || args.Contains != ""):
				return toolkit.Fail("status and contains apply only to a url"), nil
			case object:
				return waitForObject(ctx, args, limit, status)
			case url != "":
				return waitForURL(ctx, url, args, limit, status)
			case tcp != "":
				return waitForTCP(ctx, tcp, args, limit, status)
			case command != "":
				return k.waitForCommand(ctx, args, limit, status)
			case args.Seconds > 0:
				pause := min(seconds(args.Seconds, 0), longestWait)
				status.say(fmt.Sprintf("pausing for %s", pause))
				if err := sleep(ctx, pause); err != nil {
					return adapter.ToolResult{}, err
				}
				return toolkit.Text(fmt.Sprintf("Waited %s.", pause)), nil
			}
			return toolkit.Fail("say what to wait for: a Kubernetes object, a URL, a TCP address, a command or seconds"), nil
		},
	}
}

func waitForObject(ctx context.Context, args waitArgs, limit time.Duration, status *status) (adapter.ToolResult, error) {
	if args.Context == "" || args.Kind == "" || args.Name == "" {
		return toolkit.Fail("a Kubernetes object needs context, kind and name"), nil
	}
	cluster, err := manifests.Connect(args.Context)
	if err != nil {
		return toolkit.Fail("%v", err), nil
	}
	what := args.Kind + " " + strings.TrimPrefix(args.Namespace+"/"+args.Name, "/")
	want := manifests.Wanted{Kind: args.Kind, Namespace: args.Namespace, Name: args.Name, Gone: args.Until == "deleted", Revision: strings.TrimSpace(args.Revision)}
	started := time.Now()
	waiting, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	status.say(waitingForPrefix + what)
	last, err := cluster.Wait(waiting, want, func(text string) { status.say(waitingForPrefix + what + ": " + text) })
	took := time.Since(started).Round(time.Second)
	switch {
	case ctx.Err() != nil:
		return adapter.ToolResult{}, ctx.Err()
	case err == nil && want.Gone:
		return toolkit.Text(fmt.Sprintf("%s is gone, after %s.", what, took)), nil
	case err == nil:
		return toolkit.Text(fmt.Sprintf("%s is ready, after %s: %s.", what, took, last)), nil
	case errors.Is(err, manifests.ErrFailed):
		return toolkit.Fail("%s will not become ready by itself, after %s: %s. Find out why instead of waiting again.", what, took, last), nil
	case waiting.Err() != nil:
		return toolkit.Fail("%s is not %s after %s: %s. Look into what holds it up before waiting again.", what, untilText(want), took, last), nil
	}
	return toolkit.Fail("cannot wait for %s: %v", what, err), nil
}

func untilText(want manifests.Wanted) string {
	switch {
	case want.Gone:
		return "gone"
	case want.Revision != "":
		return "ready at " + want.Revision
	}
	return "ready"
}

func waitAttempt(every time.Duration) time.Duration {
	return max(attemptTimeout, every)
}

func waitForURL(ctx context.Context, url string, args waitArgs, limit time.Duration, status *status) (adapter.ToolResult, error) {
	if err := probe.ValidateURL(url); err != nil {
		return toolkit.Fail("%v", err), nil
	}
	return waitForURLWithInterval(ctx, url, args, seconds(args.EverySeconds, pollEvery), limit, status)
}

func waitForURLWithInterval(ctx context.Context, url string, args waitArgs, every, limit time.Duration, status *status) (adapter.ToolResult, error) {
	return waitOn(ctx, url, limit, every, status, func(attemptCtx context.Context) (string, bool, error) {
		return probe.HTTP(attemptCtx, probe.HTTPCheck{URL: url, Status: args.Status, Contains: args.Contains, Timeout: waitAttempt(every)})
	})
}

func waitForTCP(ctx context.Context, addr string, args waitArgs, limit time.Duration, status *status) (adapter.ToolResult, error) {
	if err := probe.ValidateTCP(addr); err != nil {
		return toolkit.Fail("%v", err), nil
	}
	every := seconds(args.EverySeconds, pollEvery)
	return waitOn(ctx, "tcp "+addr, limit, every, status, func(attemptCtx context.Context) (string, bool, error) {
		return probe.TCP(attemptCtx, addr, waitAttempt(every))
	})
}

func waitOn(ctx context.Context, what string, limit, every time.Duration, status *status, check func(context.Context) (string, bool, error)) (adapter.ToolResult, error) {
	started := time.Now()
	status.say(waitingForPrefix + what)
	result, err := probe.Poll(ctx, probe.PollConfig{
		Interval: every,
		Timeout:  limit,
		OnTick: func(_ int, detail string) {
			if detail != "" {
				status.say(waitingForPrefix + what + ": " + detail)
			}
		},
	}, func(attemptCtx context.Context) (string, bool, bool, error) {
		detail, ok, checkErr := check(attemptCtx)
		return detail, ok, false, checkErr
	})
	if ctx.Err() != nil {
		return adapter.ToolResult{}, ctx.Err()
	}
	took := time.Since(started).Round(time.Second)
	if err == nil && result.OK {
		return toolkit.Text(fmt.Sprintf("%s is ready, after %s: %s.", what, took, result.Detail)), nil
	}
	if err != nil && !errors.Is(err, probe.ErrTimeout) {
		return toolkit.Fail("cannot wait for %s: %v", what, err), nil
	}
	detail := result.Detail
	if detail == "" {
		detail = noDetail
	}
	return toolkit.Fail("%s is not ready after %s: %s. Look into what holds it up before waiting again.", what, took, detail), nil
}

// waitForCommand runs a read-only command again and again until it exits 0.
func (k *kit) waitForCommand(ctx context.Context, args waitArgs, limit time.Duration, status *status) (adapter.ToolResult, error) {
	target, profile, intro, err := k.target(ctx, args.Target)
	if err != nil {
		return toolkit.Fail("%v", err), nil
	}
	if err := checkCommand(profile.Dialect, args.Command); err != nil {
		return toolkit.Fail("%sNot run: %v", intro, err), nil
	}
	every := seconds(args.EverySeconds, pollEvery)
	started := time.Now()
	result, err := probe.Poll(ctx, probe.PollConfig{
		Interval: every,
		Timeout:  limit,
		OnTick: func(_ int, _ string) {
			status.say(fmt.Sprintf("waiting on %s until: %s", target, args.Command))
		},
	}, func(_ context.Context) (string, bool, bool, error) {
		ran, runErr := k.deps.Exec.Run(ctx, target, args.Command, remote.DefaultTimeout)
		detail, ok, stop := waitCommandOutcome(ran, runErr)
		return detail, ok, stop, nil
	})
	if ctx.Err() != nil {
		return adapter.ToolResult{}, ctx.Err()
	}
	took := time.Since(started).Round(time.Second)
	switch {
	case err == nil && result.OK:
		return toolkit.Text(fmt.Sprintf("%sIt is so, after %s and %d runs:\n%s", intro, took, result.Attempts, result.Detail)), nil
	case result.Stopped:
		return toolkit.Fail("%sThe command cannot work, so it was not run again:\n%s", intro, result.Detail), nil
	case err != nil && !errors.Is(err, probe.ErrTimeout):
		return toolkit.Fail("%s%v", intro, err), nil
	}
	return toolkit.Fail("%sStill not so after %s and %d runs. The last one:\n%s\nLook into what holds it up before waiting again.", intro, took, result.Attempts, result.Detail), nil
}

func waitCommandOutcome(ran remote.Result, runErr error) (string, bool, bool) {
	if runErr != nil {
		return runErr.Error(), false, false
	}
	text := format(ran, maxWaitLines)
	if ran.OK() {
		return text, true, false
	}
	if ran.Code == commandNotFound || badUsage.MatchString(ran.Stderr+ran.Stdout) {
		return text, false, true
	}
	return text, false, false
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// refuseSleep refuses a command that waits, as it holds a connection open and
// shows nothing while it does.
func refuseSleep(dialect remote.Dialect, command string) error {
	if shell.UsesWait(shell.Dialect(dialect), command) {
		return errSleep
	}
	return nil
}

var errSleep = errors.New("do not wait inside a command. Call ops_wait: it watches a Kubernetes object, probes a URL or TCP port, repeats a read-only check, returns the moment it is so, and can also just pause")

// status shows what is being waited for, again and again, so that a long
// wait can be told from a hang.
type status struct {
	update adapter.Update
	mu     sync.Mutex
	text   string
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func newStatus(ctx context.Context, update adapter.Update) *status {
	ctx, cancel := context.WithCancel(ctx)
	s := &status{update: update, cancel: cancel}
	s.wg.Go(func() {
		tick := time.NewTicker(signOfLife)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				s.mu.Lock()
				s.show()
				s.mu.Unlock()
			}
		}
	})
	return s
}

func (s *status) say(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.text = text
	s.show()
}

func (s *status) show() {
	if s.update != nil && s.text != "" {
		s.update(s.text)
	}
}

func (s *status) stop() {
	s.cancel()
	s.wg.Wait()
}
