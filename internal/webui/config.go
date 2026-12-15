package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/a-h/templ"
	"github.com/sonroyaalmerol/endmin-cli/core"
	basepkg "github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	specpkg "github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	OIDCClientAuthBasic = "client_secret_basic"
	OIDCClientAuthPost  = "client_secret_post"

	OIDCDefaultSessionCookie = "endmin_session"
	OIDCDefaultSessionTTL    = 168 * time.Hour
	OIDCDefaultUsernameClaim = "preferred_username"
	OIDCDefaultSignedOutPath = "/signed-out"
	flowTTL                  = 10 * time.Minute
	refreshCooldown          = 30 * time.Second
	backchannelFreshness     = 5 * time.Minute
	replayTTL                = 10 * time.Minute
)

var (
	ErrOIDCInvalidConfig   = errors.New("oidcauth: the configuration is invalid")
	ErrOIDCInvalidState    = errors.New("oidcauth: the state does not match")
	ErrOIDCInvalidNonce    = errors.New("oidcauth: the nonce does not match")
	ErrOIDCDenied          = errors.New("oidcauth: the identity provider denied the login")
	ErrOIDCDisallowed      = errors.New("oidcauth: the account is not allowed")
	ErrOIDCDisabled        = errors.New("oidcauth: the account is disabled")
	ErrOIDCNoIDToken       = errors.New("oidcauth: the token response has no id_token")
	ErrOIDCSubjectMismatch = errors.New("oidcauth: the userinfo subject does not match the id token")
	ErrOIDCStaleLogin      = errors.New("oidcauth: the authentication is too old")
)

type OIDCConfig struct {
	Issuer                string
	ClientID              string
	ClientSecret          string
	RedirectURL           string
	Scopes                []string
	ClientAuth            string
	UsernameClaim         string
	AdminClaim            string
	AdminValues           []string
	AllowedClaim          string
	AllowedValues         []string
	Prompt                string
	MaxAge                time.Duration
	ACRValues             []string
	PostLogoutRedirectURL string
	ProviderName          string
	SessionCookie         string
	SessionTTL            time.Duration
	SecureCookies         bool
	SignedOutPath         string
	CookieKeyPath         string
}

func (c OIDCConfig) validate() (OIDCConfig, error) {
	c.Issuer = strings.TrimSpace(c.Issuer)
	c.ClientID = strings.TrimSpace(c.ClientID)
	c.RedirectURL = strings.TrimSpace(c.RedirectURL)
	c.ClientAuth = strings.ToLower(strings.TrimSpace(c.ClientAuth))
	c.UsernameClaim = strings.TrimSpace(c.UsernameClaim)
	c.AdminClaim = strings.TrimSpace(c.AdminClaim)
	c.AllowedClaim = strings.TrimSpace(c.AllowedClaim)
	c.SessionCookie = strings.TrimSpace(c.SessionCookie)
	c.SignedOutPath = strings.TrimSpace(c.SignedOutPath)
	if c.Issuer == "" || c.ClientID == "" || c.RedirectURL == "" {
		return c, ErrOIDCInvalidConfig
	}
	if c.ClientAuth == "" {
		c.ClientAuth = OIDCClientAuthBasic
	}
	switch c.ClientAuth {
	case OIDCClientAuthBasic, OIDCClientAuthPost:
	default:
		return c, ErrOIDCInvalidConfig
	}
	c.Scopes = normalizeScopes(c.Scopes)
	if c.UsernameClaim == "" {
		c.UsernameClaim = OIDCDefaultUsernameClaim
	}
	if c.SessionCookie == "" {
		c.SessionCookie = OIDCDefaultSessionCookie
	}
	if c.SessionTTL <= 0 {
		c.SessionTTL = OIDCDefaultSessionTTL
	}
	if c.SignedOutPath == "" {
		c.SignedOutPath = OIDCDefaultSignedOutPath
	}
	if !strings.HasPrefix(c.SignedOutPath, "/") || strings.HasPrefix(c.SignedOutPath, "//") {
		return c, ErrOIDCInvalidConfig
	}
	if c.MaxAge < 0 {
		return c, ErrOIDCInvalidConfig
	}
	c.ProviderName = strings.TrimSpace(c.ProviderName)
	if c.ProviderName == "" {
		c.ProviderName = c.Issuer
	}
	c.AdminValues = normalizeValues(c.AdminValues)
	c.AllowedValues = normalizeValues(c.AllowedValues)
	c.ACRValues = normalizeValues(c.ACRValues)
	return c, nil
}

