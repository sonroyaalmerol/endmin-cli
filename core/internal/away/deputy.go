package away

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/policy"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

type Host interface {
	Notify(level, message string)
	SetStatus(key, text string)
	Select(ctx context.Context, title string, options []string) (string, bool)
	Complete(ctx context.Context, req spec.CompleteRequest) (spec.CompleteResponse, error)
	Cwd() string
	Conversation() string
	LastRequest() (string, bool)
	Models() []string
	CurrentModel() string
	Idle() bool
	Spawn(fn func(ctx context.Context))
	RespondPermission(requestID, option string)
	Nudge(text string)
}

type Asked struct {
	Title       string
	Options     []string
	AboutSecret bool
	NeedsSecret bool
}

type Deputy struct {
	State
	host       Host
	secretsCmd string

	notesMu         sync.Mutex
	nextPromptNotes string
	midTurnNotes    string
	modeChangeNote  string
	modelThinksAway bool
}

func (d *Deputy) Bind(host Host, secretsCmd string) {
	d.host, d.secretsCmd = host, secretsCmd
}

func (d *Deputy) Restore(limit risk.Level) {
	d.Set(true, limit)
	d.host.SetStatus(Cmd, fmt.Sprintf(StatusFmt, limit))
	d.noteChange(true)
}

func (d *Deputy) Switch(on bool, limit risk.Level) {
	midTurn := on && !d.On() && !d.host.Idle()
	if midTurn {
		// Set lets go of the open questions, whose results are to carry the note.
		d.notesMu.Lock()
		d.modeChangeNote, d.modelThinksAway = "", true
		d.notesMu.Unlock()
		d.Tell(strings.TrimSpace(Note))
	}
	t := d.Set(on, limit)
	if on {
		d.host.SetStatus(Cmd, fmt.Sprintf(StatusFmt, limit))
		d.host.Notify(spec.LevelInfo, fmt.Sprintf(OnFmt, limit, limit.Covers()))
	} else {
		d.host.SetStatus(Cmd, "")
		d.host.Notify(spec.LevelInfo, Report(t.Decided, t.Missed, t.Hidden, d.secretsCmd))
	}
	if !t.Changed {
		return
	}
	for _, prompt := range t.Open {
		d.host.Spawn(func(ctx context.Context) { d.answerPermission(ctx, prompt) })
	}
	if !midTurn {
		d.noteChange(on)
	}
}

func (d *Deputy) noteChange(on bool) {
	d.notesMu.Lock()
	defer d.notesMu.Unlock()
	d.modeChangeNote = ""
	if on != d.modelThinksAway {
		d.modeChangeNote = strings.TrimSpace(map[bool]string{true: Note, false: BackNote}[on]) + "\n\n"
	}
}

func (d *Deputy) Tell(text string) {
	d.notesMu.Lock()
	defer d.notesMu.Unlock()
	if d.host.Idle() {
		d.nextPromptNotes += text + "\n\n"
		return
	}
	d.midTurnNotes += text + "\n\n"
}

func (d *Deputy) TakeTold() string {
	d.notesMu.Lock()
	defer d.notesMu.Unlock()
	told := strings.TrimSpace(d.midTurnNotes)
	d.midTurnNotes = ""
	return told
}

func (d *Deputy) Remind() {
	if !d.On() {
		return
	}
	note := strings.TrimSpace(Note) + "\n\n"
	d.notesMu.Lock()
	if !strings.Contains(d.nextPromptNotes, note) {
		d.nextPromptNotes += note
	}
	d.notesMu.Unlock()
}

func (d *Deputy) AddNote(text string) {
	d.notesMu.Lock()
	d.nextPromptNotes += text
	d.notesMu.Unlock()
}

func (d *Deputy) PendingNotes() string {
	d.notesMu.Lock()
	defer d.notesMu.Unlock()
	return d.nextPromptNotes
}

func (d *Deputy) TakeNotes() string {
	d.notesMu.Lock()
	defer d.notesMu.Unlock()
	notes := d.modeChangeNote + d.midTurnNotes + d.nextPromptNotes
	if d.modeChangeNote != "" {
		d.modelThinksAway = !d.modelThinksAway
	}
	d.nextPromptNotes, d.midTurnNotes, d.modeChangeNote = "", "", ""
	return notes
}

func (d *Deputy) LeftToModel() string {
	limit := d.Limit()
	return fmt.Sprintf(Decide, limit, limit.Covers())
}

