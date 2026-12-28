package secrets

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/maphash"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/secrets/scan"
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
	ErrSecretNoUI     = errors.New("secret: no interactive client can ask for it; set " + secretEnvPrefix + "<NAME> before starting endmin")
	ErrSecretNotGiven = errors.New("secret: the user did not enter it")
	ErrSecretAway     = errors.New("secret: the user is away, and nobody else is ever asked for one. Do not ask for it again: go on with what works without it, and name in your report what it is needed for")
	ErrSecretShort    = fmt.Errorf("secret: values shorter than %d characters cannot be kept out of tool output", secretMinRunes)
	ErrSecretNewline  = errors.New("secret: values with line breaks are not supported")

	secretNamePattern = base.LazyRegexp(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)
	lineNumber        = base.LazyRegexp(`^ *\d+[\t:|]`)
)

// Operator is the person at the session, and the session they are at.
type Operator interface {
	// HasUI says someone is there to answer.
	HasUI() bool
	Select(ctx context.Context, title string, options []string) (string, bool)
	// AskSecret prompts for a value with masked input.
	AskSecret(ctx context.Context, title string) (string, bool)
	Notify(level, text string)
	// Go runs fn beside the session and ends its context with it; false means
	// the session is closing.
	Go(fn func(ctx context.Context)) bool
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

// Keeper is the session's Vault, and the middleware that keeps
// secrets out of what its models read. Values never leave host memory except
// into the processes tools start; nothing writes them to disk.
type Keeper struct {
	operator Operator
	agentDir string
	log      *slog.Logger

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

	markOnce sync.Once
	markKey  []byte
	// spread is what the user was told of values written to new files.
	spread map[[2]string]struct{}
}

// NewKeeper is a keeper for one session. agentDir is where it remembers which
// strings are not secrets.
func NewKeeper(operator Operator, agentDir string, log *slog.Logger) *Keeper {
	return &Keeper{
		operator: operator,
		agentDir: agentDir,
		log:      log,
		byValue:  map[string]*secretEntry{},
		byName:   map[string]*secretEntry{},
		clean:    map[uint64]struct{}{},
		seed:     maphash.MakeSeed(),
		spread:   map[[2]string]struct{}{},
	}
}

// Protect hides value without asking and without showing it in Review: it is
// one of the harness's own, such as a provider key.
func (v *Keeper) Protect(name, value string) {
	value = strings.TrimSpace(value)
	if utf8.RuneCountInString(value) < 8 {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.byValue[value] == nil {
		v.add(&secretEntry{name: v.nameFor(name, value), value: value, verdict: isSecret, own: true})
	}
}

// add files an entry; callers hold mu.
func (v *Keeper) add(entry *secretEntry) {
	v.byValue[entry.value] = entry
	v.byName[entry.name] = entry
	v.changed()
}

// changed drops what was derived from the entries; callers hold mu.
func (v *Keeper) changed() {
	v.replacer = nil
	clear(v.clean)
}

// freeName is name, or name_2 and so on when it is taken; callers hold mu.
func (v *Keeper) freeName(name string) string {
	free := name
	for n := 2; v.byName[free] != nil; n++ {
		free = name + "_" + strconv.Itoa(n)
	}
	return free
}

func (v *Keeper) Ask(ctx context.Context, name, purpose string) error {
	if !secretNamePattern().MatchString(name) {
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
	if !v.operator.HasUI() {
		return ErrSecretNoUI
	}
	title := fmt.Sprintf(secretTitleFmt, name, strings.TrimSpace(purpose))
	value, ok := v.operator.AskSecret(ctx, title)
	if !ok || value == "" {
		return v.notGiven()
	}
	return v.store(name, value)
}

// askUse asks whether commands may use a value that was found in output
// rather than given by the user.
func (v *Keeper) askUse(ctx context.Context, entry *secretEntry, purpose string) error {
	question := fmt.Sprintf("The agent wants to use the hidden value %s in commands: %s\n\n   %s", entry.name, strings.TrimSpace(purpose), preview(entry.value))
	answer, ok := v.operator.Select(ctx, question, []string{keepHidden, useSecret})
	if !ok || answer != useSecret {
		return v.notGiven()
	}
	v.mu.Lock()
	entry.usable, entry.verdict = true, isSecret
	v.mu.Unlock()
	return nil
}

func (v *Keeper) notGiven() error {
	if user, ok := v.operator.(interface{ Away() bool }); ok && user.Away() {
		return ErrSecretAway
	}
	return ErrSecretNotGiven
}

func (v *Keeper) store(name, value string) error {
	if strings.ContainsAny(value, "\r\n") {
		return ErrSecretNewline
	}
	if utf8.RuneCountInString(value) < secretMinRunes {
		return ErrSecretShort
	}
	if formRegex().MatchString(name) {
		return ErrSecretName // it would read as a form of another secret
	}
	v.noteGiven(name)
	v.mu.Lock()
	defer v.mu.Unlock()
	if old := v.byName[name]; old != nil && old.value != value {
		// What is masked as the old value must not come back as the new one.
		old.name, old.usable = v.nameFor(name, old.value), false
		v.byName[old.name] = old
	}
	if known := v.byValue[value]; known != nil && known.name != name {
		// Found in output before. The user's own name for it wins, and the
		// placeholders a model has seen still mean it.
		known.name, known.verdict, known.usable, known.local = name, isSecret, true, false
		v.add(known)
		return nil
	}
	v.add(&secretEntry{name: name, value: value, verdict: isSecret, usable: true})
	return nil
}

// Keep holds a credential that a system has just made, for later steps to
// use, and returns its placeholder. ok is false for a value that cannot be
// held.
func (v *Keeper) Keep(name, value string) (placeholder string, ok bool) {
	v.mu.Lock()
	if known := v.byValue[value]; known != nil {
		defer v.mu.Unlock()
		return Placeholder(known.name), true
	}
	name = scan.Identifier(name)
	name = v.freeName(name[:min(len(name), maxNamed)])
	v.mu.Unlock()
	if err := v.store(name, value); err != nil {
		return "", false
	}
	return Placeholder(name), true
}

func (v *Keeper) Value(name string) (string, bool) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	entry, text := v.lookup(name)
	if entry == nil || !entry.usable {
		return "", false
	}
	return text, true
}

func (v *Keeper) Forget(name string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if entry := v.byName[name]; entry != nil {
		v.drop(entry)
		v.changed()
	}
}

// drop takes an entry out under every name it has; callers hold mu.
func (v *Keeper) drop(entry *secretEntry) {
	maps.DeleteFunc(v.byName, func(_ string, named *secretEntry) bool { return named == entry })
	delete(v.byValue, entry.value)
}

// Redact replaces the values already known to be hidden, in the forms tools
// print them in, and asks nothing. Text without any is returned as it is.
func (v *Keeper) Redact(text string) string {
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
	return outside(text, replacer.Replace)
}

func (v *Keeper) buildReplacer() *strings.Replacer {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.replacer != nil {
		return v.replacer
	}
	var pairs [][2]string
	for value, entry := range v.byValue {
		if entry.verdict == notSecret || entry.local {
			continue
		}
		for _, f := range formsOf(value) {
			pairs = append(pairs, [2]string{f.text, Placeholder(entry.name + f.suffix)})
		}
	}
	// At one position a Replacer takes the first pair that matches, so the
	// longest goes first: a secret containing another is not left half visible.
	slices.SortFunc(pairs, byLength)
	flat := make([]string, 0, 2*len(pairs))
	for _, pair := range pairs {
		flat = append(flat, pair[0], pair[1])
	}
	v.replacer = strings.NewReplacer(flat...)
	return v.replacer
}

// ToModel implements modelio.Middleware: it hides secrets, after asking the
// user about the strings that only look like one. Without an answer, or when
// there is no time for a question, such a string counts as a secret.
func (v *Keeper) ToModel(ctx context.Context, in modelio.Input) string {
	return v.screen(ctx, in.Source, in.Text, !in.Urgent, !in.ToolResult)
}

func (v *Keeper) screen(ctx context.Context, source, text string, ask, wait bool) string {
	if text == "" {
		return text
	}
	// The classifier's own question hides what it must and asks nothing.
	if ctx.Value(classifying{}) != nil {
		ask = false
	}
	key := v.textKey(source, text)
	v.mu.RLock()
	_, clean := v.clean[key]
	v.mu.RUnlock()
	if clean {
		return text
	}
	if ask {
		v.settleKnown(ctx, source, text, wait)
	}
	out := v.hide(ctx, source, text, ask, wait)
	// Another caller can flag a string after it was settled above; it is
	// hidden until the user answers, so wait for that answer too.
	for range 4 {
		if !ask || !wait || out == text || !v.settleKnown(ctx, source, text, wait) {
			break
		}
		out = v.hide(ctx, source, text, ask, wait)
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

// hide puts placeholders over the secrets in text, after asking about the
// findings that are new.
func (v *Keeper) hide(ctx context.Context, source, text string, ask, wait bool) string {
	out := v.Redact(text)
	// Hiding one finding can uncover another that overlapped it.
	for range 4 {
		findings := scanOutside(source, out)
		entries := v.entriesFor(findings)
		if ask {
			v.settle(ctx, source, out, findings, entries, wait)
		}
		hidden := v.replaceFindings(out, findings, entries)
		if hidden == out {
			break
		}
		out = v.Redact(hidden)
	}
	return out
}

// settleKnown gets an answer about the strings in text that were flagged
// before and have none yet: another caller is asking right now, or there was no
// time to ask when they first came up. It reports whether there were any.
func (v *Keeper) settleKnown(ctx context.Context, source, text string, wait bool) bool {
	var findings []scan.Finding
	var entries []*secretEntry
	v.mu.RLock()
	for value, entry := range v.byValue {
		if entry.verdict != undecided {
			continue
		}
		if at := strings.Index(text, value); at >= 0 {
			findings = append(findings, scan.Finding{Value: value, Start: at, End: at + len(value), Kind: entry.kind, Name: entry.name})
			entries = append(entries, entry)
		}
	}
	v.mu.RUnlock()
	if len(entries) == 0 {
		return false
	}
	v.settle(ctx, source, text, findings, entries, wait)
	return true
}

// textKey identifies a text without copying it. What counts as code depends
// on the source, so that is part of it.
func (v *Keeper) textKey(source, text string) uint64 {
	return maphash.String(v.seed, text) ^ maphash.String(v.seed, source)*31
}

// entriesFor files every finding that is new.
func (v *Keeper) entriesFor(findings []scan.Finding) []*secretEntry {
	if len(findings) == 0 {
		return nil
	}
	entries := make([]*secretEntry, len(findings))
	v.mu.Lock()
	defer v.mu.Unlock()
	for i, f := range findings {
		value := withoutLineNumbers(f.Value)
		entry := v.byValue[value]
		if entry == nil {
			// The finding is a slice of a whole tool result; keeping it as it
			// is would keep all of that in memory.
			value = strings.Clone(value)
			entry = &secretEntry{name: v.nameFor(f.Name, value), value: value, kind: f.Kind, local: ordinary(value)}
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
func (v *Keeper) settle(ctx context.Context, source, text string, findings []scan.Finding, entries []*secretEntry, wait bool) {
	if !v.operator.HasUI() {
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
			mine = append(mine, question{entry: entry, kind: findings[i].Kind, line: lineAround(text, findings[i]), guessed: findings[i].Guessed, finding: findings[i]})
		}
		if !slices.Contains(waits, entry.decided) {
			waits = append(waits, entry.decided)
		}
	}
	v.mu.Unlock()
	// The window redacts, which takes mu.
	for i := range mine {
		if mine[i].guessed {
			mine[i].window = v.window(text, mine[i].finding)
		}
	}
	if len(mine) > 0 && !v.operator.Go(func(ctx context.Context) { v.askAbout(ctx, source, v.filter(ctx, source, mine)) }) {
		v.decide(isSecret, mine...)
		return
	}
	if !wait || len(waits) == 0 {
		return
	}
	defer base.Waiting(ctx)()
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
	// guessed and window are for the classifier: whether only its name made
	// the string a suspect, and the text around it with it masked.
	guessed bool
	window  string
	finding scan.Finding
}

// askAbout shows the questions, a few strings at a time. Closing a question
// without an answer hides its strings.
func (v *Keeper) askAbout(ctx context.Context, source string, questions []question) {
	v.asking.Lock()
	defer v.asking.Unlock()
	for batch := range slices.Chunk(questions, askedPerQuestion) {
		v.askBatch(ctx, source, batch)
	}
}

func (v *Keeper) askBatch(ctx context.Context, source string, batch []question) {
	if len(batch) > 1 {
		var list strings.Builder
		for i, q := range batch {
			if _, err := fmt.Fprintf(&list, "\n\n%d. %s", i+1, q.describe()); err != nil {
				break
			}
		}
		title := fmt.Sprintf("Are these %d strings secrets? They are in: %s\nThe model has not seen them.%s", len(batch), source, list.String())
		switch answer, _ := v.operator.Select(ctx, title, []string{hideAll, askEach, allowAll}); answer {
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
		if answer, _ := v.operator.Select(ctx, title, []string{hideOne, allowOne}); answer == allowOne {
			v.decide(notSecret, q)
		} else {
			v.decide(isSecret, q)
		}
	}
}

func (q question) describe() string {
	return fmt.Sprintf("%s: %s\n   %s", q.kind, preview(q.entry.value), q.line)
}

func (v *Keeper) decide(answer verdict, questions ...question) {
	v.decideFor(answer, true, questions...)
}

// decideFor settles questions; remember keeps a "no" for later sessions,
// which only the user's own answer does.
func (v *Keeper) decideFor(answer verdict, remember bool, questions ...question) {
	// Persist the answer before waking callers that may start another session.
	if answer == notSecret && remember {
		values := make([]string, 0, len(questions))
		for _, q := range questions {
			values = append(values, q.entry.value)
		}
		if err := v.rememberAllowed(values...); err != nil {
			v.log.Warn("secrets: remember the answer", "error", err)
		}
	}
	v.mu.Lock()
	for _, q := range questions {
		if q.entry.verdict == undecided {
			q.entry.verdict = answer
		}
		close(q.entry.decided)
	}
	v.changed()
	v.mu.Unlock()
}

// replaceFindings puts placeholders over the findings that are hidden.
func (v *Keeper) replaceFindings(text string, findings []scan.Finding, entries []*secretEntry) string {
	v.mu.RLock()
	defer v.mu.RUnlock()
	var parts []string
	last := 0
	for i, f := range findings {
		if entries[i].verdict == notSecret {
			continue
		}
		parts = append(parts, text[last:f.Start], Placeholder(entries[i].name))
		last = f.End
	}
	if parts == nil {
		return text
	}
	return strings.Join(append(parts, text[last:]), "")
}

// preview shows enough of a value to recognise it and not enough to use it.
func preview(value string) string {
	if first, _, many := strings.Cut(value, "\n"); many {
		return fmt.Sprintf("%s … (%d lines)", first, strings.Count(value, "\n")+1)
	}
	runes := []rune(value)
	show := min(4, len(runes)/6)
	return fmt.Sprintf("%s…%s (%d characters)", string(runes[:show]), string(runes[len(runes)-show:]), len(runes))
}

// lineAround is the line a finding is on with the value masked, so the user
// sees what it belongs to.
func lineAround(text string, f scan.Finding) string {
	const reach = 60
	start := strings.LastIndexByte(text[:f.Start], '\n') + 1
	end := len(text)
	if n := strings.IndexByte(text[f.End:], '\n'); n >= 0 {
		end = f.End + n
	}
	before, after := text[max(start, f.Start-reach):f.Start], text[f.End:min(end, f.End+reach/2)]
	line := strings.ToValidUTF8(strings.TrimLeft(before, " \t")+"••••"+strings.TrimRight(after, " \t\r"), "")
	// The rest of the line may hold another suspect.
	for _, other := range slices.Backward(scan.Scan("", line)) {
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

func (v *Keeper) allowedPath() string {
	return filepath.Join(v.agentDir, notSecretsFile)
}

func (v *Keeper) loadAllowed() {
	v.allowedOnce.Do(func() {
		v.allowed = map[string]struct{}{}
		var saved notSecrets
		data, err := os.ReadFile(v.allowedPath())
		if err == nil {
			err = json.Unmarshal(data, &saved)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			v.log.Warn("secrets: read the remembered answers", "error", err)
		}
		v.allowedKey = saved.Key
		for _, hash := range saved.Hashes {
			v.allowed[hash] = struct{}{}
		}
	})
}

func (v *Keeper) hash(value string) string {
	mac := hmac.New(sha256.New, v.allowedKey)
	if _, err := mac.Write([]byte(value)); err != nil {
		return ""
	}
	return hex.EncodeToString(mac.Sum(nil))
}

// wasAllowed says the user ruled value out in an earlier session; callers
// hold mu.
func (v *Keeper) wasAllowed(value string) bool {
	v.loadAllowed()
	if len(v.allowed) == 0 {
		return false
	}
	_, ok := v.allowed[v.hash(value)]
	return ok
}

// forgetAllowed drops the remembered answers for values, or all of them.
func (v *Keeper) forgetAllowed(values ...string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.loadAllowed()
	if len(values) == 0 {
		clear(v.allowed)
		for _, entry := range v.byValue {
			if entry.verdict == notSecret {
				v.drop(entry)
			}
		}
		v.changed()
	}
	for _, value := range values {
		delete(v.allowed, v.hash(value))
	}
	return v.saveAllowed()
}

func (v *Keeper) rememberAllowed(values ...string) error {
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
func (v *Keeper) saveAllowed() error {
	saved := notSecrets{Key: v.allowedKey, Hashes: make([]string, 0, len(v.allowed))}
	for hash := range v.allowed {
		saved.Hashes = append(saved.Hashes, hash)
	}
	slices.Sort(saved.Hashes)
	data, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	return fileio.WriteAtomic(v.allowedPath(), data, 0o600)
}

var (
	_ Vault              = (*Keeper)(nil)
	_ modelio.Middleware = (*Keeper)(nil)
	_ modelio.Restorer   = (*Keeper)(nil)
)
