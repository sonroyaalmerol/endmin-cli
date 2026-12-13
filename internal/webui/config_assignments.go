package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/inventory"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
)

const (
	assignmentSlotPrefix       = "slot."
	assignmentAddPrefix        = "add."
	assignmentSettingKey       = "default.model"
	assignmentAgyRuntimeReason = "checked by the agy CLI at run time"
	agyModelsTimeout           = 3 * time.Second
)

type assignmentState struct {
	Error string
	Saved bool
	Dirty bool
}

type assignmentCatalog struct {
	entries  []views.AssignmentModel
	check    func(string, bool) (bool, string)
	listings []inventory.ProviderListing
}

func (c assignmentCatalog) runnable(key string, stage bool) (bool, string) {
	if c.check == nil {
		return false, "no model inventory is available"
	}
	return c.check(key, stage)
}

func (s *Server) modelConfig() modelconfig.Config {
	if s.opts.Settings == nil {
		return modelconfig.Config{}
	}
	cfg, err := s.opts.Settings.ModelConfig()
	if err != nil {
		return modelconfig.Config{}
	}
	return cfg
}

func (s *Server) activeDriver(cfg modelconfig.Config) string {
	if driver := strings.TrimSpace(cfg.Driver); driver != "" {
		return driver
	}
	if s.core != nil {
		return s.core.Driver()
	}
	return ""
}

func isAgyDriver(driver string) bool {
	return driver == "agy" || driver == "acp"
}

func (s *Server) assignmentCatalog(ctx context.Context) assignmentCatalog {
	cfg := s.modelConfig()
	resolver := llm.KeyResolver{Providers: cfg.Providers, AgentDir: s.opts.AgentDir}
	if s.opts.Settings != nil {
		resolver.Secrets = s.opts.Settings
	}
	api := inventory.APIRunnable(ctx, cfg, resolver)
	driver := s.activeDriver(cfg)
	agy := isAgyDriver(driver)
	var agyIDs map[string]bool
	check := func(key string, stage bool) (bool, string) {
		key = strings.TrimSpace(key)
		switch {
		case key == "":
			return false, "empty model key"
		case modelconfig.IsPattern(key):
			return false, "a pattern is not a model"
		case modelconfig.IsAntigravity(key):
			if agy {
				return true, ""
			}
			if stage {
				return false, "antigravity is not the active driver"
			}
			if agyIDs != nil {
				if agyIDs[modelconfig.AntigravityID(key)] {
					return true, ""
				}
				return false, "not listed by agy models"
			}
			return true, assignmentAgyRuntimeReason
		default:
			return api(key)
		}
	}
	keys := make([]string, 0, 16)
	seen := map[string]bool{}
	names := map[string]string{}
	add := func(key string) {
		key = strings.TrimSpace(key)
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		keys = append(keys, key)
	}
	if !agy && s.opts.AgyModels != nil {
		listCtx, cancel := context.WithTimeout(ctx, agyModelsTimeout)
		models, err := s.opts.AgyModels.Models(listCtx)
		cancel()
		if err == nil {
			agyIDs = make(map[string]bool, len(models))
			for _, model := range models {
				agyIDs[model.ID] = true
				add(modelconfig.AntigravityKey(model.ID))
			}
		}
	}
	for _, model := range s.cachedModels(ctx) {
		key := assignmentKey(model.ID, driver)
		if key == "" || !strings.Contains(key, "/") {
			continue
		}
		if name := strings.TrimSpace(model.Name); name != "" {
			names[key] = name
		}
		add(key)
	}
	var listings []inventory.ProviderListing
	if s.opts.ProviderModels != nil {
		listings = s.opts.ProviderModels.Models(ctx, s.providerTestDoer(), cfg, resolver)
		for _, listing := range listings {
			for _, id := range listing.Models {
				add(listing.Provider + "/" + id)
			}
		}
	}
	for _, stage := range []string{modelconfig.StageResearch, modelconfig.StageDesign, modelconfig.StagePlan, modelconfig.StageExecute} {
		for _, key := range cfg.Stages[stage] {
			add(key)
		}
	}
	for _, r := range role.All {
		for _, key := range cfg.Chain(r) {
			add(key)
		}
	}
	sort.Strings(keys)
	entries := make([]views.AssignmentModel, 0, len(keys))
	for _, key := range keys {
		provider, id, _ := strings.Cut(key, "/")
		if modelconfig.IsAntigravity(key) {
			provider = modelconfig.DriverProvider
		}
		label := inventory.ProviderLabel(provider)
		name := strings.TrimSpace(names[key])
		if name == "" {
			name = id
		}
		if label == "" {
			label = name
		} else if name != "" && name != label && label+" · "+name != key {
			label = label + " · " + name
		}
		entries = append(entries, views.AssignmentModel{Key: key, Label: label})
	}
	return assignmentCatalog{entries: entries, check: check, listings: listings}
}

