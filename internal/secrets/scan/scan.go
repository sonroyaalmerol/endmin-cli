// Package scan finds strings in text that look like secrets: keys and
// tokens with a known format, private keys, passwords in URLs, command lines
// and headers, and values assigned to names such as password or api_key. The
// formats of some 450 services come from betterleaks. It uses fixed rules only, so the same text always gives the same findings.
//
// A finding is a suspicion, not a verdict: the caller decides, usually by
// asking the user. The rules therefore lean towards finding too much for
// known formats and leave out values that are plainly not secret, such as
// variables, type names, paths and the usual dummies. Random-looking text with
// nothing around it to say what it is, such as a bare hash, is not reported.
package scan

import (
	"cmp"
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

// Finding is one suspected secret.
type Finding struct {
	// Value is the suspected secret itself, text[Start:End].
	Value      string
	Start, End int
	// Kind says what it looks like, for people: "GitHub token".
	Kind string
	// Name is a short identifier for it: "github_token", or the name it was
	// assigned to, such as "db_password".
	Name string
	// Guessed is set when only the name it was assigned to makes it look
	// like a secret, not a format of its own.
	Guessed bool
}

// rule is a format that is recognisable by itself. The value is group 1.
// Every match contains one of hints, so a text without them is dismissed by a
// shared keyword search and never reaches the pattern. Rules whose hint is
// empty look for words in any case and run on the lines that hold need.
type rule struct {
	kind, name string
	hints      []string
	need       string // for rules without hints, a word the line must hold
	pattern    func() *regexp.Regexp
}

func format(kind, name, hints, pattern string) rule {
	return rule{kind: kind, name: name, hints: strings.Fields(hints), pattern: base.LazyRegexp(pattern)}
}

func worded(kind, name, need, pattern string) rule {
	return rule{kind: kind, name: name, need: need, pattern: base.LazyRegexp(pattern)}
}

var formats = [...]rule{
	format("private key", "private_key", "-----BEGIN", `(-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY(?: BLOCK)?-----[^-]{64,}?-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----)`),
	// A key whose end was cut off.
	format("private key", "private_key", "-----BEGIN", `(-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY(?: BLOCK)?-----[\sA-Za-z0-9+/=\\:,|]{64,})`),
	format("GitHub token", "github_token", "ghp_ gho_ ghu_ ghs_ ghr_ github_pat_", `\b(gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{40,})`),
	format("AWS access key", "aws_access_key", "AKIA ASIA", `\b((?:AKIA|ASIA)[A-Z0-9]{16})\b`),
	format("Google API key", "google_api_key", "AIza", `\b(AIza[A-Za-z0-9_-]{35})`),
	format("Google OAuth secret", "google_oauth", "GOCSPX- ya29.", `\b(GOCSPX-[A-Za-z0-9_-]{20,}|ya29\.[A-Za-z0-9_-]{20,})`),
	format("Stripe key", "stripe_key", "sk_live_ sk_test_ rk_live_ rk_test_ whsec_", `\b((?:sk|rk)_(?:live|test)_[A-Za-z0-9]{16,}|whsec_[A-Za-z0-9]{20,})`),
	format("API key", "api_key", "sk-", `\b(sk-(?:ant-|proj-|or-|svcacct-)?[A-Za-z0-9_-]*[0-9][A-Za-z0-9_-]{19,})`),
	format("JSON web token", "jwt", "eyJ", `\b(eyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,})`),
	format("password hash", "password_hash", "$1$ $2 $5$ $6$ $7$ $y$ $gy$ $argon2 $scrypt$", `(\$(?:1|2[abxy]?|5|6|7|y|gy|argon2id?|scrypt)\$[A-Za-z0-9./+=,$-]{20,})`),
	format("password in a URL", "url_password", "://", `\b[a-zA-Z][a-zA-Z0-9+.-]*://[^\s:/@'"<>]*:([^\s/@'"<>]{3,})@`),
	worded("authorization header", headerName, "authorization", `(?i)\bauthorization\\?["']?\s*[:=]\s*\\?["']?(?:bearer|basic|token|digest)\s+([A-Za-z0-9._~+/=-]{8,})`),
	worded("bearer token", "bearer_token", "bearer", `(?i)\bbearer\s+([A-Za-z0-9._~+/=-]{20,})`),
	worded("password on a command line", "password", "--", `(?i)(?:^|\s)--(?:password|passwd|pass|token|secret|api-?key|auth-?token)(?:=|\s+)("[^"\n]{4,}"|'[^'\n]{4,}'|[^\s"'-][^\s"']{3,})`),
	format("password on a command line", "password", "curl", `\bcurl\b[^\n]*\s(?:-u|--user)[ =]?["']?[^\s:"']+:([^\s"']{3,})`),
	worded("netrc password", "netrc_password", "machine", `(?i)\bmachine\s+\S+\s+login\s+\S+\s+password\s+(\S{4,})`),
}

// headerName names what an authorization header holds. Tests and manuals put
// words such as test-token there.
const headerName = "authorization"

// keyName is a name whose value is usually secret.
const keyName = `[A-Za-z0-9_.-]*(?:password|passwd|passphrase|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|encryption[_-]?key|signing[_-]?key|master[_-]?key|auth[_-]?key|client-key-data|shared[_-]?key|psk|credential|connection[_-]?string)[A-Za-z0-9_.-]*`

var (
	quoted = base.LazyRegexp(`(?i)(` + keyName + `)\\?["']?\]?\s*(?::=|=>|[:=])\s*\\?(?:"([^"\n\\]{4,})\\?"|'([^'\n\\]{4,})\\?')`)
	// An unquoted value is trusted only when it is the whole rest of the line,
	// as in .env, ini and YAML files; elsewhere it is nearly always code.
	bare = base.LazyRegexp(`(?im)^\s*(?:\d+[\t:|]\s*|[+-]\s*)?(?:export\s+|set\s+|-\s+)?["']?(` + keyName + `)["']?(?:=|\s=\s|:\s+)([^\s"'` + "`" + `,;(){}\[\]<>]{4,})[ \t]*$`)
	// inline is name=value inside a line, as logs, query strings and error
	// messages have it, or the way people write it: password is value.
	inline = base.LazyRegexp(`(?i)(` + keyName + `)(?:=|:[ \t]?|[ \t]+is:?[ \t]+)([^\s"'` + "`" + `,;&(){}\[\]<>|\\]{6,})`)
	tag    = base.LazyRegexp(`(?i)<(` + keyName + `)(?:\s[^<>]*)?>([^<>\s]{4,})</`)

	// notSecretName are names that mention a secret without holding one.
	notSecretName = base.LazyRegexp(`(?i)tokens$|tokeni[sz]|token[_-]?(?:count|limit|usage|budget|type|s[_-]|url|endpoint|name|id$)|(?:max|min|num|total|prompt|completion|input|output|context|cache|per)[_-]?\w*token|(?:password|secret|key|token|credential|passwd)s?[_.-]?(?:file|path|name|policy|length|len|hint|reset|field|label|id|ref|env|expiry|expires\w*|ttl|age|prompt|placeholder|regex|pattern|rule|kind|mode|status|store|source|manager|provider|rotation)s?$|^public|[_-]public|^(?:old)?pwd$`)
	// envName is the name of a variable, such as S3_SECRET_ACCESS_KEY, which
	// a program reads the secret from.
	envName    = base.LazyRegexp(`^[A-Z][A-Z0-9]*(?:_[A-Z0-9]+)+$`)
	identifier = base.LazyRegexp(`^[A-Za-z_$][\w$]*(?:(?:\.|::|->)[A-Za-z_$][\w$]*)+$`)
	dummy      = base.LazyRegexp(`(?i)example|placeholder|dummy|redacted|change[_-]?me|your[_-]|my[_-]?(?:secret|password|token|key)|^x{3,}|^\*+|^\.{3}|^<|^\\u003c|^&lt;|\$\{|\{\{|\$\(|^\$[A-Za-z_]|^%[\w({]|^@|…|^\{[A-Z_]+|^_[A-Za-z_]+$|^[A-Za-z][\w.+-]*:\$[A-Za-z_]\w*$`)
	// wordPath is a path of words, such as staging/shop/env, and dashed is
	// short lower-case words joined by dashes, such as scoped-token.
	wordPath = base.LazyRegexp(`^[a-z]+(?:-[a-z]+)*(?:/(?:[a-z]+(?:-[a-z]+)*)?)+$`)
	dashed   = base.LazyRegexp(`^[a-z]{1,12}(?:[-_][a-z]{1,12})+$`)
	// counted is what people type for a made-up value. A known format of key
	// is hidden all the same.
	counted = base.LazyRegexp(`0123456789|1234567890|0987654321|_0{6}`)
	// translation files are full of names such as passwordRequired whose
	// values are words for people.
	translation = base.LazyRegexp(`(?i)(?:^|[/\\\s])(?:locales?|i18n|l10n|lang|langs|languages|translations?|messages)[/\\]|\.(?:po|pot|xlf|xliff|arb|strings)\b`)
	codeFile    = base.LazyRegexp(`(?i)\.(?:go|rs|c|cc|cpp|h|hpp|java|kt|swift|ts|tsx|js|jsx|mjs|cjs|py|rb|php|cs|zig|scala|lua|templ|vue|svelte|md|rst)\b`)
)

var plainWords = map[string]bool{
	"true": true, "false": true, "null": true, "none": true, "nil": true, "undefined": true, "yes": true, "string": true, "str": true,
	"bool": true, "boolean": true, "bytes": true, "int": true, "number": true, "object": true, "any": true, "required": true, "optional": true,
	"enabled": true, "disabled": true, "default": true, "password": true, "passwd": true, "secret": true, "token": true, "bearer": true,
	"basic": true, "unset": true, "empty": true, "unknown": true, "missing": true, "invalid": true, "prompt": true, "plain": true, "text": true,
}

// exampleHost is a domain kept for documentation (RFC 2606); a line that
// sends a key there shows how, as manuals do.
var exampleHost = base.LazyRegexp(`(?i)\bexample\.(?:com|org|net)\b|\.example\b`)

// exampleLine says whether the line around text[start:end] names an
// example host.
func exampleLine(text string, start, end int) bool {
	from := strings.LastIndexByte(text[:start], '\n') + 1
	to := strings.IndexByte(text[end:], '\n')
	if to < 0 {
		to = len(text)
	} else {
		to += end
	}
	return exampleHost().MatchString(text[from:to])
}

// assignedKind starts the kind of a value that is a suspect for its name.
const assignedKind = "value of "

// Scan returns the suspected secrets in text, in order and without overlaps.
// source says where the text came from; a file name in it tells code, where
// unquoted words are identifiers, from configuration.
func Scan(source, text string) []Finding {
	var found, services, names []Finding
	add := func(dst *[]Finding, start, end int, kind, name string) {
		// The placeholder of a secret already hidden reads like secret:name.
		if start >= 0 && end > start && !strings.HasSuffix(text[:start], "{{secret:") && !exampleLine(text, start, end) {
			*dst = append(*dst, Finding{Value: text[start:end], Start: start, End: end, Kind: kind, Name: name, Guessed: strings.HasPrefix(kind, assignedKind)})
		}
	}
	match := func(dst *[]Finding, r *rule, from, to int) {
		for _, m := range r.pattern().FindAllStringSubmatchIndex(text[from:to], -1) {
			start, end := trimQuotes(text, from+m[2], from+m[3])
			if value := text[start:end]; !dummy().MatchString(value) && !plainWords[strings.ToLower(value)] && !envName().MatchString(value) && !wordPath().MatchString(value) && !(r.name == headerName && dashed().MatchString(value)) {
				add(dst, start, end, r.kind, r.name)
			}
		}
	}
	code := codeFile().MatchString(source)
	assignments := !translation().MatchString(source)
	// Keep the original tie order for identical spans: formats, providers, names.
	hinted := loadProviders().scan(text, func(start, end int, r *providerRule) {
		add(&services, start, end, r.kind(), r.name())
	}, func(from, to int) {
		for i := range formats {
			if r := &formats[i]; len(r.hints) == 0 && containsFold(text[from:to], r.need) {
				match(&names, r, from, to)
			}
		}
		line := text[from:to]
		if !assignments || strings.IndexByte(line, '=') < 0 && strings.IndexByte(line, ':') < 0 && !strings.Contains(line, "</") && !containsFold(line, " is") {
			return
		}
		for _, m := range quoted().FindAllStringSubmatchIndex(line, -1) {
			start, end := m[4], m[5]
			if start < 0 {
				start, end = m[6], m[7]
			}
			if name := line[m[2]:m[3]]; plausible(name, line[start:end], true, code) {
				add(&names, from+start, from+end, assignedKind+name, Identifier(name))
			}
		}
		if !code {
			for _, m := range inline().FindAllStringSubmatchIndex(line, -1) {
				start, end := m[4], m[4]+len(strings.TrimRight(line[m[4]:m[5]], ".:"))
				if name := line[m[2]:m[3]]; mixed(line[start:end]) && plausible(name, line[start:end], false, false) {
					add(&names, from+start, from+end, assignedKind+name, Identifier(name))
				}
			}
			if m := bare().FindStringSubmatchIndex(line); m != nil {
				if name := line[m[2]:m[3]]; plausible(name, line[m[4]:m[5]], false, false) {
					add(&names, from+m[4], from+m[5], assignedKind+name, Identifier(name))
				}
			}
		}
		for _, m := range tag().FindAllStringSubmatchIndex(line, -1) {
			if name := line[m[2]:m[3]]; plausible(name, line[m[4]:m[5]], true, false) {
				add(&names, from+m[4], from+m[5], assignedKind+name, Identifier(name))
			}
		}
	})
	for i, hit := range hinted {
		if hit {
			match(&found, &formats[i], 0, len(text))
		}
	}
	if len(found) == 0 {
		found = services
	} else {
		found = append(found, services...)
	}
	if len(found) == 0 {
		return withoutOverlaps(names)
	}
	return withoutOverlaps(append(found, names...))
}

func containsFold(text, word string) bool {
	for i := 0; i+len(word) <= len(text); i++ {
		if text[i]|0x20 == word[0]|0x20 && strings.EqualFold(text[i:i+len(word)], word) {
			return true
		}
	}
	return false
}

// keyOwners are what makes a key a secret one; "key" alone is everywhere.
var keyOwners = [...]string{"api", "access", "private", "encryption", "signing", "master", "auth", "shared", "client"}

func ownedKey(before string) bool {
	before = strings.TrimRight(before, "-_ ")
	for _, owner := range keyOwners {
		if n := len(before) - len(owner); n >= 0 && strings.EqualFold(before[n:], owner) {
			return true
		}
	}
	return false
}

// words are the stems, in lower case, that every name-based rule needs.
var words = [...]string{"pass", "pwd", "secret", "token", "key", "psk", "credential", "connection", "authorization", "bearer"}

// plausible says whether value, assigned to name, could be a secret.
func plausible(name, value string, isQuoted, code bool) bool {
	lower := strings.ToLower(strings.TrimSpace(value))
	password := strings.Contains(strings.ToLower(name), "pass") || strings.Contains(strings.ToLower(name), "pwd")
	switch {
	case notSecretName().MatchString(name), plainWords[lower], dummy().MatchString(value), identifier().MatchString(value) && !hasDigit(value), envName().MatchString(value):
		return false
	case strings.HasPrefix(value, "/"), strings.HasPrefix(value, "./"), strings.HasPrefix(value, "~/"), strings.Contains(value, "://"):
		return false
	case !password && (wordPath().MatchString(value) || counted().MatchString(value)):
		return false
	case strings.Contains(strings.TrimSpace(value), " ") && (!password || !mixed(value)):
		return false // prose
	case strings.Contains(value, " ") && code:
		return false
	case strings.Count(lower, lower[:1]) == len(lower):
		return false // "aaaa", "0000"
	case onlyDigits(value):
		return password && len(value) >= 6
	case code:
		// Code is full of short strings next to such names; a literal secret
		// in it mixes letters with digits or symbols.
		return isQuoted && (password && len(value) >= 6 && mixed(value) || len(value) >= 12 && mixed(value) && entropy(value) >= 3)
	case password:
		return true
	}
	return len(value) >= 8 && (mixed(value) || entropy(value) >= 3)
}

func trimQuotes(text string, start, end int) (int, int) {
	if end-start >= 2 && (text[start] == '"' || text[start] == '\'') && text[end-1] == text[start] {
		return start + 1, end - 1
	}
	return start, end
}

// withoutOverlaps keeps, of findings that overlap, the one that starts first,
// and of those the longest.
func withoutOverlaps(found []Finding) []Finding {
	slices.SortStableFunc(found, func(a, b Finding) int {
		return cmp.Or(cmp.Compare(a.Start, b.Start), cmp.Compare(b.End, a.End))
	})
	kept := found[:0]
	end := -1
	for _, f := range found {
		if f.Start >= end {
			kept = append(kept, f)
			end = f.End
		}
	}
	return kept
}

var notIdentifier = base.LazyRegexp(`[^a-z0-9]+`)

// Identifier turns a name such as DB-Password into db_password.
func Identifier(name string) string {
	id := strings.Trim(notIdentifier().ReplaceAllString(strings.ToLower(name), "_"), "_")
	if id == "" || id[0] >= '0' && id[0] <= '9' {
		id = "secret_" + id
	}
	if len(id) > 40 {
		id = id[len(id)-40:]
		id = strings.TrimLeft(id, "_0123456789")
	}
	return strings.TrimRight(id, "_")
}

func hasDigit(value string) bool { return strings.ContainsAny(value, "0123456789") }

func onlyDigits(value string) bool { return strings.Trim(value, "0123456789.,_-") == "" }

// mixed says value has letters and also digits or symbols.
func mixed(value string) bool {
	letters, others := false, false
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z':
			letters = true
		case r != '_' && r != '-' && r != ' ' && r != '.':
			others = true
		}
	}
	return letters && others
}

// entropy is the Shannon entropy of value in bits per character.
func entropy(value string) float64 {
	counts := map[rune]float64{}
	total := 0.0
	for _, r := range value {
		counts[r]++
		total++
	}
	sum := 0.0
	for _, n := range counts {
		sum -= n / total * math.Log2(n/total)
	}
	return sum
}
