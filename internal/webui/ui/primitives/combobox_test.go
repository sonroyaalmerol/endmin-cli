package primitives

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/a-h/templ"
)

func renderCombobox(t *testing.T, component templ.Component) string {
	t.Helper()
	var buf bytes.Buffer
	if err := component.Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	return buf.String()
}

func TestComboboxDefaultsToQ(t *testing.T) {
	body := renderCombobox(t, Combobox(ComboboxProps{ID: "picker", SearchURL: "/search"}))
	for _, want := range []string{`name="q"`, `data-ui-combo-value="true"`, `role="combobox"`, `aria-controls="picker-list"`, `hx-get="/search"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("default combobox is missing %q: %s", want, body)
		}
	}
	if strings.Contains(body, "data-ui-combo-submit") {
		t.Fatalf("the default combobox has a submit target: %s", body)
	}
	if strings.Contains(body, "hx-include") {
		t.Fatalf("the default combobox has hx-include: %s", body)
	}
}

func TestComboboxFreeModeAndTargets(t *testing.T) {
	body := renderCombobox(t, Combobox(ComboboxProps{
		ID:        "picker",
		InputName: "add.research",
		Free:      true,
		Include:   "[name='slot.research']",
		SubmitID:  "add-research",
		AriaLabel: "Add a model",
	}))
	for _, want := range []string{`name="add.research"`, `data-ui-combo-submit="add-research"`, `hx-include="[name=&#39;slot.research&#39;]"`, `aria-label="Add a model"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("free combobox is missing %q: %s", want, body)
		}
	}
	if strings.Contains(body, "data-ui-combo-value") {
		t.Fatalf("free mode still renders the hidden value input: %s", body)
	}
	if strings.Contains(body, `name="q"`) {
		t.Fatalf("free mode still names the input q: %s", body)
	}
}

func TestComboboxOptionsGroupHeadersAndDisabledRows(t *testing.T) {
	body := renderCombobox(t, ComboboxOptions([]ComboboxOption{
		{Value: "antigravity/a", Label: "antigravity/a", Group: "Antigravity", Meta: "Alpha"},
		{Value: "antigravity/b", Label: "antigravity/b", Group: "Antigravity"},
		{Value: "zai/glm-5", Label: "zai/glm-5", Group: "Z.ai", Meta: "checked at run time"},
		{Label: "3 more, keep typing to narrow", Disabled: true},
	}))
	if got := strings.Count(body, `role="presentation"`); got != 3 {
		t.Fatalf("presentation rows = %d, want 2 headers and 1 disabled row: %s", got, body)
	}
	if got := strings.Count(body, `data-ui-combo-option="true"`); got != 3 {
		t.Fatalf("selectable rows = %d, want 3: %s", got, body)
	}
	for _, want := range []string{"Antigravity", "Z.ai", "checked at run time", "3 more, keep typing to narrow", `role="listbox"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("options are missing %q: %s", want, body)
		}
	}
}

func TestComboboxOptionsEmptyRendersNothing(t *testing.T) {
	body := renderCombobox(t, ComboboxOptions(nil))
	if strings.Contains(body, "<ul") || strings.Contains(body, "data-ui-combo-option") {
		t.Fatalf("empty options rendered a list: %s", body)
	}
}
