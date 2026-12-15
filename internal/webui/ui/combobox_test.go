package ui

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

func TestComboboxOptionsEmptyRendersNothing(t *testing.T) {
	body := renderCombobox(t, ComboboxOptions(nil))
	if strings.Contains(body, "<ul") || strings.Contains(body, "data-ui-combo-option") {
		t.Fatalf("empty options rendered a list: %s", body)
	}
}
