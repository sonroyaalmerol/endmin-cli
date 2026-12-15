package core

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/maphash"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/secretscan"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/remote"
)

const (
	// secretMinRunes keeps redaction meaningful: a two-letter value would
	// blank out every occurrence of two common letters.
	secretMinRunes = 4
	// secretEnvPrefix lets a headless run provide a secret up front:
	// ENDMIN_SECRET_DB_PASSWORD answers {{secret:db_password}}.
	secretEnvPrefix = "ENDMIN_SECRET_"
	secretTitleFmt  = "Secret %s: %s"

	// notSecretsFile remembers, as keyed hashes, the strings the user said
	// are not secrets. Secrets themselves are never written anywhere.
	notSecretsFile = "not-secrets.json"
	// askedPerQuestion bounds how many strings one question lists.
	askedPerQuestion = 8

	hideOne    = "Hide it from the model"
	allowOne   = "It is not a secret"
	hideAll    = "Hide all of them from the model"
	allowAll   = "None of them is a secret"
	askEach    = "Decide one by one"
	useSecret  = "Allow it in commands"
	keepHidden = "Don't allow it"
)

var (
	ErrSecretName     = errors.New("secret: a name is a letter followed by up to 63 letters, digits or underscores")
	ErrSecretNoUI     = errors.New("secret: no interactive client can ask for it; set " + secretEnvPrefix + "<NAME> before starting endmin-cli")
	ErrSecretNotGiven = errors.New("secret: the user did not enter it")
	ErrSecretShort    = fmt.Errorf("secret: values shorter than %d characters cannot be kept out of tool output", secretMinRunes)
	ErrSecretNewline  = errors.New("secret: values with line breaks are not supported")

	secretNamePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)
	lineNumber        = regexp.MustCompile(`^\s*\d+[\t:|]\s*`)
	placeholderRegex  = regexp.MustCompile(`\{\{secret:([A-Za-z][A-Za-z0-9_]{0,63})\}\}`)
)

// SecretPlaceholder is how a model and every tool result refer to a secret.
func SecretPlaceholder(name string) string {
	return remote.Placeholder(name)
}

// verdict is what is known about a string that looks like a secret.
type verdict int

const (
	undecided verdict = iota // hidden until the user says otherwise
	isSecret
	notSecret
)

// secretEntry is one string the vault hides, or was told not to.
type secretEntry struct {
	name    string
	value   string
	kind    string // what it looks like, for the question
	verdict verdict
	// usable says tools may bind the value into commands. A value found in
	// output is hidden but not usable until the user allows it.
	usable bool
	// local says the value is so ordinary, such as "admin", that replacing
	// it everywhere would garble text; it is hidden only where it was found.
	local bool
	// own marks the harness's provider keys, which are always hidden and not
	// the user's to review.
	own bool
	// decided is closed once the user answered; nil when nobody was asked.
	decided chan struct{}
}

// secretVault is the session's adapter.Vault, and the middleware that keeps
// secrets out of what its models read. Values never leave host memory except
// into the processes tools start; nothing writes them to disk.
type secretVault struct {
	host *Host

	mu      sync.RWMutex
	byValue map[string]*secretEntry
	byName  map[string]*secretEntry
	// replacer rewrites every hidden value in one pass; nil when stale.
	replacer *strings.Replacer
	// clean remembers texts found to hold nothing, by hash: a conversation
	// repeats its whole history on every request.
	clean map[uint64]struct{}
	seed  maphash.Seed

	// asking keeps questions one at a time.
	asking sync.Mutex

	allowedOnce sync.Once
	allowed     map[string]struct{}
	allowedKey  []byte
}

func newSecretVault(host *Host) *secretVault {
	return &secretVault{
		host:    host,
		byValue: map[string]*secretEntry{},
		byName:  map[string]*secretEntry{},
		clean:   map[uint64]struct{}{},
		seed:    maphash.MakeSeed(),
	}
}

// protectProviderKeys hides the keys the harness itself logs in to providers
// with, which the user never has to be asked about.
func (v *secretVault) protectProviderKeys() {
	providers := spec.BuiltinProviders()
	for name, provider := range v.host.opts.Models.Providers {
		providers[name] = provider
	}
	for name, provider := range providers {
		if provider.APIKeyEnv != "" {
			v.protect(name+"_api_key", os.Getenv(provider.APIKeyEnv))
		}
		if v.host.opts.Secrets == nil {
			continue
		}
		if value, ok, err := v.host.opts.Secrets.Secret(settings.ProviderSecretName(name)); err == nil && ok {
			v.protect(name+"_api_key", value)
		}
	}
}