func normalizeScopes(scopes []string) []string {
	out := make([]string, 0, len(scopes)+3)
	for _, scope := range scopes {
		scope = strings.TrimSpace(scope)
		if scope == "" || slices.Contains(out, scope) {
			continue
		}
		out = append(out, scope)
	}
	if len(out) == 0 {
		return []string{"openid", "profile", "email"}
	}
	if !slices.Contains(out, "openid") {
		out = append([]string{"openid"}, out...)
	}
	return out
}

func normalizeValues(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || slices.Contains(out, value) {
			continue
		}
		out = append(out, value)
	}
	return out
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	defaults := s.liveDefaults()
	page := views.ConfigPage{
		Page:           s.page(r.Context(), "Endmin // Config", "config"),
		AgentDir:       s.tenantLabel(s.opts.AgentDir),
		DefaultModel:   defaults.Model,
		DefaultEffort:  defaults.Effort,
		DefaultCwd:     s.tenantLabel(s.opts.DefaultCwd),
		AddDirs:        append([]string(nil), defaults.AddDirs...),
		PermissionWait: durationSetting(defaults.PermissionTimeout),
		CancelGrace:    durationSetting(defaults.CancelGrace),
		Models:         s.modelOptions(r.Context()),
		SettingsOn:     s.opts.Settings != nil,
		Writable:       s.remoteConfigWritable(r),
	}
	page.Groups, page.Skills = s.configGroups(r)
	page.Restart = s.configRestart(r)
	page.Secrets = s.configSecrets(r)
	page.ModelForm = s.configModelForm(r)
	page.Assignments = s.configAssignments(r)
	page.AntigravityOn = s.antigravityHome() != ""
	page.Antigravity = s.antigravityCard(r, "")
	page.Antigravity.Unavailable = r.URL.Query().Get("agy") == "unavailable"
	page.Quick = s.configQuickProvider(r)
	page.RoutingJSON, page.RoutingOK = readRouting(s.opts.AgentDir)
	for _, rec := range s.store.list() {
		page.PolicyCount += rec.policyViolations()
		if !page.ToolsKnown {
			if tools, ok := rec.latestTools(); ok {
				page.Tools = tools
				page.ToolsKnown = true
			}
		}
	}
	s.render(w, r, http.StatusOK, views.ConfigPageView(page))
}

func readRouting(agentDir string) (string, bool) {
	if agentDir == "" {
		return "", false
	}
	data, err := os.ReadFile(filepath.Join(agentDir, specpkg.ModelConfigFileName))
	if err != nil {
		return "", false
	}
	return prettyJSON(data), true
}

func prettyJSON(data []byte) string {
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, data, "", "  "); err != nil {
		return string(data)
	}
	return pretty.String()
}

type configGroupSpec struct {
	ID          string
	Title       string
	Description string
	Keys        []string
}

var configGroupSpecs = []configGroupSpec{
	{
		ID:          "run-defaults",
		Title:       "Run defaults",
		Description: "Applied to every run unless the run overrides them.",
		Keys:        []string{"default.effort", "permission.timeout", "cancel.grace", "add_dirs"},
	},
	{
		ID:          "web-server",
		Title:       "Web server",
		Description: "Listen address, concurrency and filesystem exposure.",
		Keys:        []string{"web.addr", "web.max_runs", "fs.advertise", "web.remote_config_writes"},
	},
	{
		ID:          "logging",
		Title:       "Logging",
		Description: "Server log verbosity.",
		Keys:        []string{"log.level"},
	},
}