func (d *Deputy) Answer(ctx context.Context, asked Asked) (string, bool) {
	back := d.Ends()
	if !d.On() {
		return "", false
	}
	about := base.Clip(asked.Title, TitleClip)
	if asked.AboutSecret {
		d.HideSecret()
		return "", false
	}
	if len(asked.Options) == 0 {
		if asked.NeedsSecret {
			d.leave(about + ": needs a secret")
		}
		return "", false
	}
	if level := risk.Of(ctx); level > d.Limit() {
		d.leave(fmt.Sprintf("%s: %s risk", about, level))
		d.Tell(fmt.Sprintf(Risky, about, level, d.Limit()))
		return "", false
	}
	key := asked.Title + "\x00" + strings.Join(asked.Options, "\x00")
	if d.Ask(key) {
		d.report(fmt.Sprintf("“%s”: not answered, as it was asked %d times before", about, Same))
		return "", false
	}
	askCtx, stop := context.WithCancel(ctx)
	var watcher sync.WaitGroup
	watcher.Add(1)
	go func() {
		defer watcher.Done()
		select {
		case <-back:
			stop()
		case <-askCtx.Done():
		}
	}()
	defer func() {
		stop()
		watcher.Wait()
	}()
	choice, reason, err := d.AskModel(askCtx, asked)
	select {
	case <-back:
		return "", false
	default:
	}
	if err != nil {
		if ctx.Err() == nil {
			d.report(fmt.Sprintf("“%s”: not answered, %v", about, err))
		}
		return "", false
	}
	d.report(fmt.Sprintf("“%s”: %s. %s", about, asked.Options[choice], strings.TrimSpace(reason)))
	return asked.Options[choice], true
}

func (d *Deputy) report(line string) {
	d.host.Notify(spec.LevelInfo, "While you are away: "+line)
	d.Decided(line)
}

func (d *Deputy) leave(about string) {
	if !d.Missed(about) {
		return
	}
	d.host.Notify(spec.LevelWarning, "While you are away, left for you: "+about+".")
}

func (d *Deputy) AskModel(ctx context.Context, asked Asked) (choice int, reason string, err error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	var text base.TextBuffer
	if said := d.host.Conversation(); said != "" {
		text.Add(said + "\n\n")
	}
	if request, ok := d.host.LastRequest(); ok {
		text.Add("<request>\n" + base.ClipBytes(request, Request) + "\n</request>\n\n")
	}
	text.Addf("The user accepts up to %s risk while they are away, which the harness has checked this question against.\n\n", d.Limit())
	text.Add("<question>\n" + base.ClipBytes(asked.Title, Question) + "\n</question>\n\nThe options:\n")
	for i, option := range asked.Options {
		text.Addf("%d. %s\n", i+1, option)
	}
	models := d.host.Models()
	if key := d.host.CurrentModel(); key != "" {
		models = append([]string{key}, slices.DeleteFunc(models, func(m string) bool { return m == key })...)
	}
	err = ErrAnswer
	for _, model := range models {
		provider, id, ok := strings.Cut(model, "/")
		if !ok || spec.IsPattern(model) {
			continue
		}
		response, askErr := d.host.Complete(ctx, spec.CompleteRequest{
			Model:          spec.ModelRef{Provider: provider, ID: id},
			SystemPrompt:   System.Text(),
			Messages:       []spec.Message{{Role: "user", Content: text.String()}},
			MaxTokens:      Reply,
			Reasoning:      "low",
			ResponseFormat: &spec.ResponseFormat{Type: "json_schema", Name: "answer", Schema: Schema, Strict: true},
		})
		if askErr != nil {
			if ctx.Err() != nil {
				return 0, "", ctx.Err()
			}
			err = fmt.Errorf("%s: %w", model, askErr)
			continue
		}
		body := ""
		for _, block := range response.Content {
			body += block.Text
		}
		if choice, reason, parseErr := ParseAnswer(body, len(asked.Options)); parseErr == nil {
			return choice, reason, nil
		}
		err = fmt.Errorf("%s: %w", model, ErrAnswer)
	}
	return 0, "", err
}

func (d *Deputy) DecidePermission(ctx context.Context, req agent.PermissionRequest) agent.Decision {
	if d.allowsTool(ctx, req.Request.ToolCall) {
		return agent.Decision{Verdict: agent.VerdictAllow}
	}
	return policy.RejectDecision("the user is away, and this was refused in their place; do it another way or go on without")
}

func (d *Deputy) allowsTool(ctx context.Context, call acp.ToolCallUpdate) bool {
	const allow, refuse = "Allow it", "Refuse it"
	title := fmt.Sprintf("The agent wants to use a tool (%s): %s\n\n%s", call.Kind, call.Title, base.ClipBytes(string(call.RawInput), Question/2))
	level := risk.Medium
	if call.Kind == acp.ToolKindDelete {
		level = risk.High
	}
	if command := policy.ShellCommandOf(call); command != "" {
		level = max(level, shell.Assess(shell.Sh, command, shell.Where{Root: d.host.Cwd()}).Level)
	}
	answer, ok := d.host.Select(risk.With(ctx, level), title, []string{allow, refuse})
	return ok && answer == allow
}

func (d *Deputy) Observe(event agent.Event) {
	if note := d.NotePermission(event); note.Safer {
		d.Tell(fmt.Sprintf(SaferTool, note.Title, risk.SaferWay))
	}
}

func (d *Deputy) answerPermission(ctx context.Context, prompt agent.PermissionPrompt) {
	allowed := d.allowsTool(ctx, prompt.ToolCall)
	option := ""
	for _, o := range prompt.Options {
		if allowed && o.Kind == acp.PermissionAllowOnce || !allowed && acp.IsRejectKind(o.Kind) {
			option = o.OptionID
			break
		}
	}
	d.host.RespondPermission(prompt.RequestID, option)
}

func (d *Deputy) GoOnAlone(reply string) {
	if !EndsWithQuestion(reply) {
		return
	}
	if d.TakeNudge() {
		d.host.Nudge(Nudge)
	}
}