func (v *secretVault) protect(name, value string) {
	value = strings.TrimSpace(value)
	if utf8.RuneCountInString(value) < 8 {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.byValue[value] == nil {
		v.add(&secretEntry{name: v.freeName(secretscan.Identifier(name)), value: value, verdict: isSecret, own: true})
	}
}

// add files an entry; callers hold mu.
func (v *secretVault) add(entry *secretEntry) {
	v.byValue[entry.value] = entry
	v.byName[entry.name] = entry
	v.changed()
}

// changed drops what was derived from the entries; callers hold mu.
func (v *secretVault) changed() {
	v.replacer = nil
	clear(v.clean)
}

// freeName is name, or name_2 and so on when it is taken; callers hold mu.
func (v *secretVault) freeName(name string) string {
	free := name
	for n := 2; v.byName[free] != nil; n++ {
		free = name + "_" + strconv.Itoa(n)
	}
	return free
}

func (v *secretVault) Ask(ctx context.Context, name, purpose string) error {
	if !secretNamePattern.MatchString(name) {
		return ErrSecretName
	}
	v.mu.RLock()
	entry := v.byName[name]
	usable := entry != nil && entry.usable
	v.mu.RUnlock()
	if usable {
		return nil
	}
	if entry != nil {
		return v.askUse(ctx, entry, purpose)
	}
	if value, ok := os.LookupEnv(secretEnvPrefix + strings.ToUpper(name)); ok {
		return v.store(name, value)
	}
	if !v.host.HasUI() {
		return ErrSecretNoUI
	}
	title := fmt.Sprintf(secretTitleFmt, name, strings.TrimSpace(purpose))
	answer, ok := v.host.requestUI(ctx, "secret", func(id string) uiRequest {
		return uiRequest{RequestID: id, Kind: "secret", Title: title}
	})
	if !ok || !answer.ok || answer.value == "" {
		return ErrSecretNotGiven
	}
	return v.store(name, answer.value)
}

// askUse asks whether commands may use a value that was found in output
// rather than given by the user.
func (v *secretVault) askUse(ctx context.Context, entry *secretEntry, purpose string) error {
	question := fmt.Sprintf("The agent wants to use the hidden value %s in commands: %s\n\n   %s", entry.name, strings.TrimSpace(purpose), preview(entry.value))
	answer, ok := v.host.Select(ctx, question, []string{keepHidden, useSecret})
	if !ok || answer != useSecret {
		return ErrSecretNotGiven
	}
	v.mu.Lock()
	entry.usable, entry.verdict = true, isSecret
	v.mu.Unlock()
	return nil
}

func (v *secretVault) store(name, value string) error {
	if strings.ContainsAny(value, "\r\n") {
		return ErrSecretNewline
	}
	if utf8.RuneCountInString(value) < secretMinRunes {
		return ErrSecretShort
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if known := v.byValue[value]; known != nil && known.name != name {
		// Found in output before; the user's own name for it wins.
		delete(v.byName, known.name)
	}
	v.add(&secretEntry{name: name, value: value, verdict: isSecret, usable: true})
	return nil
}

func (v *secretVault) Value(name string) (string, bool) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	entry := v.byName[name]
	if entry == nil || !entry.usable {
		return "", false
	}
	return entry.value, true
}

func (v *secretVault) Forget(name string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if entry := v.byName[name]; entry != nil {
		delete(v.byName, name)
		delete(v.byValue, entry.value)
		v.changed()
	}
}

// Redact replaces the values already known to be hidden, in the forms tools
// print them in, and asks nothing. Text without any is returned as it is.
func (v *secretVault) Redact(text string) string {
	if text == "" {
		return text
	}
	v.mu.RLock()
	replacer, none := v.replacer, len(v.byValue) == 0
	v.mu.RUnlock()
	if none {
		return text
	}
	if replacer == nil {
		replacer = v.buildReplacer()
	}
	return replacer.Replace(text)
}

func (v *secretVault) buildReplacer() *strings.Replacer {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.replacer != nil {
		return v.replacer
	}
	type form struct{ text, placeholder string }
	var forms []form
	for value, entry := range v.byValue {
		if entry.verdict == notSecret || entry.local {
			continue
		}
		placeholder := SecretPlaceholder(entry.name)
		for _, text := range secretForms(value) {
			forms = append(forms, form{text, placeholder})
		}
	}
	// At one position a Replacer takes the first pair that matches, so the
	// longest goes first: a secret containing another is not left half visible.
	slices.SortFunc(forms, func(a, b form) int {
		return cmp.Or(cmp.Compare(len(b.text), len(a.text)), strings.Compare(a.text, b.text), strings.Compare(a.placeholder, b.placeholder))
	})
	pairs := make([]string, 0, 2*len(forms))
	for _, f := range forms {
		pairs = append(pairs, f.text, f.placeholder)
	}
	v.replacer = strings.NewReplacer(pairs...)
	return v.replacer
}

// secretForms are the ways tools print a value: as it is, escaped in JSON or a
// URL, and in base64, the way Kubernetes shows it. A private key is also known
// by each of its lines, for when only part of the file is read.
func secretForms(value string) []string {
	forms := []string{value}
	add := func(form string) {
		if len(form) >= secretMinRunes && !slices.Contains(forms, form) {
			forms = append(forms, form)
		}
	}
	if escaped, err := json.Marshal(value); err == nil {
		add(strings.Trim(string(escaped), `"`))
	}
	if strings.Contains(value, "\n") {
		for line := range strings.Lines(value) {
			if line = strings.TrimSpace(lineNumber.ReplaceAllString(line, "")); len(line) >= 40 && !strings.HasPrefix(line, "-----") {
				add(line)
			}
		}
		return forms
	}
	add(url.QueryEscape(value))
	add(url.PathEscape(value))
	if len(value) >= 8 {
		add(base64.StdEncoding.EncodeToString([]byte(value)))
		add(base64.StdEncoding.EncodeToString([]byte(value + "\n")))
	}
	return forms
}

// ToModel implements modelio.Middleware: it hides secrets, after asking the
// user about the strings that only look like one. Without an answer, or when
// there is no time for a question, such a string counts as a secret.
func (v *secretVault) ToModel(ctx context.Context, in modelio.Input) string {
	return v.screen(ctx, in.Source, in.Text, !in.Urgent)
}

func (v *secretVault) screen(ctx context.Context, source, text string, ask bool) string {
	if text == "" {
		return text
	}
	key := v.textKey(source, text)
	v.mu.RLock()
	_, clean := v.clean[key]
	v.mu.RUnlock()
	if clean {
		return text
	}
	if ask {
		v.settleKnown(ctx, source, text)
	}
	out := v.Redact(text)
	// Hiding one finding can uncover another that overlapped it.
	for range 4 {
		findings := secretscan.Scan(source, out)
		entries := v.entriesFor(findings)
		if ask {
			v.settle(ctx, source, out, findings, entries)
		}
		hidden := v.replaceFindings(out, findings, entries)
		if hidden == out {
			break
		}
		out = v.Redact(hidden)
	}
	if out == text {
		v.mu.Lock()
		if len(v.clean) > 4096 {
			clear(v.clean)
		}
		v.clean[key] = struct{}{}
		v.mu.Unlock()
	}
	return out
}

// settleKnown gets an answer about the strings in text that were flagged
// before and have none yet: another caller is asking right now, or there was no
// time to ask when they first came up.
func (v *secretVault) settleKnown(ctx context.Context, source, text string) {
	var findings []secretscan.Finding
	var entries []*secretEntry
	v.mu.RLock()
	for value, entry := range v.byValue {
		if entry.verdict != undecided {
			continue
		}
		if at := strings.Index(text, value); at >= 0 {
			findings = append(findings, secretscan.Finding{Value: value, Start: at, End: at + len(value), Kind: entry.kind, Name: entry.name})
			entries = append(entries, entry)
		}
	}
	v.mu.RUnlock()
	if len(entries) > 0 {
		v.settle(ctx, source, text, findings, entries)
	}
}

// textKey identifies a text without copying it. What counts as code depends
// on the source, so that is part of it.
func (v *secretVault) textKey(source, text string) uint64 {
	return maphash.String(v.seed, text) ^ maphash.String(v.seed, source)*31
}

// entriesFor files every finding that is new.
func (v *secretVault) entriesFor(findings []secretscan.Finding) []*secretEntry {
	if len(findings) == 0 {
		return nil
	}
	entries := make([]*secretEntry, len(findings))
	v.mu.Lock()
	defer v.mu.Unlock()
	for i, f := range findings {
		entry := v.byValue[f.Value]
		if entry == nil {
			// The finding is a slice of a whole tool result; keeping it as it
			// is would keep all of that in memory.
			value := strings.Clone(f.Value)
			entry = &secretEntry{name: v.freeName(f.Name), value: value, kind: f.Kind, local: ordinary(value)}
			if v.wasAllowed(value) {
				entry.verdict = notSecret
			}
			v.add(entry)
		}
		entries[i] = entry
	}
	return entries
}

// ordinary says value could well appear in text that has nothing to do with
// the secret.
func ordinary(value string) bool {
	if len(value) >= 12 {
		return false
	}
	return len(value) < 6 || strings.IndexFunc(value, func(r rune) bool { return r < 'a' || r > 'z' }) < 0
}

// settle gets an answer from the user for every entry that has none. It gives
// up when ctx ends; the entries then stay hidden, and the question stays on
// screen so that a later answer still counts.
func (v *secretVault) settle(ctx context.Context, source, text string, findings []secretscan.Finding, entries []*secretEntry) {
	if !v.host.HasUI() {
		return
	}
	var mine []question
	var waits []chan struct{}
	v.mu.Lock()
	for i, entry := range entries {
		if entry.verdict != undecided {
			continue
		}
		if entry.decided == nil {
			entry.decided = make(chan struct{})
			mine = append(mine, question{entry: entry, kind: findings[i].Kind, line: lineAround(text, findings[i])})
		}
		if !slices.Contains(waits, entry.decided) {
			waits = append(waits, entry.decided)
		}
	}
	v.mu.Unlock()
	if len(mine) > 0 && !v.host.spawn(func() { v.askAbout(source, mine) }) {
		return
	}
	for _, wait := range waits {
		select {
		case <-wait:
		case <-ctx.Done():
			return
		}
	}
}

// question is one string to ask the user about.
type question struct {
	entry *secretEntry
	kind  string
	line  string
}

// askAbout shows the questions, a few strings at a time. Closing a question
// without an answer hides its strings.
func (v *secretVault) askAbout(source string, questions []question) {
	v.asking.Lock()
	defer v.asking.Unlock()
	for batch := range slices.Chunk(questions, askedPerQuestion) {
		v.askBatch(v.host.driverCtx, source, batch)
	}
}

func (v *secretVault) askBatch(ctx context.Context, source string, batch []question) {
	if len(batch) > 1 {
		var list strings.Builder
		for i, q := range batch {
			if _, err := fmt.Fprintf(&list, "\n\n%d. %s", i+1, q.describe()); err != nil {
				break
			}
		}
		title := fmt.Sprintf("Are these %d strings secrets? They are in: %s\nThe model has not seen them.%s", len(batch), source, list.String())
		switch answer, _ := v.host.Select(ctx, title, []string{hideAll, askEach, allowAll}); answer {
		case askEach:
		case allowAll:
			v.decide(notSecret, batch...)
			return
		default:
			v.decide(isSecret, batch...)
			return
		}
	}
	for _, q := range batch {
		title := fmt.Sprintf("Is this a secret? It is in: %s\nThe model has not seen it.\n\n%s", source, q.describe())
		if answer, _ := v.host.Select(ctx, title, []string{hideOne, allowOne}); answer == allowOne {
			v.decide(notSecret, q)
		} else {
			v.decide(isSecret, q)
		}
	}
}

func (q question) describe() string {
	return fmt.Sprintf("%s: %s\n   %s", q.kind, preview(q.entry.value), q.line)
}

func (v *secretVault) decide(answer verdict, questions ...question) {
	v.mu.Lock()
	for _, q := range questions {
		if q.entry.verdict == undecided {
			q.entry.verdict = answer
		}
		close(q.entry.decided)
	}
	v.changed()
	v.mu.Unlock()
	if answer == notSecret {
		values := make([]string, 0, len(questions))
		for _, q := range questions {
			values = append(values, q.entry.value)
		}
		if err := v.rememberAllowed(values...); err != nil {
			v.host.log.Warn("secrets: remember the answer", "error", err)
		}
	}
}

// replaceFindings puts placeholders over the findings that are hidden.
func (v *secretVault) replaceFindings(text string, findings []secretscan.Finding, entries []*secretEntry) string {
	v.mu.RLock()
	defer v.mu.RUnlock()
	var parts []string
	last := 0
	for i, f := range findings {
		if entries[i].verdict == notSecret {
			continue
		}
		parts = append(parts, text[last:f.Start], SecretPlaceholder(entries[i].name))
		last = f.End
	}
	if parts == nil {
		return text
	}
	return strings.Join(append(parts, text[last:]), "")
}

// FromModel implements modelio.Restorer: it puts values back in text a model
// wrote for a file that holds current. A value current does not have is
// refused: a secret must not spread to files it was never in.
func (v *secretVault) FromModel(text, current string) (string, error) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	var refused error
	out := placeholderRegex.ReplaceAllStringFunc(text, func(placeholder string) string {
		entry := v.byName[placeholder[len("{{secret:"):len(placeholder)-len("}}")]]
		switch {
		case entry == nil:
			return placeholder // text about placeholders, not one of ours
		case strings.Contains(current, entry.value):
			return entry.value
		}
		refused = fmt.Errorf("%s stands for a secret this file does not hold, and the harness does not copy secrets into other files; have the code read it from the environment or its own configuration", placeholder)
		return placeholder
	})
	if refused != nil {
		return "", refused
	}
	return out, nil
}

