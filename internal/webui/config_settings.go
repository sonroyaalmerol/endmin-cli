package webui

import (
	"encoding/json"
	"errors"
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

	"github.com/a-h/templ"
	"github.com/sonroyaalmerol/endmin-cli/internal/atomicfile"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/ui/primitives"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
)

const (
	settingsRemoteWrites  = "web.remote_config_writes"
	modelDriverRestartKey = "models.driver"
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
	if value, err := store.String("default.model"); err != nil {
		s.log.Warn("settings: read the default model", "error", err)
	} else {
		out.Model = value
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

func snapshotRestart(store *settings.Store, logger *slog.Logger, tenant bool) map[string]string {
	snapshot := map[string]string{}
	if store == nil {
		return snapshot
	}
	if tenant {
		snapshot[modelDriverRestartKey] = modelDriverValue(store, logger)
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
	snapshot[modelDriverRestartKey] = modelDriverValue(store, logger)
	return snapshot
}

func modelDriverValue(store *settings.Store, logger *slog.Logger) string {
	if store == nil {
		return ""
	}
	cfg, err := store.ModelConfig()
	if err != nil {
		logger.Warn("settings: read the model driver", "error", err)
		return ""
	}
	return cfg.Driver
}

func (s *Server) pendingRestart() []string {
	if s.opts.Settings == nil || s.restartSnapshot == nil {
		return nil
	}
	if s.opts.Tenant != nil {
		keys := make([]string, 0, 1)
		if previous, ok := s.restartSnapshot[modelDriverRestartKey]; ok {
			if current := modelDriverValue(s.opts.Settings, s.log); current != previous {
				keys = append(keys, modelDriverRestartKey)
			}
		}
		slices.Sort(keys)
		return keys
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
	if previous, ok := s.restartSnapshot[modelDriverRestartKey]; ok {
		if current := modelDriverValue(s.opts.Settings, s.log); current != previous {
			keys = append(keys, modelDriverRestartKey)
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
	if key == "driver" {
		if group, ok := s.configGroup(r, "driver"); ok {
			s.renderAt(w, r, status, banner, views.ConfigSettingGroup(group, key, errText, models))
			return
		}
	}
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
	if key == assignmentSettingKey {
		s.fail(w, r, http.StatusUnprocessableEntity, "The default model is set from the model assignments card")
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
	current := form.Driver
	if s.tenantDriver(current) != nil {
		current = ""
	}
	form.DriverOptions = s.tenantDriverOptions(current)
	form.HideAPIKeyEnv = true
}

func (s *Server) tenantDriverOptions(current string) []primitives.SelectOption {
	values := [][2]string{{"agy", "agy"}, {"api", "api"}}
	if s.opts.Tenant.AntigravityOff {
		values = [][2]string{{"api", "api"}}
	}
	return views.ConfigTextOptions(current, "default (server)", values)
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
		builtins := modelconfig.BuiltinProviders()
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
	info, err := os.Stat(antigravityTokenPath(home))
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
	path := antigravityTokenPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		s.renderAntigravityCard(w, r, http.StatusUnprocessableEntity, "Could not prepare the token folder: "+err.Error(), "")
		return
	}
	if err := atomicfile.Write(path, []byte(token), 0o600); err != nil {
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
	if err := os.Remove(antigravityTokenPath(home)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.renderAntigravityCard(w, r, http.StatusUnprocessableEntity, "Could not remove the token: "+err.Error(), "")
		return
	}
	if r.Header.Get("HX-Request") != "true" {
		http.Redirect(w, r, "/config", http.StatusSeeOther)
		return
	}
	s.renderAntigravityCard(w, r, http.StatusOK, "", "Removed the Antigravity login.")
}
