package app

import (
	"cmp"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/chatlog"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/clock"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/dashboard"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/overlay"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/pages"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/view"
)

// screen is what the frontend has, and what it is to be told next.
type screen struct {
	scr    *view.Screen
	next   []view.Patch
	merged strings.Builder
	// suggestions are for the word being written in the composer.
	suggestions []view.Option
	suggested   string
	title       string
	doingState  view.State
}

func (s *screen) init() { s.scr = view.NewScreen() }

func (s *screen) patch(p view.Patch) {
	// Text that streams in small pieces goes out as one.
	if n := len(s.next); p.Op == view.Grow && n > 0 && s.next[n-1].Op == view.Grow && s.next[n-1].ID == p.ID {
		if s.merged.Len() == 0 {
			s.merged.Grow(len(s.next[n-1].Text) + len(p.Text))
			if _, err := s.merged.WriteString(s.next[n-1].Text); err != nil {
				panic(err)
			}
		}
		if _, err := s.merged.WriteString(p.Text); err != nil {
			panic(err)
		}
		s.next[n-1].Text = s.merged.String()
	} else {
		s.merged.Reset()
		s.next = append(s.next, p)
	}
	s.scr.Apply(p)
}

func (s *screen) put(slot view.Slot, nodes ...view.Node) {
	if !view.Same(s.scr.Slots[slot], nodes) {
		s.patch(view.Patch{Op: view.Put, Slot: slot, Nodes: nodes})
	}
}

func (s *screen) effect(do, id, text string) {
	s.patch(view.Patch{Op: view.Effect, Do: do, ID: id, Text: text})
}

// take is what changed since it was last taken.
func (s *screen) take() []view.Patch {
	out := s.next
	s.next = nil
	s.merged.Reset()
	return out
}

// paint brings the screen in line with the state.
func (a *App) paint() {
	if a.run != nil {
		activity := a.run.Activity()
		a.painted = &activity
		defer func() { a.painted = nil }()
	}
	a.tick = clock.Frame{Now: a.currentTime(), Last: a.tick.Now}
	a.put(view.Top, a.headNodes()...)
	a.put(view.Aside, a.asideNodes()...)
	doing := a.doingNodes()
	a.put(view.Doing, doing...)
	a.put(view.Write, a.composer())
	a.put(view.Foot, a.footNodes()...)
	var dialog []view.Node
	if top := a.overlay.Top(); top != nil {
		if sel, ok := top.(*overlay.Selector); ok {
			sel.SetActions(a.dialogActions(sel))
		}
		dialog = append(dialog, top.Node())
	}
	a.put(view.Dialog, dialog...)
	var page []view.Node
	switch {
	case a.metricsPage != nil:
		page = a.metricsPage.Nodes()
	case a.usagePage != nil:
		page = a.usagePage.Nodes(&a.tick, a.usageInUse())
	}
	a.put(view.Page, page...)
	if keys := a.screenKeys(); !slices.Equal(keys, a.scr.Keys) {
		a.patch(view.Patch{Op: view.Keys, Keys: keys})
	}
	title := cmp.Or(strings.TrimSpace(a.sessionName), filepath.Base(a.opts.Cwd)) + " · endmin"
	if title != a.title {
		a.title = title
		a.effect(view.Title, "", title)
	}
	a.notifyChange(doing)
}

// notifyChange tells the user when the work stops or waits for them.
func (a *App) notifyChange(doing []view.Node) {
	state := view.Still
	if len(doing) > 0 {
		state = doing[0].State
	}
	was := a.doingState
	a.doingState = state
	switch {
	case state == view.Waiting && was != view.Waiting:
		a.effect(view.Notify, "", "Waiting for your answer")
	case state == view.Still && was != view.Still:
		a.effect(view.Notify, "", "Done")
	}
}

const (
	interruptLabel  = "interrupt"
	interruptAgain  = "press esc again to interrupt"
	interruptWindow = 3 * time.Second
)

// interruptArmed says the user asked to interrupt a moment ago, so asking
// again does it.
func (a *App) interruptArmed() bool {
	return !a.armedAt.IsZero() && a.currentTime().Sub(a.armedAt) <= interruptWindow
}

func text(tone view.Tone, words string) view.Node {
	return pages.Text(tone, words)
}

func (a *App) headNodes() []view.Node {
	out := []view.Node{
		{Kind: view.Text, Spans: []view.Span{{Tone: view.Accent, Text: "endmin"}, {Tone: view.Dim, Text: strings.TrimRight(" "+a.opts.Version, " ")}, {Tone: view.Dim, Text: " · operator on duty"}}},
		text(view.Plain, "An assistant for your code and your servers. Say what you want done, in your own words, and press enter."),
		text(view.Muted, `For example: "what does this project do?" · "the tests fail, find out why and fix it" · "why is web-1 slow?"`),
	}
	if a.modelStep() != "" {
		out = append(out, text(view.Warning, "First, connect an AI model: type /setup and press enter. It takes a minute."))
	}
	out = append(out, text(view.Dim, "/ for commands · @ to point at a file · /hotkeys for keys · /setup to set things up"))
	return []view.Node{{Kind: view.Emblem, Children: out}}
}