func (s *Server) configGroups(r *http.Request) ([]views.ConfigGroup, []views.ConfigEntry) {
	if s.opts.Settings == nil {
		return nil, nil
	}
	entries, err := s.opts.Settings.Entries()
	if err != nil {
		s.log.Warn("settings: list entries", "error", err)
		return nil, nil
	}
	byKey := make(map[string]views.ConfigEntry, len(entries))
	skills := []views.ConfigEntry{}
	for _, entry := range entries {
		if s.opts.Tenant != nil && !tenantSettingWritable(entry.Key) {
			continue
		}
		if strings.HasPrefix(entry.Key, "skills.") {
			skills = append(skills, configEntry(entry, s.configEntryWritable(r, entry.Key)))
			continue
		}
		byKey[entry.Key] = configEntry(entry, s.configEntryWritable(r, entry.Key))
	}
	hidden := map[string]bool{"driver": true, "driver.command": true, "agy.path": true}
	used := map[string]bool{}
	groups := make([]views.ConfigGroup, 0, len(configGroupSpecs)+1)
	for _, spec := range configGroupSpecs {
		group := views.ConfigGroup{ID: spec.ID, Title: spec.Title, Description: spec.Description}
		for _, key := range spec.Keys {
			used[key] = true
			if hidden[key] {
				continue
			}
			if entry, ok := byKey[key]; ok {
				group.Entries = append(group.Entries, entry)
			}
		}
		if len(group.Entries) > 0 {
			groups = append(groups, group)
		}
	}
	other := views.ConfigGroup{ID: "other", Title: "Other", Description: "Settings without a dedicated group."}
	for _, entry := range entries {
		if used[entry.Key] || hidden[entry.Key] || strings.HasPrefix(entry.Key, "skills.") {
			continue
		}
		if s.opts.Tenant != nil && !tenantSettingWritable(entry.Key) {
			continue
		}
		other.Entries = append(other.Entries, byKey[entry.Key])
	}
	if len(other.Entries) > 0 {
		groups = append(groups, other)
	}
	return groups, skills
}

func (s *Server) configSecrets(r *http.Request) []views.ConfigSecret {
	if s.opts.Settings == nil {
		return nil
	}
	names, err := s.configSecretNames()
	if err != nil {
		s.log.Warn("settings: list secrets", "error", err)
		return nil
	}
	out := make([]views.ConfigSecret, 0, len(names))
	for _, name := range names {
		out = append(out, s.configSecretRow(r, name))
	}
	return out
}

func durationSetting(value time.Duration) string {
	if value <= 0 {
		return "driver default"
	}
	return value.String()
}

func runCountMessage(count int, past, empty string) string {
	switch count {
	case 0:
		return empty
	case 1:
		return past + " 1 run"
	default:
		return fmt.Sprintf("%s %d runs", past, count)
	}
}

func (s *Server) handleConfigRestart(w http.ResponseWriter, r *http.Request) {
	if s.opts.Settings == nil {
		s.fail(w, r, http.StatusNotFound, "Settings are not available")
		return
	}
	if !s.remoteConfigWritable(r) {
		s.fail(w, r, http.StatusForbidden, "Config writes are not allowed for this client")
		return
	}
	restart := s.opts.Restart
	if restart == nil {
		s.fail(w, r, http.StatusNotImplemented, "Restart is not supported by this process")
		return
	}
	address := s.restartAddress(s.pendingRestart())
	s.renderAt(w, r, http.StatusAccepted, views.ConfigRestarting(address, s.opts.Tenant != nil))
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	s.wg.Go(func() {
		if err := restart(); err != nil {
			s.log.Error("restart failed", "error", err)
		}
	})
}

func (s *Server) handleAbortAll(w http.ResponseWriter, r *http.Request) {
	aborted := 0
	for _, run := range s.core.Runs() {
		rec, _ := s.store.get(run.ID())
		s.abortRun(r.Context(), rec, run)
		aborted++
	}
	s.renderToast(w, r, runCountMessage(aborted, "Aborted", "No live runs to abort"), "ok")
}

