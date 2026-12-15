package endmin_test

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
)

type Call struct {
	Name string
	Args []string
	Opts endmin.RunOpts
}

type Runner struct {
	mu      sync.Mutex
	calls   []Call
	Handler func(call Call) (endmin.Result, error)
}

func OK(stdout string) endmin.Result {
	return endmin.Result{Stdout: stdout}
}

func (r *Runner) Run(_ context.Context, name string, args []string, opts endmin.RunOpts, onLine func(string)) (endmin.Result, error) {
	call := Call{Name: name, Args: slices.Clone(args), Opts: opts}
	r.mu.Lock()
	r.calls = append(r.calls, call)
	handler := r.Handler
	r.mu.Unlock()
	if handler == nil {
		return endmin.Result{}, nil
	}
	result, err := handler(call)
	if err != nil {
		return result, err
	}
	if onLine != nil {
		for line := range strings.SplitSeq(result.Stdout, "\n") {
			if line != "" {
				onLine(line)
			}
		}
	}
	return result, nil
}

func (r *Runner) Calls() []Call {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

func (r *Runner) Names() []string {
	calls := r.Calls()
	names := make([]string, 0, len(calls))
	for _, call := range calls {
		names = append(names, call.Name)
	}
	return names
}

func (r *Runner) Last() (Call, bool) {
	calls := r.Calls()
	if len(calls) == 0 {
		return Call{}, false
	}
	return calls[len(calls)-1], true
}

func (r *Runner) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = nil
}
