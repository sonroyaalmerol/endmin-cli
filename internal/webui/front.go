package webui

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/a-h/templ"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
)

const maxFrontBody = 1 << 20

type SaaSAuthenticator interface {
	Authenticate(http.ResponseWriter, *http.Request) (User, bool)
	LoginHandler(http.ResponseWriter, *http.Request)
	CallbackHandler(http.ResponseWriter, *http.Request) error
	Logout(http.ResponseWriter, *http.Request)
	BackChannelLogout(http.ResponseWriter, *http.Request)
	FrontChannelLogout(http.ResponseWriter, *http.Request)
	Name() string
	SignedOutPath() string
}

type SaaSFrontOptions struct {
	Accounts   *AccountStore
	Auth       SaaSAuthenticator
	Manager    *SaaSManager
	Logger     *slog.Logger
	ClaimAdmin bool
	Static     http.Handler
}

type SaaSFront struct {
	opts         SaaSFrontOptions
	log          *slog.Logger
	mux          *http.ServeMux
	handler      http.Handler
	assetVersion string
	static       http.Handler
}

func NewSaaSFront(opts SaaSFrontOptions) *SaaSFront {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	static := opts.Static
	if static == nil {
		static = StaticHandler()
	}
	f := &SaaSFront{
		opts:         opts,
		log:          opts.Logger,
		mux:          http.NewServeMux(),
		assetVersion: AssetVersion(),
		static:       static,
	}
	f.routes()
	var h http.Handler = f.mux
	h = f.withSecurity(h)
	h = f.withBodyLimit(h)
	h = f.withLogging(h)
	f.handler = h
	return f
}

func (f *SaaSFront) Handler() http.Handler {
	return f.handler
}

func (f *SaaSFront) routes() {
	cop := http.NewCrossOriginProtection()
	f.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if _, err := w.Write([]byte("ok\n")); err != nil {
			f.log.Warn("healthz write failed", "error", err)
		}
	})
	f.mux.Handle("GET /static/", f.static)
	f.mux.HandleFunc("GET /login", f.handleLogin)
	f.mux.HandleFunc("GET /auth/callback", f.handleCallback)
	f.mux.Handle("POST /logout", cop.Handler(http.HandlerFunc(f.handleLogout)))
	f.mux.HandleFunc("GET /signed-out", f.handleSignedOut)
	f.mux.HandleFunc("POST /auth/backchannel-logout", f.handleBackChannelLogout)
	f.mux.HandleFunc("GET /auth/frontchannel-logout", f.handleFrontChannelLogout)
	f.mux.HandleFunc("GET /admin/users", f.handleUsers)
	f.mux.Handle("POST /admin/users/{id}/{action}", cop.Handler(http.HandlerFunc(f.handleUserAction)))
	f.mux.HandleFunc("/", f.handleTenant)
}

func (f *SaaSFront) withSecurity(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; connect-src 'self'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

func (f *SaaSFront) withBodyLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, maxFrontBody)
		}
		next.ServeHTTP(w, r)
	})
}

func (f *SaaSFront) withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		recorder := &saasStatusRecorder{ResponseWriter: w}
		next.ServeHTTP(recorder, r)
		f.log.Info("request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", recorder.statusCode(),
			"bytes", recorder.bytes,
			"duration", time.Since(start),
		)
	})
}

type saasStatusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (w *saasStatusRecorder) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *saasStatusRecorder) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	written, err := w.ResponseWriter.Write(data)
	w.bytes += written
	return written, err
}

func (w *saasStatusRecorder) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *saasStatusRecorder) statusCode() int {
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}

func (f *SaaSFront) page(title, active string, user User, signedIn bool) views.Page {
	return views.Page{
		Title:        title,
		Active:       active,
		Repo:         "Tenant workspace",
		AssetVersion: f.assetVersion,
		Tenant:       signedIn,
		Username:     user.Username,
		Admin:        user.Admin,
	}
}

func (f *SaaSFront) handleLogin(w http.ResponseWriter, r *http.Request) {
	next := OIDCSafeNext(r.URL.Query().Get("next"))
	if r.URL.Query().Get("start") == "1" {
		f.opts.Auth.LoginHandler(w, r)
		return
	}
	page := views.AuthPage{
		Page:      f.page("Sign in // Endmin", "login", User{}, false),
		Provider:  f.opts.Auth.Name(),
		StartHref: "/login?start=1&next=" + url.QueryEscape(next),
		Next:      next,
	}
	f.render(w, r, http.StatusOK, views.LoginView(page))
}

func (f *SaaSFront) handleCallback(w http.ResponseWriter, r *http.Request) {
	if err := f.opts.Auth.CallbackHandler(w, r); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, ErrOIDCDisallowed) || errors.Is(err, ErrOIDCDisabled) {
			status = http.StatusForbidden
		}
		f.log.Warn("saas: authentication callback", "error", err)
		f.renderMessage(w, r, status, callbackMessage(err))
	}
}

func callbackMessage(err error) string {
	switch {
	case errors.Is(err, ErrOIDCDenied):
		return "Access was denied by the identity provider."
	case errors.Is(err, ErrOIDCDisabled):
		return "Your account is disabled."
	case errors.Is(err, ErrOIDCDisallowed):
		return "Your account is not allowed to use this workspace."
	case errors.Is(err, ErrOIDCInvalidState),
		errors.Is(err, ErrOIDCInvalidNonce),
		errors.Is(err, ErrOIDCStaleLogin):
		return "Your sign-in expired. Please try again."
	}
	return "Sign-in failed. Please try again."
}

func (f *SaaSFront) handleLogout(w http.ResponseWriter, r *http.Request) {
	f.opts.Auth.Logout(w, r)
}

