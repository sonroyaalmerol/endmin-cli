package htmx

import (
	"net/http"

	"github.com/a-h/templ"
)

func IsRequest(r *http.Request) bool {
	return r.Header.Get("HX-Request") == "true"
}
func Render(w http.ResponseWriter, r *http.Request, fullPage, fragment templ.Component) error {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if IsRequest(r) {
		return fragment.Render(r.Context(), w)
	}
	return fullPage.Render(r.Context(), w)
}
func RenderFragment(w http.ResponseWriter, r *http.Request, status int, c templ.Component) error {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	return c.Render(r.Context(), w)
}
func Trigger(w http.ResponseWriter, event string) {
	w.Header().Set("HX-Trigger", event)
}
