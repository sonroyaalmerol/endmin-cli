package secrets

import (
	"cmp"
	"context"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"slices"
	"strings"
)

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

// secretView is one entry as /secrets lists it.
type secretView struct {
	entry  *secretEntry
	label  string
	hidden bool
	usable bool
}

// Review lists the strings that were flagged and lets the user change what
// happens to each, until they are done.
func (v *Keeper) Review(ctx context.Context) {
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
		answer, ok := v.operator.Select(ctx, title, options)
		switch {
		case !ok || answer == secretsDone:
			return
		case answer == secretsAddOption:
			v.hideTyped(ctx)
		case answer == clearOption:
			if err := v.forgetAllowed(); err != nil {
				v.operator.Notify("error", err.Error())
				return
			}
			v.operator.Notify(spec.LevelInfo, secretsClearedFmt)
		default:
			if i := slices.Index(options, answer); i >= 0 && i < len(views) {
				v.change(ctx, views[i])
			}
		}
	}
}

func (v *Keeper) views() (views []secretView, hidden, remembered int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.loadAllowed()
	for _, entry := range v.byValue {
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
func (v *Keeper) change(ctx context.Context, view secretView) {
	var options []string
	switch {
	case !view.hidden:
		options = []string{secretsHide, secretsBack}
	case view.usable:
		options = []string{secretsDenyUse, secretsShow, secretsBack}
	default:
		options = []string{secretsShow, secretsAllowUse, secretsBack}
	}
	answer, ok := v.operator.Select(ctx, view.label, options)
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
		v.operator.Notify(spec.LevelInfo, fmt.Sprintf(secretsShownFmt, entry.name))
	case secretsHide:
		err = v.forgetAllowed(entry.value)
		v.operator.Notify(spec.LevelWarning, fmt.Sprintf(secretsHiddenFmt, entry.name))
	}
	if err != nil {
		v.operator.Notify("error", err.Error())
	}
}

// hideTyped hides a string the scanner did not recognise, typed into a masked
// prompt.
func (v *Keeper) hideTyped(ctx context.Context) {
	value, ok := v.operator.AskSecret(ctx, "Type or paste the string to hide from the models")
	value = strings.TrimSpace(value)
	if !ok || value == "" {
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
			v.operator.Notify("error", err.Error())
			return
		}
		v.mu.Lock()
		v.byName[name].usable = false
		v.mu.Unlock()
	}
	if err := v.forgetAllowed(value); err != nil {
		v.operator.Notify("error", err.Error())
	}
	v.operator.Notify(spec.LevelWarning, fmt.Sprintf(secretsHiddenFmt, name))
}