func (s *Server) handleCloseFinished(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancel()
	closed := 0
	failed := 0
	for _, run := range s.core.Runs() {
		state := run.State()
		if state.Status != core.StatusIdle && state.Status != core.StatusFailed {
			continue
		}
		if err := run.Close(ctx); err != nil {
			failed++
			continue
		}
		closed++
	}
	message := runCountMessage(closed, "Closed", "No finished runs to close")
	level := "ok"
	if failed > 0 {
		message += fmt.Sprintf(" · %d failed", failed)
		level = "error"
	}
	s.renderToast(w, r, message, level)
}

const (
	settingsRemoteWrites = "web.remote_config_writes"
)

var tenantSettingKeys = []string{
	"default.effort",
	"permission.timeout",
	"cancel.grace",
	"skills.enabled",
}

func tenantSettingWritable(key string) bool {
	return slices.Contains(tenantSettingKeys, key)
}

type liveDefaults struct {
	Model             string
	Effort            string
	AddDirs           []string
	PermissionTimeout time.Duration
	CancelGrace       time.Duration
}

// liveDefaults reads the run defaults from the settings store on every call so an
// edit in the CLI or TUI shows up on the next rendered page.
func (s *Server) liveDefaults() liveDefaults {
	out := liveDefaults{
		Model:             s.opts.DefaultModel,
		Effort:            s.opts.DefaultEffort,
		AddDirs:           append([]string(nil), s.opts.AddDirs...),
		PermissionTimeout: s.opts.PermissionTimeout,
		CancelGrace:       s.opts.CancelGrace,
	}
	store := s.opts.Settings
	if store == nil {
		return out
	}
	if chain := s.modelConfig().Chain(spec.Primary); len(chain) > 0 {
		out.Model = chain[0]
	}
	if value, err := store.String("default.effort"); err != nil {
		s.log.Warn("settings: read the default effort", "error", err)
	} else {
		out.Effort = value
	}
	if value, err := store.List("add_dirs"); err != nil {
		s.log.Warn("settings: read the add dirs", "error", err)
	} else if s.opts.Tenant == nil {
		out.AddDirs = value
	}
	if value, err := store.Duration("permission.timeout"); err != nil {
		s.log.Warn("settings: read the permission timeout", "error", err)
	} else {
		out.PermissionTimeout = value
	}
	if value, err := store.Duration("cancel.grace"); err != nil {
		s.log.Warn("settings: read the cancel grace", "error", err)
	} else {
		out.CancelGrace = value
	}
	return out
}

