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
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/ui/primitives"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
)

const (
	assignmentSlotPrefix       = "slot."
	assignmentAddPrefix        = "add."
	assignmentSettingKey       = "default.model"
	assignmentAgyRuntimeReason = "checked by the agy CLI at run time"
	agyModelsTimeout           = 3 * time.Second
	assignmentOptionsPerGroup  = 50
	assignmentOptionsTotal     = 200
	assignmentCustomGroup      = "Custom"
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
	var agyErr error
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
			if s.opts.AgyModels == nil {
				return false, "antigravity models need the agy CLI, which is not available here"
			}
			if agyErr != nil {
				if stage {
					return false, "the agy CLI could not list its models: " + agyErr.Error()
				}
				return true, assignmentAgyRuntimeReason
			}
			if agyIDs != nil {
				if agyIDs[modelconfig.AntigravityID(key)] {
					return true, ""
				}
				return false, "the agy CLI does not list this model"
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
		if err != nil {
			agyErr = err
		} else {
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
	card := views.AssignmentsCard{Listings: assignmentListings(cat.listings), Legacy: s.legacyDefaultModel(), Writable: s.remoteConfigWritable(r), Error: state.Error, Saved: state.Saved, Dirty: state.Dirty}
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
		if !validAssignmentKey(key) {
			return nil, modelFormError{field: "add", detail: "enter a model id such as ollama-cloud/name or antigravity/name"}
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

func validAssignmentKey(key string) bool {
	provider, id, ok := strings.Cut(key, "/")
	return ok && provider != "" && id != "" && !strings.ContainsAny(key, " \t\r\n")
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
	cat := s.assignmentCatalog(r.Context())
	if err := s.validateAssignments(lists, cat); err != nil {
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

func (s *Server) validateAssignments(lists map[string][]string, cat assignmentCatalog) error {
	for _, spec := range views.AssignmentSlotSpecs() {
		list := lists[spec.Name]
		if len(list) == 0 {
			continue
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
			return modelFormError{field: assignmentSlotPrefix + spec.Name, detail: spec.Label + ": none of these models can run. " + reason}
		}
	}
	return nil
}

func assignmentGroupLabel(key string) string {
	provider, _, _ := strings.Cut(key, "/")
	if modelconfig.IsAntigravity(key) {
		provider = modelconfig.DriverProvider
	}
	label := inventory.ProviderLabel(provider)
	if label == "" {
		label = provider
	}
	return label
}

func assignmentSlotSpec(name string) (views.AssignmentSlotSpec, bool) {
	for _, spec := range views.AssignmentSlotSpecs() {
		if spec.Name == name {
			return spec, true
		}
	}
	return views.AssignmentSlotSpec{}, false
}

func assignmentOptionMeta(entry views.AssignmentModel, reason string) string {
	if reason != "" {
		return "checked at run time"
	}
	if _, name, ok := strings.Cut(entry.Label, " · "); ok {
		return name
	}
	return ""
}

func (s *Server) handleConfigAssignmentOptions(w http.ResponseWriter, r *http.Request) {
	if !s.assignmentGate(w, r) {
		return
	}
	slot := strings.TrimSpace(r.URL.Query().Get("slot"))
	spec, ok := assignmentSlotSpec(slot)
	if !ok {
		s.fail(w, r, http.StatusNotFound, "unknown assignment slot")
		return
	}
	typed := strings.TrimSpace(r.URL.Query().Get(assignmentAddPrefix + slot))
	query := strings.ToLower(typed)
	current := map[string]bool{}
	for _, raw := range r.URL.Query()[assignmentSlotPrefix+slot] {
		key := strings.TrimSpace(raw)
		if key != "" {
			current[key] = true
		}
	}
	cat := s.assignmentCatalog(r.Context())
	known := make(map[string]bool, len(cat.entries))
	grouped := map[string][]views.AssignmentModel{}
	for _, entry := range cat.entries {
		known[entry.Key] = true
		if current[entry.Key] {
			continue
		}
		if runnable, _ := cat.runnable(entry.Key, spec.Stage); !runnable {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(entry.Key), query) && !strings.Contains(strings.ToLower(entry.Label), query) {
			continue
		}
		group := assignmentGroupLabel(entry.Key)
		grouped[group] = append(grouped[group], entry)
	}
	groups := make([]string, 0, len(grouped))
	for group := range grouped {
		groups = append(groups, group)
	}
	sort.Strings(groups)
	if first := inventory.ProviderLabel(modelconfig.DriverProvider); first != "" {
		if index := slices.Index(groups, first); index > 0 {
			groups = append([]string{first}, append(groups[:index], groups[index+1:]...)...)
		}
	}
	options := make([]primitives.ComboboxOption, 0, 64)
	if typed != "" && !known[typed] && validAssignmentKey(typed) {
		options = append(options, primitives.ComboboxOption{Value: typed, Label: typed, Meta: "Use \"" + typed + "\"", Group: assignmentCustomGroup})
	}
	remaining := assignmentOptionsTotal - len(options)
	hidden := 0
	for _, group := range groups {
		entries := grouped[group]
		if remaining <= 0 {
			hidden += len(entries)
			continue
		}
		limit := min(len(entries), assignmentOptionsPerGroup, remaining)
		for _, entry := range entries[:limit] {
			_, reason := cat.runnable(entry.Key, spec.Stage)
			options = append(options, primitives.ComboboxOption{Value: entry.Key, Label: entry.Key, Meta: assignmentOptionMeta(entry, reason), Group: group})
		}
		hidden += len(entries) - limit
		remaining -= limit
	}
	if hidden > 0 {
		options = append(options, primitives.ComboboxOption{Label: strconv.Itoa(hidden) + " more, keep typing to narrow", Disabled: true})
	}
	if len(options) == 0 {
		options = append(options, primitives.ComboboxOption{Label: "No runnable models match", Disabled: true})
	}
	s.renderAt(w, r, http.StatusOK, primitives.ComboboxOptions(options))
}