func assignmentKey(id, driver string) string {
	id = strings.TrimSpace(id)
	switch {
	case id == "":
		return ""
	case strings.Contains(id, "/"):
		return id
	case driver == "agy" || driver == "acp":
		return modelconfig.AntigravityKey(id)
	default:
		return id
	}
}

func (s *Server) configAssignments(r *http.Request) views.AssignmentsCard {
	lists := map[string][]string{}
	if s.opts.Settings != nil {
		if cfg, err := s.opts.Settings.ModelConfig(); err == nil {
			for _, spec := range views.AssignmentSlotSpecs() {
				if spec.Stage {
					lists[spec.Name] = cfg.Stages[spec.Name]
				} else {
					lists[spec.Name] = cfg.Chain(role.Role(spec.Name))
				}
			}
		}
	}
	return s.assignmentsCard(r, lists, assignmentState{})
}

func (s *Server) assignmentsCard(r *http.Request, lists map[string][]string, state assignmentState) views.AssignmentsCard {
	cat := s.assignmentCatalog(r.Context())
	card := views.AssignmentsCard{Catalog: cat.entries, Listings: assignmentListings(cat.listings), Legacy: s.legacyDefaultModel(), Writable: s.remoteConfigWritable(r), Error: state.Error, Saved: state.Saved, Dirty: state.Dirty}
	for _, spec := range views.AssignmentSlotSpecs() {
		list := lists[spec.Name]
		rows := make([]views.AssignmentsRow, 0, len(list))
		for i, key := range list {
			ok, reason := cat.runnable(key, spec.Stage)
			rows = append(rows, views.AssignmentsRow{
				Position: i + 1,
				Key:      key,
				Runnable: ok,
				Reason:   reason,
				CanUp:    i > 0,
				CanDown:  i < len(list)-1,
			})
		}
		card.Slots = append(card.Slots, views.AssignmentsSlot{Name: spec.Name, Label: spec.Label, Hint: spec.Hint, Stage: spec.Stage, Rows: rows})
	}
	return card
}

func assignmentListings(listings []inventory.ProviderListing) []views.ProviderListingNote {
	out := make([]views.ProviderListingNote, 0, len(listings))
	for _, listing := range listings {
		label := inventory.ProviderLabel(listing.Provider)
		if label == "" {
			label = listing.Provider
		}
		out = append(out, views.ProviderListingNote{Label: label, Count: len(listing.Models), Err: listing.Err})
	}
	return out
}

func (s *Server) legacyDefaultModel() string {
	if s.opts.Settings == nil {
		return ""
	}
	value, err := s.opts.Settings.String(assignmentSettingKey)
	if err != nil {
		s.log.Warn("settings: read the default model", "error", err)
		return ""
	}
	return strings.TrimSpace(value)
}

func (s *Server) assignmentGate(w http.ResponseWriter, r *http.Request) bool {
	if s.opts.Settings == nil {
		s.fail(w, r, http.StatusNotFound, "Settings are not available")
		return false
	}
	if !s.remoteConfigWritable(r) {
		s.fail(w, r, http.StatusForbidden, "Config writes are not allowed for this client")
		return false
	}
	return true
}

func assignmentStatus(r *http.Request, status int) int {
	if r.Header.Get("HX-Request") == "true" {
		return http.StatusOK
	}
	return status
}