func loopbackRemote(addr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		host = strings.TrimSpace(addr)
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

func (s *Server) remoteConfigWritable(r *http.Request) bool {
	if s.opts.Settings == nil {
		return false
	}
	if s.opts.Tenant != nil {
		return true
	}
	if loopbackRemote(r.RemoteAddr) {
		return true
	}
	allow, err := s.opts.Settings.Bool(settingsRemoteWrites)
	if err != nil {
		s.log.Warn("settings: read the remote config write setting", "error", err)
		return false
	}
	return allow
}

func (s *Server) configWritable(r *http.Request, key string) bool {
	if s.opts.Settings == nil || key == settingsRemoteWrites {
		return false
	}
	def, ok := settings.Lookup(key)
	if !ok {
		return false
	}
	if s.opts.Tenant != nil {
		return tenantSettingWritable(key)
	}
	if loopbackRemote(r.RemoteAddr) {
		return true
	}
	if !def.RemoteWritable {
		return false
	}
	return s.remoteConfigWritable(r)
}

func configEntry(entry settings.Entry, writable bool) views.ConfigEntry {
	return views.ConfigEntry{
		Key:      entry.Key,
		Value:    entry.Value,
		Source:   entry.Source.String(),
		Apply:    entry.Apply.String(),
		Kind:     entry.Kind.String(),
		Doc:      entry.Doc,
		Default:  entry.Default,
		Enum:     slices.Clone(entry.Enum),
		Flag:     entry.Source == settings.SourceFlag,
		Writable: writable && entry.Source != settings.SourceFlag,
	}
}

func snapshotRestart(store *settings.Store, logger *slog.Logger, _ bool) map[string]string {
	snapshot := map[string]string{}
	if store == nil {
		return snapshot
	}
	for _, def := range settings.Defs() {
		if def.Apply != settings.ApplyRestart {
			continue
		}
		entry, err := store.Get(def.Key)
		if err != nil {
			logger.Warn("settings: snapshot the restart value", "key", def.Key, "error", err)
			continue
		}
		snapshot[def.Key] = entry.Value
	}
	return snapshot
}

func (s *Server) pendingRestart() []string {
	if s.opts.Settings == nil || s.restartSnapshot == nil {
		return nil
	}
	keys := make([]string, 0, len(s.restartSnapshot))
	for _, def := range settings.Defs() {
		if def.Apply != settings.ApplyRestart {
			continue
		}
		entry, err := s.opts.Settings.Get(def.Key)
		if err != nil {
			s.log.Warn("settings: read the restart value", "key", def.Key, "error", err)
			continue
		}
		if s.restartSnapshot[def.Key] != entry.Value {
			keys = append(keys, def.Key)
		}
	}
	slices.Sort(keys)
	return keys
}

func (s *Server) configRestart(r *http.Request) views.ConfigRestart {
	keys := s.pendingRestart()
	return views.ConfigRestart{
		Keys:      keys,
		CanSubmit: len(keys) > 0 && s.opts.Restart != nil && s.remoteConfigWritable(r),
		Supported: s.opts.Restart != nil,
		Tenant:    s.opts.Tenant != nil,
	}
}

func (s *Server) restartAddress(keys []string) string {
	if s.opts.Settings == nil || !slices.Contains(keys, "web.addr") {
		return ""
	}
	addr, err := s.opts.Settings.String("web.addr")
	if err != nil {
		s.log.Warn("settings: read the listen address", "error", err)
		return ""
	}
	return addr
}

func (s *Server) configEntryWritable(r *http.Request, key string) bool {
	if s.opts.Tenant != nil {
		return tenantSettingWritable(key)
	}
	if !s.remoteConfigWritable(r) {
		return false
	}
	if loopbackRemote(r.RemoteAddr) {
		return s.configWritable(r, key)
	}
	def, ok := settings.Lookup(key)
	return ok && def.RemoteWritable
}

func (s *Server) configSettingEntry(r *http.Request, key string) (views.ConfigEntry, error) {
	entry, err := s.opts.Settings.Get(key)
	if err != nil {
		return views.ConfigEntry{}, err
	}
	return configEntry(entry, s.configEntryWritable(r, key)), nil
}

func (s *Server) renderConfigSetting(w http.ResponseWriter, r *http.Request, status int, key, errText string) {
	entry, err := s.configSettingEntry(r, key)
	if err != nil {
		entry = views.ConfigEntry{Key: key, Writable: s.configEntryWritable(r, key), Kind: "string"}
		if def, ok := settings.Lookup(key); ok {
			entry.Kind = def.Kind.String()
			entry.Doc = def.Doc
			entry.Default = def.Default
			entry.Enum = slices.Clone(def.Enum)
		}
	}
	banner := views.ConfigRestartBanner(s.configRestart(r), true)
	models := s.modelOptions(r.Context())
	s.renderAt(w, r, status, banner, views.ConfigSettingField(entry, errText, models))
}

func (s *Server) renderAt(w http.ResponseWriter, r *http.Request, status int, components ...templ.Component) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	for _, component := range components {
		if err := component.Render(r.Context(), w); err != nil {
			s.log.Error("render failed", "error", err, "path", r.URL.Path)
			return
		}
	}
}

