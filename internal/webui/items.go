package webui

import (
	"fmt"
	"hash/fnv"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
)

type itemKind string

const (
	kindUser       itemKind = "user"
	kindAssistant  itemKind = "assistant"
	kindThought    itemKind = "thought"
	kindTool       itemKind = "tool"
	kindPermission itemKind = "permission"
	kindUIRequest  itemKind = "uirequest"
	kindNotice     itemKind = "notice"
	kindCheck      itemKind = "check"
)

type fileDiff = views.FileDiff
type toolView = views.ToolView
type permissionOptionView = views.PermissionOption
type permissionView = views.PermissionCard
type uiRequestView = views.UIRequestCard
type checkView = views.CheckView
type usageTotals = views.UsageTotals
type statusView = views.StatusView
type itemView = views.StreamItem

type item struct {
	ID         string
	RawID      string
	Kind       itemKind
	Index      int
	Updated    uint64
	Time       time.Time
	Mode       string
	Text       string
	Level      string
	Meta       string
	Lines      []string
	Tool       *toolView
	Permission *permissionView
	UI         *uiRequestView
	Check      *checkView
}

func (it *item) view() itemView {
	out := itemView{
		ID:      it.ID,
		Kind:    string(it.Kind),
		Index:   it.Index,
		Updated: it.Updated,
		Time:    it.Time,
		Mode:    it.Mode,
		Text:    it.Text,
		Level:   it.Level,
		Meta:    it.Meta,
		Lines:   append([]string(nil), it.Lines...),
	}
	if it.Tool != nil {
		tool := *it.Tool
		tool.Locations = append([]string(nil), it.Tool.Locations...)
		tool.Diffs = make([]fileDiff, 0, len(it.Tool.Diffs))
		for _, diff := range it.Tool.Diffs {
			copied := diff
			copied.Lines = append([]diffLine(nil), diff.Lines...)
			tool.Diffs = append(tool.Diffs, copied)
		}
		out.Tool = &tool
	}
	if it.Permission != nil {
		perm := *it.Permission
		perm.Options = append([]permissionOptionView(nil), it.Permission.Options...)
		out.Permission = &perm
	}
	if it.UI != nil {
		ui := *it.UI
		ui.Options = append([]string(nil), it.UI.Options...)
		out.UI = &ui
	}
	if it.Check != nil {
		check := *it.Check
		check.Checks = append([]string(nil), it.Check.Checks...)
		out.Check = &check
	}
	return out
}

func (r *record) resetChunks() {
	r.assistantItem = nil
	r.thoughtItem = nil
}

func (r *record) chunkItem(kind itemKind) *item {
	if kind == kindAssistant {
		if r.assistantItem == nil {
			r.assistantItem = r.newItem(kind, "")
		}
		return r.assistantItem
	}
	if r.thoughtItem == nil {
		r.thoughtItem = r.newItem(kind, "")
	}
	return r.thoughtItem
}

func (r *record) appendChunk(kind itemKind, time time.Time, text string) {
	if text == "" {
		return
	}
	it := r.chunkItem(kind)
	it.Text += text
	it.Time = time
	it.Updated = r.seq
}

func (r *record) newItem(kind itemKind, id string) *item {
	if id == "" {
		id = r.nextItemID(kind)
	}
	it := &item{ID: id, Kind: kind, Index: len(r.items), Updated: r.seq}
	r.items = append(r.items, it)
	return it
}

func (r *record) nextItemID(kind itemKind) string {
	r.ids[kind]++
	return string(kind) + "-" + strconv.Itoa(r.ids[kind])
}

func (r *record) findItem(id string) *item {
	for _, v := range slices.Backward(r.items) {
		if v.ID == id || v.RawID == id {
			return v
		}
	}
	return nil
}

func safeID(raw string) string {
	var b []byte
	changed := false
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b = utf8.AppendRune(b, r)
		default:
			b = append(b, '_')
			changed = true
		}
	}
	if len(b) == 0 {
		return "x"
	}
	id := string(b)
	if changed {
		id = fmt.Sprintf("%s-%08x", id, fnv32a(raw))
	}
	return id
}

func fnv32a(raw string) uint32 {
	digest := fnv.New32a()
	if _, err := digest.Write([]byte(raw)); err != nil {
		return 0
	}
	return digest.Sum32()
}