// preview shows enough of a value to recognise it and not enough to use it.
func preview(value string) string {
	if first, _, many := strings.Cut(value, "\n"); many {
		return fmt.Sprintf("%s … (%d lines)", first, strings.Count(value, "\n")+1)
	}
	runes := []rune(value)
	show := min(4, len(runes)/4)
	return fmt.Sprintf("%s…%s (%d characters)", string(runes[:show]), string(runes[len(runes)-show:]), len(runes))
}

// lineAround is the line a finding is on with the value masked, so the user
// sees what it belongs to.
func lineAround(text string, f secretscan.Finding) string {
	const reach = 60
	start := strings.LastIndexByte(text[:f.Start], '\n') + 1
	end := len(text)
	if n := strings.IndexByte(text[f.End:], '\n'); n >= 0 {
		end = f.End + n
	}
	before, after := text[max(start, f.Start-reach):f.Start], text[f.End:min(end, f.End+reach/2)]
	line := strings.ToValidUTF8(strings.TrimLeft(before, " \t")+"••••"+strings.TrimRight(after, " \t\r"), "")
	// The rest of the line may hold another suspect.
	for _, other := range slices.Backward(secretscan.Scan("", line)) {
		line = line[:other.Start] + "••••" + line[other.End:]
	}
	return line
}