func (s *Server) configGuard(w http.ResponseWriter, r *http.Request, key string) bool {
	if s.opts.Settings == nil {
		s.fail(w, r, http.StatusNotFound, "Settings are not available")
		return false
	}
	if _, ok := settings.Lookup(key); !ok {
		s.fail(w, r, http.StatusNotFound, "Unknown setting "+key)
		return false
	}
	if !s.configWritable(r, key) {
		s.fail(w, r, http.StatusForbidden, "Config writes are not allowed for this client")
		return false
	}
	return true
}

func configFormValue(r *http.Request) (string, error) {
	if _, ok := r.PostForm["list"]; !ok {
		return r.FormValue("value"), nil
	}
	items := make([]string, 0, len(r.PostForm["item"]))
	for _, item := range r.PostForm["item"] {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		items = append(items, item)
	}
	encoded, err := json.Marshal(items)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func (s *Server) handleConfigSetting(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.configGuard(w, r, key) {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "Invalid form")
		return
	}
	value, err := configFormValue(r)
	if err != nil {
		s.renderConfigSetting(w, r, http.StatusUnprocessableEntity, key, err.Error())
		return
	}
	if err := s.opts.Settings.Set(key, value); err != nil {
		s.renderConfigSetting(w, r, http.StatusUnprocessableEntity, key, err.Error())
		return
	}
	if r.Header.Get("HX-Request") == "true" {
		s.renderConfigSetting(w, r, http.StatusOK, key, "")
		return
	}
	http.Redirect(w, r, "/config", http.StatusSeeOther)
}

func (s *Server) handleConfigReset(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.configGuard(w, r, key) {
		return
	}
	if err := s.opts.Settings.Unset(key); err != nil {
		s.renderConfigSetting(w, r, http.StatusUnprocessableEntity, key, err.Error())
		return
	}
	if r.Header.Get("HX-Request") == "true" {
		s.renderConfigSetting(w, r, http.StatusOK, key, "")
		return
	}
	http.Redirect(w, r, "/config", http.StatusSeeOther)
}

func (s *Server) handleConfigModels(w http.ResponseWriter, r *http.Request) {
	if s.opts.Settings == nil {
		s.fail(w, r, http.StatusNotFound, "Settings are not available")
		return
	}
	if !s.remoteConfigWritable(r) {
		s.fail(w, r, http.StatusForbidden, "Config writes are not allowed for this client")
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "Invalid form")
		return
	}
	var form views.ConfigModelForm
	if raw, ok := r.PostForm["doc"]; ok {
		doc := ""
		if len(raw) > 0 {
			doc = raw[0]
		}
		form = modelFormFromDoc([]byte(doc))
		if s.opts.Tenant != nil {
			sanitized, err := s.tenantModelDoc(r.Context(), []byte(doc))
			if err != nil {
				form.Error = err.Error()
				s.renderModelSection(w, r, http.StatusUnprocessableEntity, form)
				return
			}
			doc = string(sanitized)
		}
		if err := s.opts.Settings.SetModelConfig([]byte(doc)); err != nil {
			form.Error = err.Error()
			s.renderModelSection(w, r, http.StatusUnprocessableEntity, form)
			return
		}
	} else {
		form = modelFormFromValues(r.PostForm)
		base, err := s.opts.Settings.ModelConfigDoc()
		if err != nil {
			form.Error = err.Error()
			s.renderModelSection(w, r, http.StatusUnprocessableEntity, form)
			return
		}
		doc, err := modelDocFromForm(base, r.PostForm)
		if err != nil {
			form.Error = err.Error()
			s.renderModelSection(w, r, http.StatusUnprocessableEntity, form)
			return
		}
		if s.opts.Tenant != nil {
			sanitized, err := s.tenantModelDoc(r.Context(), doc)
			if err != nil {
				form.Error = err.Error()
				s.renderModelSection(w, r, http.StatusUnprocessableEntity, form)
				return
			}
			doc = sanitized
		}
		if err := s.opts.Settings.SetModelConfig(doc); err != nil {
			form.Error = err.Error()
			s.renderModelSection(w, r, http.StatusUnprocessableEntity, form)
			return
		}
	}
	s.modelsMu.Lock()
	s.modelsLoaded = false
	s.modelsMu.Unlock()
	s.invalidateProviderModels()
	if r.Header.Get("HX-Request") != "true" {
		http.Redirect(w, r, "/config", http.StatusSeeOther)
		return
	}
	stored, err := s.opts.Settings.ModelConfigDoc()
	if err != nil {
		form.Error = err.Error()
		s.renderModelSection(w, r, http.StatusUnprocessableEntity, form)
		return
	}
	saved := modelFormFromDoc(stored)
	saved.Saved = true
	s.renderModelSection(w, r, http.StatusOK, saved)
}

