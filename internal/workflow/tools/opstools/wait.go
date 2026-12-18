package opstools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/kube/manifests"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// WaitName is the tool that waits.
const WaitName = "ops_wait"

const (
	defaultWait = 5 * time.Minute
	// longestWait stays below what the host keeps one call running for.
	longestWait = 15 * time.Minute
	pollEvery   = 10 * time.Second
	signOfLife  = 5 * time.Second
)

type waitArgs struct {
	Seconds                        int
	Context, Kind, Namespace, Name string
	Until, Revision                string
	Target, Command                string
	EverySeconds                   int `json:"every_seconds"`
	TimeoutSeconds                 int `json:"timeout_seconds"`
}

func (k *kit) wait() toolkit.Tool {
	return toolkit.Tool{
		Spec: adapter.ToolSpec{
			Name:          WaitName,
			ExecutionMode: adapter.ExecutionParallel,
			Label:         "Wait",
			Description: "Wait, in one of three ways. Never wait with sleep, a loop or a slow command in another tool. " +
				"(1) Kubernetes object: give context, kind and name, and until ready (default) or deleted. The cluster reports each change, so it returns the moment it is so, " +
				"and early when it cannot get there. ready means rolled out for workloads, complete for Jobs, bound for claims, Synced and Healthy for an Argo CD Application, " +
				"reconciled for Flux; revision also requires that Git commit to be the one applied. " +
				"(2) Anything else: give command, a read-only command for target that exits 0 once the thing is so, such as systemctl is-active --quiet nginx; it is run again every few seconds. " +
				"(3) Plain pause: give only seconds. Prefer 1 or 2 whenever there is something to look at. " +
				"When time runs out the result says how far it got; look into it before waiting again.",
			Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{` +
				`"context":{"type":"string","description":"kubeconfig context on this machine, for a Kubernetes object"},` +
				`"kind":{"type":"string","description":"Such as deployment, pod, job, pvc, applications.argoproj.io, kustomization"},` +
				`"namespace":{"type":"string"},"name":{"type":"string"},` +
				`"until":{"type":"string","enum":["ready","deleted"]},` +
				`"revision":{"type":"string","description":"Git commit that must have been applied, for an Argo CD Application or Flux Kustomization"},` +
				targetProperty + `,` +
				`"command":{"type":"string","description":"Read-only command that exits 0 when the wait is over"},` +
				`"every_seconds":{"type":"integer","minimum":2,"maximum":300,"description":"How often command runs, default 10"},` +
				`"seconds":{"type":"integer","minimum":1,"maximum":900,"description":"Plain pause"},` +
				`"timeout_seconds":{"type":"integer","minimum":5,"maximum":900,"description":"How long to wait at most, default 300"}}}`),
		},
		Run: func(ctx context.Context, params json.RawMessage, update adapter.Update) (adapter.ToolResult, error) {
			var args waitArgs
			if err := toolkit.Decode(params, &args); err != nil {
				return toolkit.Fail("%v", err), nil
			}
			status := newStatus(ctx, update)
			defer status.stop()
			limit := min(seconds(args.TimeoutSeconds, defaultWait), longestWait)
			object := args.Kind != "" || args.Name != "" || args.Context != ""
			switch {
			case object && args.Command != "":
				return toolkit.Fail("give either a Kubernetes object or a command to wait for, not both"), nil
			case object:
				return waitForObject(ctx, args, limit, status)
			case strings.TrimSpace(args.Command) != "":
				return k.waitForCommand(ctx, args, limit, status)
			case args.Seconds > 0:
				pause := min(seconds(args.Seconds, 0), longestWait)
				status.say(fmt.Sprintf("pausing for %s", pause))
				if err := sleep(ctx, pause); err != nil {
					return adapter.ToolResult{}, err
				}
				return toolkit.Text(fmt.Sprintf("Waited %s.", pause)), nil
			}
			return toolkit.Fail("say what to wait for: a Kubernetes object, a command or seconds"), nil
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
	status.say("waiting for " + what)
	last, err := cluster.Wait(waiting, want, func(text string) { status.say("waiting for " + what + ": " + text) })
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
	for runs := 1; ; runs++ {
		result, err := k.deps.Exec.Run(ctx, target, args.Command, remote.DefaultTimeout)
		if ctx.Err() != nil {
			return adapter.ToolResult{}, ctx.Err()
		}
		// Unreachable is worth waiting out: a host that reboots is.
		text := ""
		if err != nil {
			text = err.Error()
		} else {
			text = format(result, 40)
		}
		took := time.Since(started)
		if err == nil && result.OK() {
			return toolkit.Text(fmt.Sprintf("%sIt is so, after %s and %d runs:\n%s", intro, took.Round(time.Second), runs, text)), nil
		}
		if err == nil && (result.Code == 127 || badUsage.MatchString(result.Stderr+result.Stdout)) {
			return toolkit.Fail("%sThe command cannot work, so it was not run again:\n%s", intro, text), nil
		}
		if took+every > limit {
			return toolkit.Fail("%sStill not so after %s and %d runs. The last one:\n%s\nLook into what holds it up before waiting again.", intro, took.Round(time.Second), runs, text), nil
		}
		status.say(fmt.Sprintf("waiting on %s until: %s", target, args.Command))
		if err := sleep(ctx, every); err != nil {
			return adapter.ToolResult{}, err
		}
	}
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

// sleeps finds a sleep in command position.
var sleeps = regexp.MustCompile(`(?i)(?:^|[;&|\n({]|\b(?:do|then|else)\b)\s*(?:(?:sudo|command|time)\s+)*(?:/usr)?(?:/bin/)?(?:sleep|start-sleep)\s`)

// refuseSleep refuses a command that waits, as it holds a connection open and
// shows nothing while it does.
func refuseSleep(command string) error {
	if sleeps.MatchString(command) {
		return errSleep
	}
	return nil
}

var errSleep = errors.New("do not wait inside a command. Call ops_wait: it watches a Kubernetes object or repeats a read-only check, returns the moment it is so, and can also just pause")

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