func (f *SaaSFront) handleSignedOut(w http.ResponseWriter, r *http.Request) {
	page := views.AuthPage{
		Page:      f.page("Signed out // Endmin", "login", User{}, false),
		Provider:  f.opts.Auth.Name(),
		StartHref: "/login?start=1",
	}
	f.render(w, r, http.StatusOK, views.SignedOutView(page))
}

func (f *SaaSFront) handleBackChannelLogout(w http.ResponseWriter, r *http.Request) {
	f.opts.Auth.BackChannelLogout(w, r)
}

func (f *SaaSFront) handleFrontChannelLogout(w http.ResponseWriter, r *http.Request) {
	f.opts.Auth.FrontChannelLogout(w, r)
}

func (f *SaaSFront) handleUsers(w http.ResponseWriter, r *http.Request) {
	user, ok := f.authenticate(w, r)
	if !ok {
		return
	}
	if !user.Admin {
		http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
		return
	}
	f.renderUsers(w, r, user, "", "")
}

func (f *SaaSFront) handleUserAction(w http.ResponseWriter, r *http.Request) {
	actor, ok := f.authenticate(w, r)
	if !ok {
		return
	}
	if !actor.Admin {
		http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
		return
	}
	id := r.PathValue("id")
	target, err := f.opts.Accounts.User(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	notice := ""
	switch r.PathValue("action") {
	case "disable":
		err = f.opts.Accounts.SetDisabled(target.ID, true)
		if err == nil {
			f.opts.Manager.Evict(target.ID)
			notice = "User disabled."
		}
	case "enable":
		err = f.opts.Accounts.SetDisabled(target.ID, false)
		if err == nil {
			notice = "User enabled."
		}
	case "admin":
		if f.opts.ClaimAdmin {
			f.renderUsers(w, r, actor, "", "Administrators are managed by the identity provider claim.")
			return
		}
		admin := r.PostFormValue("admin") == "true"
		err = f.opts.Accounts.SetAdmin(target.ID, admin)
		if err == nil {
			if admin {
				notice = "Administrator granted."
			} else {
				notice = "Administrator revoked."
			}
		}
	default:
		http.NotFound(w, r)
		return
	}
	if errors.Is(err, ErrLastAdmin) {
		f.renderUsers(w, r, actor, "", ErrLastAdmin.Error())
		return
	}
	if err != nil {
		f.log.Warn("saas: user action", "action", r.PathValue("action"), "error", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/admin/users?notice="+url.QueryEscape(notice), http.StatusSeeOther)
}

func (f *SaaSFront) renderUsers(w http.ResponseWriter, r *http.Request, actor User, notice, problem string) {
	users, err := f.opts.Accounts.Users()
	if err != nil {
		f.renderError(w, r, http.StatusInternalServerError, err)
		return
	}
	rows := make([]views.AdminUser, 0, len(users))
	for _, user := range users {
		last := "never"
		if !user.LastLogin.IsZero() {
			last = user.LastLogin.UTC().Format(time.RFC3339)
		}
		rows = append(rows, views.AdminUser{
			ID:        user.ID,
			Username:  user.Username,
			Email:     user.Email,
			Issuer:    user.Issuer,
			Admin:     user.Admin,
			Disabled:  user.Disabled,
			LastLogin: last,
		})
	}
	if notice == "" {
		notice = r.URL.Query().Get("notice")
	}
	page := views.UsersPage{
		Page:       f.page("Users // Endmin", "admin", actor, true),
		Users:      rows,
		ClaimAdmin: f.opts.ClaimAdmin,
		Notice:     notice,
		Error:      problem,
	}
	f.render(w, r, http.StatusOK, views.UsersView(page))
}

func (f *SaaSFront) authenticate(w http.ResponseWriter, r *http.Request) (User, bool) {
	user, ok := f.opts.Auth.Authenticate(w, r)
	if ok {
		return user, true
	}
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", loginURL(r))
		w.WriteHeader(http.StatusUnauthorized)
		return User{}, false
	}
	http.Redirect(w, r, loginURL(r), http.StatusSeeOther)
	return User{}, false
}

func loginURL(r *http.Request) string {
	return "/login?next=" + url.QueryEscape(r.URL.RequestURI())
}

func (f *SaaSFront) handleTenant(w http.ResponseWriter, r *http.Request) {
	user, ok := f.authenticate(w, r)
	if !ok {
		return
	}
	handler, err := f.opts.Manager.Handler(r.Context(), user)
	if err != nil {
		f.log.Error("saas: tenant handler", "user", user.ID, "error", err)
		f.renderError(w, r, http.StatusInternalServerError, err)
		return
	}
	ctx := WithIdentity(r.Context(), user.Username, user.Admin)
	handler.ServeHTTP(w, r.WithContext(ctx))
}

func (f *SaaSFront) renderError(w http.ResponseWriter, r *http.Request, status int, err error) {
	message := http.StatusText(status)
	if err != nil {
		if status >= http.StatusInternalServerError {
			f.log.Error("saas: request failed", "status", status, "error", err)
		} else {
			message = err.Error()
		}
	}
	f.renderMessage(w, r, status, message)
}

func (f *SaaSFront) renderMessage(w http.ResponseWriter, r *http.Request, status int, message string) {
	page := views.AuthPage{
		Page:    f.page("Request failed // Endmin", "login", User{}, false),
		Message: message,
	}
	f.render(w, r, status, views.ErrorView(page))
}

func (f *SaaSFront) render(w http.ResponseWriter, r *http.Request, status int, component templ.Component) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := component.Render(r.Context(), w); err != nil {
		f.log.Error("saas: render", "error", err)
	}
}