func (s *Server) configModelForm(r *http.Request) views.ConfigModelForm {
	form := newModelForm()
	if s.opts.Settings != nil {
		doc, err := s.opts.Settings.ModelConfigDoc()
		if err != nil {
			s.log.Warn("settings: read the model config", "error", err)
			form.Error = err.Error()
		} else {
			form = modelFormFromDoc(doc)
		}
	}
	form.Models = s.modelOptions(r.Context())
	form.Writable = s.remoteConfigWritable(r)
	s.applyTenantModelForm(&form)
	return form
}

func (s *Server) applyTenantModelForm(form *views.ConfigModelForm) {
	if s.opts.Tenant == nil {
		return
	}
	form.HideAPIKeyEnv = true
}

func (s *Server) renderModelSection(w http.ResponseWriter, r *http.Request, status int, form views.ConfigModelForm) {
	form.Models = s.modelOptions(r.Context())
	form.Writable = s.remoteConfigWritable(r)
	s.applyTenantModelForm(&form)
	s.renderAt(w, r, status, views.ConfigModelSection(form), views.ConfigRestartBanner(s.configRestart(r), true))
}

func (s *Server) configSecretRow(r *http.Request, name string) views.ConfigSecret {
	row := views.ConfigSecret{Name: name, Writable: s.remoteConfigWritable(r)}
	if s.opts.Settings != nil {
		row.Set, row.Hint = s.opts.Settings.SecretStatus(name)
	}
	return row
}

func (s *Server) configSecretNames() ([]string, error) {
	names := []string{settings.SecretBrave}
	seen := map[string]bool{settings.SecretBrave: true}
	if s.opts.Tenant != nil {
		builtins := spec.BuiltinProviders()
		providers := make([]string, 0, len(builtins))
		for provider := range builtins {
			providers = append(providers, provider)
		}
		sort.Strings(providers)
		for _, provider := range providers {
			name := settings.ProviderSecretName(provider)
			if seen[name] {
				continue
			}
			seen[name] = true
			names = append(names, name)
		}
	}
	if cfg, err := s.opts.Settings.ModelConfig(); err == nil {
		providers := make([]string, 0, len(cfg.Providers))
		for provider := range cfg.Providers {
			providers = append(providers, provider)
		}
		slices.Sort(providers)
		for _, provider := range providers {
			name := settings.ProviderSecretName(provider)
			if seen[name] {
				continue
			}
			seen[name] = true
			names = append(names, name)
		}
	}
	stored, err := s.opts.Settings.SecretNames()
	if err != nil {
		return nil, err
	}
	slices.Sort(stored)
	for _, name := range stored {
		if seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	return names, nil
}

func (s *Server) handleConfigSecret(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	if s.opts.Settings == nil {
		s.fail(w, r, http.StatusNotFound, "Settings are not available")
		return
	}
	if !s.remoteConfigWritable(r) {
		s.fail(w, r, http.StatusForbidden, "Config writes are not allowed for this client")
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "Invalid form")
		return
	}
	remove := r.FormValue("action") == "delete"
	var err error
	if remove {
		err = s.opts.Settings.DeleteSecret(name)
	} else {
		err = s.opts.Settings.SetSecret(name, strings.TrimSpace(r.FormValue("value")))
	}
	row := s.configSecretRow(r, name)
	if err != nil {
		row.Error = err.Error()
		s.render(w, r, http.StatusUnprocessableEntity, views.ConfigSecretRow(row))
		return
	}
	s.invalidateProviderModels()
	if r.Header.Get("HX-Request") == "true" {
		s.render(w, r, http.StatusOK, views.ConfigSecretRow(row))
		return
	}
	http.Redirect(w, r, "/config", http.StatusSeeOther)
}