func (a *App) screenKeys() []view.Action {
	keys := []view.Action{
		{Do: "/model", Key: "ctrl+l", Label: "model"},
		{Do: doNextModel, Key: "ctrl+p", Label: "next model"},
		{Do: doPrevModel, Key: "ctrl+shift+p", Label: "previous model"},
		{Do: doNextEffort, Key: "shift+tab", Label: "effort"},
		{Do: view.OwnFold + chatlog.ClassTools, Key: "ctrl+o", Label: "unfold tools"},
		{Do: view.OwnFold + chatlog.ClassThinking, Key: "ctrl+t", Label: "fold thinking"},
		{Do: view.OwnEdit, Key: "ctrl+g", Label: "external editor"},
		{Do: "/metrics", Key: "alt+m", Label: "metrics"},
		{Do: "/usage", Key: "alt+u", Label: "plans & usage"},
	}
	if a.working() {
		keys = append(keys, view.Action{Do: doInterrupt, Key: "esc", Label: interruptLabel, Danger: true})
	}
	if len(a.pending) > 0 {
		keys = append(keys, view.Action{Do: doUnqueue, Key: "alt+up", Label: "take back what is queued"})
	}
	return keys
}

func (a *App) hotkeys() []chatlog.BlockRow {
	rows := []chatlog.BlockRow{
		{Label: "enter", Value: "send", Accent: true},
		{Label: "alt+enter", Value: "send after the work that goes on", Accent: true},
		{Label: "shift+enter", Value: "new line", Accent: true},
		{Label: "esc esc", Value: interruptLabel, Accent: true},
	}
	for _, key := range a.screenKeys() {
		if key.Do != doInterrupt {
			rows = append(rows, chatlog.BlockRow{Label: key.Key, Value: key.Label, Accent: true})
		}
	}
	for _, command := range a.commands() {
		rows = append(rows, chatlog.BlockRow{Label: command.name, Value: command.desc})
	}
	return rows
}

func (a *App) asideNodes() []view.Node {
	var out []view.Node
	for _, key := range slices.Sorted(maps.Keys(a.widgets)) {
		for _, line := range a.widgets[key] {
			out = append(out, text(view.Dim, line))
		}
	}
	for _, kind := range []pendingKind{pendingSteer, pendingFollow} {
		for _, item := range a.pending {
			if item.kind != kind {
				continue
			}
			label := "Steering"
			if kind == pendingFollow {
				label = "Follow-up"
			}
			out = append(out, text(view.Dim, "↳ "+label+": "+base.FirstLine(item.text)))
		}
	}
	return out
}

// doingNodes say what goes on. The frontend counts the seconds.
func (a *App) doingNodes() []view.Node {
	if !a.working() {
		return nil
	}
	now, activity := a.currentTime(), a.activity()
	node := view.Node{Kind: view.Status, Label: workVerb(a.workStart) + "…", State: view.Running, Since: view.Millis(a.workStart), Detail: activity.Doing}
	if a.transitioning && a.turns == 0 {
		node.Label = "Transitioning…"
		if a.transitionLabel != "" {
			node.Label = "Transitioning to " + a.transitionLabel + "…"
		}
	}
	// A quiet run still works: only a question stops it, and only then is it
	// the user's turn.
	switch quiet := activity.Quiet(now); {
	case activity.WaitingForUser:
		node.State, node.Label = view.Waiting, "Your turn: answer the question above"
	case quiet >= quietAfter:
		node.State, node.Label, node.Since = view.Quiet, "Still working, no output for", view.Millis(now.Add(-quiet).Truncate(time.Second))
		node.Detail = cmp.Or(activity.Doing, "the model is thinking") + " · nothing needed from you"
	}
	if a.run != nil {
		node.Actions = []view.Action{{Do: doInterrupt, Key: "esc", Label: interruptLabel}}
		if a.interruptArmed() {
			node.Detail, node.Actions[0].Label = interruptAgain, "interrupt now"
		}
	}
	return []view.Node{node}
}

// workVerbs say that the work goes on, one for each turn.
var workVerbs = [...]string{
	"Working", "Surveying", "Calibrating", "Charting", "Triangulating", "Assembling",
	"Reconnoitering", "Plotting", "Dispatching", "Synthesizing", "Deliberating",
	"Mapping", "Cross-checking", "Configuring", "Drafting", "Inspecting", "Orchestrating",
}

