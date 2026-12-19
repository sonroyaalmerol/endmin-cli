package app

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

// Backend is where runs come from.
type Backend interface {
	StartRun(ctx context.Context, task core.Task) (Runner, error)
	Models(ctx context.Context) ([]core.Model, error)
	Quota(ctx context.Context, models []string, fresh bool) ([]core.Quota, error)
	// ProviderQuota is what an account of a provider has left; an empty
	// account is the one in use.
	ProviderQuota(ctx context.Context, provider, account string, fresh bool) (core.ProviderQuota, error)
	UseAccount(provider, account string) error
	// Accounts are the accounts chosen, by provider, where one other than
	// the default is.
	Accounts() map[string]string
	// ContextWindow is the context window of model; zero when unknown.
	ContextWindow(model string) int64
	// Live are the runs going on, and Attach is one of them.
	Live() []core.State
	Attach(ctx context.Context, runID string) (Runner, error)
	// Stored are the saved runs not going on, of cwd or of every folder,
	// the latest first; Restore starts one again.
	Stored(cwd string, all bool) []core.StoredRun
	Restore(ctx context.Context, runID string) (Runner, error)
}

// Stream is a run's events, in order, until the run ends or Unsubscribe.
type Stream interface {
	Events() <-chan core.Event
	Unsubscribe()
}

// Runner is a run, which goes on when nobody watches.
type Runner interface {
	ID() string
	SetTitle(title string)
	// Attach is what the run published so far, and what it publishes next.
	Attach() ([]core.Event, Stream)
	FollowUp(ctx context.Context, text string) error
	SteerWith(ctx context.Context, text string, with core.Attached) error
	FollowUpWith(ctx context.Context, text string, with core.Attached) error
	ClearQueue(ctx context.Context) (core.Queue, error)
	Abort(ctx context.Context) error
	RespondPermission(requestID, optionID string) error
	RespondUI(id, value string, ok bool) error
	SetModel(ctx context.Context, model string) error
	Unpin(ctx context.Context) error
	SetEffort(ctx context.Context, effort string) error
	State() core.State
	Activity() core.Activity
	Checkpoint() core.Checkpoint
	Close(ctx context.Context) error
}

type coreBackend struct{ *core.Core }

// CoreBackend is c as a Backend.
func CoreBackend(c *core.Core) Backend { return coreBackend{c} }

type coreRun struct{ *core.Run }

func (r coreRun) Attach() ([]core.Event, Stream) {
	events, sub := r.Run.Attach()
	return events, sub
}

func ran(run *core.Run, err error) (Runner, error) {
	if err != nil {
		return nil, err
	}
	return coreRun{run}, nil
}

// StartRun starts a run that outlives the frontend that asked for it.
func (b coreBackend) StartRun(ctx context.Context, task core.Task) (Runner, error) {
	return ran(b.Core.StartRun(context.WithoutCancel(ctx), task))
}

func (b coreBackend) Live() []core.State {
	var out []core.State
	for _, run := range b.Runs() {
		out = append(out, run.State())
	}
	return out
}

func (b coreBackend) Attach(ctx context.Context, runID string) (Runner, error) {
	if run, err := b.Run(runID); err == nil {
		return coreRun{run}, nil
	}
	return b.Restore(ctx, runID)
}

func (b coreBackend) Restore(ctx context.Context, runID string) (Runner, error) {
	return ran(b.Core.Restore(context.WithoutCancel(ctx), runID))
}

func (b coreBackend) Stored(cwd string, all bool) []core.StoredRun {
	runs, err := b.StoredRuns()
	if err != nil {
		return nil
	}
	runs = slices.DeleteFunc(runs, func(r core.StoredRun) bool {
		_, err := b.Run(r.ID)
		return err == nil || !all && r.Info.Cwd != cwd
	})
	slices.SortFunc(runs, func(x, y core.StoredRun) int { return cmp.Compare(y.Updated.UnixNano(), x.Updated.UnixNano()) })
	return runs
}

// filesOf is what came with a message, as a run takes it.
func filesOf(files []view.File) (core.Attached, error) {
	var out core.Attached
	for _, file := range files {
		switch {
		case file.Path != "":
			out.Files = append(out.Files, core.Attachment{Label: file.Label, Path: file.Path})
		case strings.HasPrefix(file.Type, "image/"):
			img, err := llm.PrepareImage(file.Data)
			if err != nil {
				return out, fmt.Errorf("%s: %w", file.Name, err)
			}
			out.Images = append(out.Images, img)
		case utf8.Valid(file.Data):
			out.Files = append(out.Files, core.Attachment{Label: file.Label, Name: file.Name, Content: string(file.Data)})
		default:
			return out, fmt.Errorf("%s is neither text nor an image, and it is not on the daemon's machine", file.Name)
		}
	}
	return out, nil
}