// notSecrets is the file of remembered answers. The hashes are keyed, so the
// file does not say what the strings are.
type notSecrets struct {
	Key    []byte   `json:"key"`
	Hashes []string `json:"hashes"`
}

func (v *secretVault) allowedPath() string {
	return filepath.Join(v.host.opts.AgentDir, notSecretsFile)
}

func (v *secretVault) loadAllowed() {
	v.allowedOnce.Do(func() {
		v.allowed = map[string]struct{}{}
		var saved notSecrets
		data, err := os.ReadFile(v.allowedPath())
		if err == nil {
			err = json.Unmarshal(data, &saved)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			v.host.log.Warn("secrets: read the remembered answers", "error", err)
		}
		v.allowedKey = saved.Key
		for _, hash := range saved.Hashes {
			v.allowed[hash] = struct{}{}
		}
	})
}

func (v *secretVault) hash(value string) string {
	mac := hmac.New(sha256.New, v.allowedKey)
	if _, err := mac.Write([]byte(value)); err != nil {
		return ""
	}
	return hex.EncodeToString(mac.Sum(nil))
}

// wasAllowed says the user ruled value out in an earlier session; callers
// hold mu.
func (v *secretVault) wasAllowed(value string) bool {
	v.loadAllowed()
	if len(v.allowed) == 0 {
		return false
	}
	_, ok := v.allowed[v.hash(value)]
	return ok
}