const maxAntigravityToken = 64 * 1024

func (s *Server) antigravityCard(r *http.Request, errText string) views.ConfigAntigravity {
	card := views.ConfigAntigravity{Writable: s.remoteConfigWritable(r), Error: errText, LoginAvailable: s.antigravityLoginAvailable()}
	home := s.antigravityHome()
	if home == "" {
		return card
	}
	info, err := os.Stat(settings.AgyTokenPath(home))
	if err != nil || info.IsDir() {
		return card
	}
	card.SignedIn = true
	card.Updated = info.ModTime().UTC().Format(time.RFC3339)
	card.Email = s.antigravityIdentity(home)
	return card
}

func (s *Server) renderAntigravityCard(w http.ResponseWriter, r *http.Request, status int, errText, message string) {
	card := views.ConfigAntigravityCard(s.antigravityCard(r, errText))
	if message == "" {
		s.renderAt(w, r, status, card)
		return
	}
	s.renderAt(w, r, status, card, views.ConfigAntigravityToast(message, "ok"))
}

func (s *Server) handleAntigravityToken(w http.ResponseWriter, r *http.Request) {
	home := s.antigravityHome()
	if home == "" {
		s.fail(w, r, http.StatusNotFound, "Antigravity sign-in is not available")
		return
	}
	if !s.remoteConfigWritable(r) {
		s.fail(w, r, http.StatusForbidden, "Config writes are not allowed for this client")
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "Invalid form")
		return
	}
	token := strings.TrimSpace(r.FormValue("token"))
	switch {
	case token == "":
		s.renderAntigravityCard(w, r, http.StatusUnprocessableEntity, "Paste the token contents first.", "")
		return
	case len(token) > maxAntigravityToken:
		s.renderAntigravityCard(w, r, http.StatusUnprocessableEntity, "The token exceeds the 64 KiB limit.", "")
		return
	}
	path := settings.AgyTokenPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		s.renderAntigravityCard(w, r, http.StatusUnprocessableEntity, "Could not prepare the token folder: "+err.Error(), "")
		return
	}
	if err := basepkg.WriteFileAtomic(path, []byte(token), 0o600); err != nil {
		s.renderAntigravityCard(w, r, http.StatusUnprocessableEntity, "Could not save the token: "+err.Error(), "")
		return
	}
	if r.Header.Get("HX-Request") != "true" {
		http.Redirect(w, r, "/config", http.StatusSeeOther)
		return
	}
	s.renderAntigravityCard(w, r, http.StatusOK, "", "Saved the Antigravity login.")
}

func (s *Server) handleAntigravityTokenDelete(w http.ResponseWriter, r *http.Request) {
	home := s.antigravityHome()
	if home == "" {
		s.fail(w, r, http.StatusNotFound, "Antigravity sign-in is not available")
		return
	}
	if !s.remoteConfigWritable(r) {
		s.fail(w, r, http.StatusForbidden, "Config writes are not allowed for this client")
		return
	}
	if err := os.Remove(settings.AgyTokenPath(home)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.renderAntigravityCard(w, r, http.StatusUnprocessableEntity, "Could not remove the token: "+err.Error(), "")
		return
	}
	if r.Header.Get("HX-Request") != "true" {
		http.Redirect(w, r, "/config", http.StatusSeeOther)
		return
	}
	s.renderAntigravityCard(w, r, http.StatusOK, "", "Removed the Antigravity login.")
}