// workVerb stays the same for a turn, so the word does not flicker.
func workVerb(start time.Time) string {
	if start.IsZero() {
		return workVerbs[0]
	}
	return workVerbs[uint64(start.UnixNano()/int64(time.Millisecond))%uint64(len(workVerbs))]
}

func (a *App) composer() view.Node {
	node := view.Node{ID: "composer", Kind: view.Composer, Hint: "Say what you want done…", Do: view.Send}
	a.commands()
	node.Options = a.commandOptions
	if len(a.suggestions) > 0 {
		node.Children = []view.Node{{ID: "suggest", Kind: view.List, Value: a.suggested, Options: a.suggestions}}
	}
	return node
}

const maxSuggestions = 8

// suggest completes the name of a file.
func (a *App) suggest(query string) {
	a.suggested, a.suggestions = query, nil
	for _, name := range view.Rank(query, a.files, maxSuggestions) {
		a.suggestions = append(a.suggestions, view.Option{ID: name, Label: name})
	}
}

// footNodes are two rows: where the session is and how much of the plans is
// used, then what it used and which model works.
func (a *App) footNodes() []view.Node {
	activity := a.activity()
	place := view.Node{Kind: view.Row}
	if workflow := a.workflowName(); workflow != "" {
		tone := view.Accent
		if workflow == opsWorkflow {
			// Ops works on live systems, so it stands out.
			tone = view.Warning
		}
		// The workflows waiting below the one in front, which carry on
		// once it ended.
		var below []string
		if a.run != nil {
			if stack := a.activity().Stack; len(stack) > 1 {
				for _, frame := range stack[:len(stack)-1] {
					below = append(below, frame.Title)
				}
			}
		}
		if len(below) > 0 {
			place.Children = append(place.Children, view.Node{Kind: view.Text, Spans: []view.Span{{Text: workflowMark + strings.Join(below, stackSeparator) + stackSeparator, Tone: view.Muted}, {Text: a.workflowTitleOf(workflow), Tone: tone}}})
		} else {
			place.Children = append(place.Children, text(tone, workflowMark+a.workflowTitleOf(workflow)))
		}
	}
	where := chatlog.ShortenHome(a.opts.Cwd, a.opts.Home)
	a.tick.At(a.branchAt.Add(branchEvery))
	if a.branch != "" {
		where += " (" + a.branch + ")"
	}
	place.Children = append(place.Children, text(view.Muted, where))
	if stage := a.stage(); stage != "" {
		place.Children = append(place.Children, text(view.Muted, "• "+stage))
	}
	if a.run != nil {
		if n := a.activity().Leases; n > 0 {
			label := fmt.Sprintf(leasesFmt, n)
			if n == 1 {
				label = leaseOne
			}
			place.Children = append(place.Children, view.Node{Kind: view.Text, Spans: []view.Span{{Text: label, Tone: view.Muted}}, Do: "/" + core.CmdLeases})
		}
	}
	for _, spans := range a.quotaSpans() {
		place.Children = append(place.Children, view.Node{Kind: view.Text, Spans: spans, End: true, Do: "/usage"})
	}

	usage := activity.Usage
	status := a.modelStatus()
	if a.run == nil && a.opts.Backend != nil {
		usage.Window = a.opts.Backend.ContextWindow(status.Current)
	}
	about := ""
	if usage.Estimated {
		about = "~"
	}
	used := view.Node{Kind: view.Row}
	if usage.Input > 0 {
		used.Children = append(used.Children, text(view.Dim, "↑"+about+dashboard.Tokens(usage.Input)))
	}
	if usage.Output > 0 {
		used.Children = append(used.Children, text(view.Dim, "↓"+about+dashboard.Tokens(usage.Output)))
	}
	used.Children = append(used.Children, contextNode(usage, about))
	if activity.Cache.Cold {
		used.Children = append(used.Children, text(view.Warning, "cache cold"))
	}
	model := chatlog.ModelName(status.Current)
	if status.Leader != "" && a.run != nil {
		model = status.Leader + " " + model
	}
	if status.Effort != "" {
		model += " • " + status.Effort
	}
	model += a.accountFootSuffix(status.Current)
	if !chatlog.SameModel(status.Current, status.Lead) {
		model += " · preferred " + chatlog.ModelName(status.Lead)
	} else if status.Pinned != "" {
		model += " · pinned"
	}
	if status.Current == "" && a.modelStep() != "" {
		used.Children = append(used.Children, view.Node{Kind: view.Text, Text: "no AI model yet · /setup", Tone: view.Warning, End: true, Do: "/setup"})
	} else {
		used.Children = append(used.Children, view.Node{Kind: view.Text, Text: model, Tone: view.Dim, End: true, Do: "/model"})
	}
	if status.Worker != "" {
		used.Children = append(used.Children, view.Node{Kind: view.Text, Text: "Latest worker " + chatlog.ModelName(status.Worker), Tone: view.Dim, End: true, Do: "/model"})
	}
	out := []view.Node{place, used}

	var statuses []string
	for _, key := range slices.Sorted(maps.Keys(a.statuses)) {
		if status := strings.TrimSpace(a.statuses[key]); status != "" {
			statuses = append(statuses, status)
		}
	}
	if len(statuses) > 0 {
		out = append(out, text(view.Muted, strings.Join(statuses, " ")))
	}
	return out
}