func (s *Server) renderAssignments(w http.ResponseWriter, r *http.Request, status int, lists map[string][]string, state assignmentState, message, level string) {
	card := s.assignmentsCard(r, lists, state)
	if message == "" {
		s.renderAt(w, r, status, views.AssignmentCard(card))
		return
	}
	s.renderAt(w, r, status, views.AssignmentCard(card), views.AssignmentToast(message, level))
}

func assignmentLists(form url.Values) (map[string][]string, error) {
	known := map[string]bool{}
	for _, name := range views.AssignmentSlotNames() {
		known[name] = true
	}
	for key := range form {
		if !strings.HasPrefix(key, assignmentSlotPrefix) {
			continue
		}
		name := strings.TrimPrefix(key, assignmentSlotPrefix)
		if !known[name] {
			return nil, modelFormError{field: key, detail: "unknown assignment slot"}
		}
	}
	lists := map[string][]string{}
	for _, name := range views.AssignmentSlotNames() {
		list := make([]string, 0, len(form[assignmentSlotPrefix+name]))
		seen := map[string]bool{}
		for _, raw := range form[assignmentSlotPrefix+name] {
			key := strings.TrimSpace(raw)
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			list = append(list, key)
		}
		if len(list) > 0 {
			lists[name] = list
		}
	}
	return lists, nil
}

func (s *Server) handleConfigAssignmentsEdit(w http.ResponseWriter, r *http.Request) {
	if !s.assignmentGate(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "Invalid form")
		return
	}
	lists, err := assignmentLists(r.PostForm)
	if err != nil {
		s.renderAssignments(w, r, assignmentStatus(r, http.StatusUnprocessableEntity), lists, assignmentState{Error: err.Error(), Dirty: true}, "", "")
		return
	}
	slot := strings.TrimSpace(r.URL.Query().Get("slot"))
	if !views.KnownAssignmentSlot(slot) {
		s.renderAssignments(w, r, assignmentStatus(r, http.StatusUnprocessableEntity), lists, assignmentState{Error: "unknown assignment slot", Dirty: true}, "", "")
		return
	}
	op := strings.TrimSpace(r.URL.Query().Get("op"))
	index, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("index")))
	if err != nil {
		index = 0
	}
	list, err := assignmentEdit(lists[slot], op, index, r.PostForm.Get(assignmentAddPrefix+slot))
	if err != nil {
		s.renderAssignments(w, r, assignmentStatus(r, http.StatusUnprocessableEntity), lists, assignmentState{Error: err.Error(), Dirty: true}, "", "")
		return
	}
	if len(list) == 0 {
		delete(lists, slot)
	} else {
		lists[slot] = list
	}
	s.renderAssignments(w, r, http.StatusOK, lists, assignmentState{Dirty: true}, "", "")
}

func assignmentEdit(list []string, op string, index int, model string) ([]string, error) {
	switch op {
	case "up":
		if index <= 0 || index >= len(list) {
			return nil, modelFormError{detail: "that model cannot move up"}
		}
		list[index-1], list[index] = list[index], list[index-1]
	case "down":
		if index < 0 || index >= len(list)-1 {
			return nil, modelFormError{detail: "that model cannot move down"}
		}
		list[index], list[index+1] = list[index+1], list[index]
	case "remove":
		if index < 0 || index >= len(list) {
			return nil, modelFormError{detail: "that model is no longer in the list"}
		}
		list = slices.Delete(list, index, index+1)
	case "add":
		key := strings.TrimSpace(model)
		provider, id, ok := strings.Cut(key, "/")
		if !ok || provider == "" || id == "" || strings.ContainsAny(key, " \t\r\n") {
			return nil, modelFormError{field: "add", detail: "enter a provider/model key"}
		}
		if !slices.Contains(list, key) {
			list = append(list, key)
		}
	default:
		return nil, modelFormError{detail: "unknown assignment operation"}
	}
	if list == nil {
		list = []string{}
	}
	return list, nil
}

