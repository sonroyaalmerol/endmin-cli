// Package scoped builds the rows and texts of the saved models of each part, and checks what a pool may hold.
package scoped

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/modelrow"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/overlay"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/pages"
)

const (
	poolActionCount = 3

	Custom      = "\x00custom"
	Add         = "\x00add"
	Copy        = "\x00copy"
	Reset       = "\x00clear"
	Entry       = "entry:"
	Effort      = "effort"
	Remove      = "remove"
	Up          = "up"
	Down        = "down"
	KeyFormat   = "provider/id"
	orderGroup  = "Tried in this order"
	changeGroup = "Change"
)

func SlotByRole(slots []settings.ConfigSlot, r spec.Role) (settings.ConfigSlot, bool) {
	for _, slot := range slots {
		if slot.Name == r.String() {
			return slot, true
		}
	}
	return settings.ConfigSlot{}, false
}

func PoolText(list []string, efforts map[string][]string) string {
	labels := make([]string, 0, len(list))
	for _, key := range list {
		labels = append(labels, modelrow.WithEffort(modelrow.ListedEffort(efforts, key)))
	}
	return strings.Join(labels, " → ")
}

func ShortPool(list []string, efforts map[string][]string) string {
	bases := make([]string, len(list))
	seen := make(map[string]int, len(list))
	for i, key := range list {
		bases[i], _ = modelrow.ListedEffort(efforts, key)
		seen[modelrow.Label(modelrow.Row{ID: bases[i]})]++
	}
	labels := make([]string, 0, len(list))
	for i, key := range list {
		_, effort := modelrow.ListedEffort(efforts, key)
		label := modelrow.Label(modelrow.Row{ID: bases[i]})
		if seen[label] > 1 {
			label = bases[i]
		}
		labels = append(labels, modelrow.WithEffort(label, effort))
	}
	return strings.Join(labels, " → ")
}

func summary(r spec.Role, slots []settings.ConfigSlot, session string, efforts map[string][]string) (string, string) {
	if slot, ok := SlotByRole(slots, r); ok && len(slot.List) > 0 {
		return ShortPool(slot.List, efforts), PoolText(slot.List, efforts)
	}
	for parent := r.Spec().Inherits; parent != ""; parent = parent.Spec().Inherits {
		if slot, found := SlotByRole(slots, parent); found && len(slot.List) > 0 {
			return "same as " + RoleName(parent), PoolText(slot.List, efforts)
		}
	}
	return "same as this conversation", cmp.Or(session, "none")
}

func RoleName(r spec.Role) string {
	about := r.Spec()
	if about.Leads && about.Scope != spec.ScopeConversation && about.Scope != spec.ScopeShared {
		return string(about.Scope) + " " + strings.ToLower(about.Label)
	}
	return about.Label
}

func hintFor(r spec.Role) string {
	about := r.Spec()
	hint := about.Hint
	if about.Leads {
		hint += " /model and Ctrl+P switch it for one conversation."
	}
	if about.Inherits == "" {
		return hint
	}
	return hint + " Empty, it uses the " + RoleName(about.Inherits) + " pool."
}

func Items(slots []settings.ConfigSlot, session string, efforts map[string][]string) []overlay.DialogItem {
	items := make([]overlay.DialogItem, 0, len(spec.AllRoles))
	for _, scope := range spec.Scopes {
		group := string(scope)
		for _, r := range spec.AllRoles {
			if r.Spec().Scope != scope {
				continue
			}
			short, full := summary(r, slots, session, efforts)
			items = append(items, overlay.DialogItem{
				ID:     r.String(),
				Label:  r.Spec().Label,
				Value:  short,
				Doc:    hintFor(r) + "\nUses " + full + ".",
				Search: r.String() + " " + r.Spec().Label + " " + string(scope),
				Group:  group,
			})
			group = ""
		}
	}
	return items
}