func contextNode(usage core.Usage, about string) view.Node {
	if usage.Window <= 0 {
		return text(view.Dim, "0%")
	}
	percent := min(usage.Context*100/usage.Window, 100)
	tone := view.Dim
	switch {
	case percent > 90:
		tone = view.Error
	case percent > 70:
		tone = view.Warning
	}
	return text(tone, fmt.Sprintf("%s%d%%/%s", about, percent, dashboard.Tokens(usage.Window)))
}

// quotaSpans say in plain words what each plan in use has left: the limit
// closest to running out, or the credit left. Each opens the usage page.
func (a *App) quotaSpans() [][]view.Span {
	if len(a.quota) == 0 {
		return nil
	}
	var out [][]view.Span
	var seen []string
	models := a.quotaModels()
	for _, quota := range a.quota {
		// What was fetched for a model no longer in use waits for no answer.
		if slices.Contains(seen, quota.Group) || quota.Model != "" && !slices.Contains(models, quota.Model) {
			continue
		}
		seen = append(seen, quota.Group)
		if spans := quotaSummary(quota, &a.tick); spans != nil {
			out = append(out, spans)
		}
	}
	return out
}

// quotaSummary reads like "Claude OAuth: 54% of weekly limit used · resets
// in 2h 13m" or "DeepSeek: $3.36 credit left". A limit whose reset went by
// reads as refilled until the provider says more.
func quotaSummary(quota core.Quota, c *clock.Frame) []view.Span {
	pool := quotaPool(quota.Group)
	if len(quota.Buckets) == 0 {
		if quota.Balance == nil {
			return nil
		}
		tone := view.Dim
		if quota.Balance.Amount <= 0 {
			tone = view.Error
		}
		return []view.Span{{Text: pool + ": ", Tone: view.Dim}, {Text: pages.Money(quota.Balance.Amount, quota.Balance.Currency) + " credit left", Tone: tone}}
	}
	buckets := make([]agent.QuotaBucket, len(quota.Buckets))
	for i, bucket := range quota.Buckets {
		buckets[i] = pages.Refilled(bucket, c)
	}
	worst := slices.MaxFunc(buckets, func(x, y agent.QuotaBucket) int { return pages.Used(x) - pages.Used(y) })
	used := pages.Used(worst)
	tone := pages.UsedTone(used)
	if tone == view.Accent {
		tone = view.Dim
	}
	limit := strings.ToLower(pages.WindowName(worst.Window))
	if worst.Scope != "" {
		limit = worst.Scope + " " + limit
	}
	spans := []view.Span{{Text: pool + ": ", Tone: view.Dim}, {Text: fmt.Sprintf("%d%% of %s used", used, limit), Tone: tone}}
	if !worst.Reset.IsZero() {
		when := pages.ResetTime(worst.Reset, c.Now)
		if worst.Reset.Sub(c.Now) < 24*time.Hour {
			when = "in " + c.Until(worst.Reset)
		} else {
			c.At(worst.Reset.Add(-24 * time.Hour))
		}
		spans = append(spans, view.Span{Text: " · resets " + when, Tone: view.Dim})
	}
	return spans
}

const skillRefresh = 30 * time.Second

func (a *App) commands() []command {
	key := a.opts.AgentDir + "\x00" + a.opts.Cwd
	now := a.currentTime()
	if key != a.skillsKey || now.Sub(a.skillsAt) >= skillRefresh {
		a.commandCache = withSkills(commandList(a.opts.Cwd), a.skillsRead(a.opts.AgentDir, a.opts.Cwd))
		// Previous patches can still reference the old options.
		a.commandOptions = make([]view.Option, len(a.commandCache))
		for i, cmd := range a.commandCache {
			a.commandOptions[i] = view.Option{ID: cmd.name, Label: cmd.name, Detail: cmd.desc}
		}
		a.skillsKey = key
		a.skillsAt = now
	}
	return a.commandCache
}

func (a *App) invalidateSkills() {
	a.skillsKey, a.skillsAt = "", time.Time{}
}
