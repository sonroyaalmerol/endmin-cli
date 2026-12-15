package core

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
)

// CmdSecrets is the slash command that shows what is hidden from the models
// and lets the user change it.
const CmdSecrets = "secrets"

const (
	secretsTitleFmt   = "Hidden strings: %d. Found but allowed: %d.\nPick one to change it."
	secretsNoneFmt    = "Nothing that looks like a secret has turned up in this session."
	secretsAddOption  = "Hide another string…"
	secretsClearFmt   = "Forget the %d remembered \"not a secret\" answers"
	secretsDone       = "Done"
	secretsShow       = "Let the model see it"
	secretsHide       = "Hide it from the model"
	secretsAllowUse   = "Let the agent use it in commands, still hidden"
	secretsDenyUse    = "Stop commands from using it"
	secretsBack       = "Back"
	secretsHiddenFmt  = "%s is hidden from now on. Models that already read it in this session still know it: use /new to start clean, and change the secret if that matters."
	secretsShownFmt   = "The model sees %s the next time it reads it. This is remembered for later sessions."
	secretsClearedFmt = "Forgot the remembered answers. Strings that look like secrets are asked about again."
)

// requestSecrets opens /secrets beside the queue loop, so it works during a
// turn. A second request while it is open is ignored.
func (h *Host) requestSecrets() {
	if !h.HasUI() {
		h.emitError(h.SessionID(), "/"+CmdSecrets+" needs someone to answer")
		return
	}
	if !h.reviewing.CompareAndSwap(false, true) {
		return
	}
	if !h.spawn(func() {
		defer h.reviewing.Store(false)
		h.vault.review(h.driverCtx)
	}) {
		h.reviewing.Store(false)
	}
}

// secretView is one entry as /secrets lists it.
type secretView struct {
	entry  *secretEntry
	label  string
	hidden bool
	usable bool
}

// review lists the strings until the user is done.
func (v *secretVault) review(ctx context.Context) {
	for {
		views, hidden, remembered := v.views()
		options := make([]string, 0, len(views)+3)
		for _, view := range views {
			options = append(options, view.label)
		}
		options = append(options, secretsAddOption)
		clearOption := fmt.Sprintf(secretsClearFmt, remembered)
		if remembered > 0 {
			options = append(options, clearOption)
		}
		options = append(options, secretsDone)
		title := secretsNoneFmt
		if len(views) > 0 {
			title = fmt.Sprintf(secretsTitleFmt, hidden, len(views)-hidden)
		}
		answer, ok := v.host.Select(ctx, title, options)
		switch {
		case !ok || answer == secretsDone:
			return
		case answer == secretsAddOption:
			v.hideTyped(ctx)
		case answer == clearOption:
			if err := v.forgetAllowed(); err != nil {
				v.host.emitError(v.host.SessionID(), err.Error())
				return
			}
			v.host.Notify(LevelInfo, secretsClearedFmt)
		default:
			if i := slices.Index(options, answer); i >= 0 && i < len(views) {
				v.change(ctx, views[i])
			}
		}
	}
}

func (v *secretVault) views() (views []secretView, hidden, remembered int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.loadAllowed()
	for _, entry := range v.byName {
		if entry.own {
			continue
		}
		view := secretView{entry: entry, hidden: entry.verdict != notSecret, usable: entry.usable}
		state := "visible to the model"
		switch {
		case view.usable:
			state = "hidden, usable in commands"
		case view.hidden:
			state = "hidden"
		}
		if view.hidden {
			hidden++
		}
		view.label = fmt.Sprintf("%s: %s, %s", entry.name, preview(entry.value), state)
		views = append(views, view)
	}
	slices.SortFunc(views, func(a, b secretView) int { return cmp.Compare(a.label, b.label) })
	return views, hidden, len(v.allowed)
}

// change applies what the user picks for one string.
func (v *secretVault) change(ctx context.Context, view secretView) {
	var options []string
	switch {
	case !view.hidden:
		options = []string{secretsHide, secretsBack}
	case view.usable:
		options = []string{secretsDenyUse, secretsShow, secretsBack}
	default:
		options = []string{secretsShow, secretsAllowUse, secretsBack}
	}
	answer, ok := v.host.Select(ctx, view.label, options)
	if !ok || answer == secretsBack {
		return
	}
	v.mu.Lock()
	entry := view.entry
	switch answer {
	case secretsShow:
		entry.verdict, entry.usable = notSecret, false
	case secretsHide:
		entry.verdict = isSecret
	case secretsAllowUse:
		entry.verdict, entry.usable = isSecret, true
	case secretsDenyUse:
		entry.usable = false
	}
	v.changed()
	v.mu.Unlock()
	var err error
	switch answer {
	case secretsShow:
		err = v.rememberAllowed(entry.value)
		v.host.Notify(LevelInfo, fmt.Sprintf(secretsShownFmt, entry.name))
	case secretsHide:
		err = v.forgetAllowed(entry.value)
		v.host.Notify(LevelWarning, fmt.Sprintf(secretsHiddenFmt, entry.name))
	}
	if err != nil {
		v.host.emitError(v.host.SessionID(), err.Error())
	}
}

// hideTyped hides a string the scanner did not recognise, typed into a masked
// prompt.
func (v *secretVault) hideTyped(ctx context.Context) {
	answer, ok := v.host.requestUI(ctx, "secret", func(id string) uiRequest {
		return uiRequest{RequestID: id, Kind: "secret", Title: "Type or paste the string to hide from the models"}
	})
	value := strings.TrimSpace(answer.value)
	if !ok || !answer.ok || value == "" {
		return
	}
	v.mu.Lock()
	name := v.freeName("hidden")
	if known := v.byValue[value]; known != nil {
		name = known.name
		known.verdict, known.local = isSecret, false
		v.changed()
		v.mu.Unlock()
	} else {
		v.mu.Unlock()
		if err := v.store(name, value); err != nil {
			v.host.emitError(v.host.SessionID(), err.Error())
			return
		}
		v.mu.Lock()
		v.byName[name].usable = false
		v.mu.Unlock()
	}
	if err := v.forgetAllowed(value); err != nil {
		v.host.emitError(v.host.SessionID(), err.Error())
	}
	v.host.Notify(LevelWarning, fmt.Sprintf(secretsHiddenFmt, name))
}