func PoolItems(r spec.Role, list []string, efforts map[string][]string) []overlay.DialogItem {
	items := make([]overlay.DialogItem, 0, len(list)+poolActionCount)
	unset := "model default"
	if r.Spec().Leads {
		unset = "session effort"
	}
	for i, key := range list {
		base, effort := modelrow.ListedEffort(efforts, key)
		provider, _, _ := pages.SplitModelID(base)
		doc := "Used first."
		if i > 0 {
			doc = "Used when the one above fails."
		}
		item := overlay.DialogItem{
			ID: Entry + strconv.Itoa(i), Label: fmt.Sprintf("%d. %s", i+1, modelrow.Label(modelrow.Row{ID: base})),
			Value: cmp.Or(effort, unset), Tag: "[" + provider + "]", Search: key,
			Doc: doc + " Enter to change its effort or place, or to remove it.",
		}
		if i == 0 {
			item.Group = orderGroup
		}
		items = append(items, item)
	}
	items = append(items,
		overlay.DialogItem{ID: Add, Label: "+ Add a model", Doc: "Add a model at the end, tried after the others.", Group: changeGroup},
		overlay.DialogItem{ID: Copy, Label: "Copy another part's models", Doc: "Use the same models as another part, to change from there."},
	)
	if len(list) > 0 {
		items = append(items, overlay.DialogItem{ID: Reset, Label: "Clear", Doc: emptyDoc(r) + "."})
	}
	return items
}

func PoolSubtitle(r spec.Role, slots []settings.ConfigSlot, session string, efforts map[string][]string) string {
	hint := r.Spec().Hint
	if slot, ok := SlotByRole(slots, r); ok && len(slot.List) > 0 {
		return hint
	}
	short, full := summary(r, slots, session, efforts)
	return hint + "\nNo models of its own: " + short + " (" + full + ")."
}

func EntryIndex(id string, list []string) (int, bool) {
	rest, ok := strings.CutPrefix(id, Entry)
	if !ok {
		return 0, false
	}
	index, err := strconv.Atoi(rest)
	return index, err == nil && index >= 0 && index < len(list)
}

func emptyDoc(r spec.Role) string {
	if parent := r.Spec().Inherits; parent != "" {
		return "Use the " + RoleName(parent) + " models instead"
	}
	return "Use the model of the conversation instead"
}

func AddItems(rows []modelrow.Row, r spec.Role, pool []string, efforts map[string][]string) []overlay.DialogItem {
	held := make(map[string][]string, len(pool))
	for _, key := range pool {
		base, effort := modelrow.ListedEffort(efforts, key)
		held[base] = append(held[base], effort)
	}
	items := make([]overlay.DialogItem, 0, len(rows)+1)
	for _, row := range rows {
		item := overlay.DialogItem{
			ID:     row.ID,
			Label:  modelrow.Label(row),
			Tag:    modelrow.Tag(row),
			Doc:    modelrow.Doc(row),
			Search: row.ID + " " + row.Name + " " + row.Description + " " + modelrow.Kind(row.ID),
		}
		switch levels, ok := held[row.ID]; {
		case ok:
			item.Current, item.Value = true, modelrow.WithEffort("added", strings.Join(slices.DeleteFunc(levels, func(l string) bool { return l == "" }), ", "))
		case r == spec.Classifier && !modelrow.Writes(row.ID):
			item.Value = "recommended"
		}
		items = append(items, item)
	}
	if r == spec.Classifier {
		slices.SortStableFunc(items, func(a, b overlay.DialogItem) int {
			return pages.BoolOrder(!modelrow.Writes(b.ID), !modelrow.Writes(a.ID))
		})
	}
	items = append(items, overlay.DialogItem{ID: Custom, Label: "Another model…", Doc: "Type its provider/id, for a model not listed."})
	return items
}

func Allows(r spec.Role, key string) bool {
	if !modelrow.Writes(key) && r != spec.Classifier {
		return false
	}
	return r.Spec().Antigravity || !spec.IsAntigravity(key)
}

func KeyError(r spec.Role, key string) string {
	switch {
	case !modelrow.Writes(key) && r != spec.Classifier:
		return key + " is a decision model, which writes no text: only the classifier can use it"
	case !r.Spec().Antigravity && spec.IsAntigravity(key):
		return "the " + r.String() + " cannot use antigravity models"
	}
	return "model must be " + KeyFormat
}

func AppendModel(list []string, id string) []string {
	if slices.Contains(list, id) {
		return list
	}
	return append(append([]string(nil), list...), id)
}

func ValidKey(key string) bool {
	provider, id, ok := strings.Cut(key, "/")
	return ok && provider != "" && id != "" && !strings.ContainsAny(key, " \t\r\n")
}