// forgetAllowed drops the remembered answers for values, or all of them.
func (v *secretVault) forgetAllowed(values ...string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.loadAllowed()
	if len(values) == 0 {
		clear(v.allowed)
		for _, entry := range v.byName {
			if entry.verdict == notSecret {
				delete(v.byName, entry.name)
				delete(v.byValue, entry.value)
			}
		}
		v.changed()
	}
	for _, value := range values {
		delete(v.allowed, v.hash(value))
	}
	return v.saveAllowed()
}

func (v *secretVault) rememberAllowed(values ...string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.loadAllowed()
	if len(v.allowedKey) == 0 {
		key, err := base.RandomHex(32)
		if err != nil {
			return err
		}
		v.allowedKey = []byte(key)
	}
	for _, value := range values {
		v.allowed[v.hash(value)] = struct{}{}
	}
	return v.saveAllowed()
}

// saveAllowed writes the remembered answers; callers hold mu.
func (v *secretVault) saveAllowed() error {
	saved := notSecrets{Key: v.allowedKey, Hashes: make([]string, 0, len(v.allowed))}
	for hash := range v.allowed {
		saved.Hashes = append(saved.Hashes, hash)
	}
	slices.Sort(saved.Hashes)
	data, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	return base.WriteFileAtomic(v.allowedPath(), data, 0o600)
}

var (
	_ adapter.Vault      = (*secretVault)(nil)
	_ modelio.Middleware = (*secretVault)(nil)
	_ modelio.Restorer   = (*secretVault)(nil)
)