func (s *Server) handleConfigAssignments(w http.ResponseWriter, r *http.Request) {
	if !s.assignmentGate(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "Invalid form")
		return
	}
	lists, err := assignmentLists(r.PostForm)
	if err != nil {
		s.renderAssignments(w, r, assignmentStatus(r, http.StatusUnprocessableEntity), lists, assignmentState{Error: err.Error(), Dirty: true}, "", "")
		return
	}
	cfg := s.modelConfig()
	cat := s.assignmentCatalog(r.Context())
	if err := s.validateAssignments(cfg, lists, cat); err != nil {
		s.renderAssignments(w, r, assignmentStatus(r, http.StatusUnprocessableEntity), lists, assignmentState{Error: err.Error(), Dirty: true}, "", "")
		return
	}
	doc, err := s.opts.Settings.ModelConfigDoc()
	if err != nil {
		s.renderAssignments(w, r, assignmentStatus(r, http.StatusUnprocessableEntity), lists, assignmentState{Error: err.Error(), Dirty: true}, "", "")
		return
	}
	top, err := decodeModelDoc(doc)
	if err != nil {
		s.renderAssignments(w, r, assignmentStatus(r, http.StatusUnprocessableEntity), lists, assignmentState{Error: err.Error(), Dirty: true}, "", "")
		return
	}
	stages := map[string][]string{}
	roles := map[string][]string{}
	for name, list := range lists {
		if modelconfig.ValidStage(name) {
			stages[name] = list
			continue
		}
		roles[name] = list
	}
	if err := setModelValue(top, "stages", stages); err != nil {
		s.renderAssignments(w, r, assignmentStatus(r, http.StatusUnprocessableEntity), lists, assignmentState{Error: err.Error(), Dirty: true}, "", "")
		return
	}
	if err := setModelValue(top, "roles", roles); err != nil {
		s.renderAssignments(w, r, assignmentStatus(r, http.StatusUnprocessableEntity), lists, assignmentState{Error: err.Error(), Dirty: true}, "", "")
		return
	}
	delete(top, "preferences")
	delete(top, "router")
	delete(top, "decider")
	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		s.renderAssignments(w, r, assignmentStatus(r, http.StatusUnprocessableEntity), lists, assignmentState{Error: err.Error(), Dirty: true}, "", "")
		return
	}
	if s.opts.Tenant != nil {
		sanitized, err := s.tenantModelDoc(r.Context(), out)
		if err != nil {
			s.renderAssignments(w, r, assignmentStatus(r, http.StatusUnprocessableEntity), lists, assignmentState{Error: err.Error(), Dirty: true}, "", "")
			return
		}
		out = sanitized
	}
	if err := s.opts.Settings.SetModelConfig(out); err != nil {
		s.renderAssignments(w, r, assignmentStatus(r, http.StatusUnprocessableEntity), lists, assignmentState{Error: err.Error(), Dirty: true}, "", "")
		return
	}
	if err := s.opts.Settings.Unset(assignmentSettingKey); err != nil {
		s.log.Warn("settings: drop the default model", "error", err)
	}
	s.modelsMu.Lock()
	s.modelsLoaded = false
	s.modelsMu.Unlock()
	s.invalidateProviderModels()
	message := "Saved the model assignments."
	if r.Header.Get("HX-Request") != "true" {
		http.Redirect(w, r, "/config", http.StatusSeeOther)
		return
	}
	s.renderAssignments(w, r, http.StatusOK, lists, assignmentState{Saved: true}, message, "ok")
}

func (s *Server) validateAssignments(cfg modelconfig.Config, lists map[string][]string, cat assignmentCatalog) error {
	driver := s.activeDriver(cfg)
	antigravityDriver := isAgyDriver(driver)
	for _, spec := range views.AssignmentSlotSpecs() {
		list := lists[spec.Name]
		if len(list) == 0 {
			continue
		}
		if spec.Stage && antigravityDriver {
			for _, key := range list {
				if !modelconfig.IsAntigravity(key) {
					return modelFormError{field: assignmentSlotPrefix + spec.Name, detail: spec.Label + ": the " + driver + " driver needs antigravity models, but " + key + " is a provider model"}
				}
			}
		}
		runnable := false
		reason := ""
		for _, key := range list {
			ok, why := cat.runnable(key, spec.Stage)
			if ok {
				runnable = true
				break
			}
			if reason == "" {
				reason = key + ": " + why
			}
		}
		if !runnable {
			return modelFormError{field: assignmentSlotPrefix + spec.Name, detail: spec.Label + ": no model in the list is runnable. " + reason}
		}
	}
	return nil
}
