// Package expr compiles and evaluates bounded CEL expressions for declarative workflows.
package expr

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/google/cel-go/cel"
	celast "github.com/google/cel-go/common/ast"
)

const costLimit = 10000

const outcomeKey = "outcome"

const varsKey = "vars"

const disallowedShellChars = ";`$\\\n\r"

const whenDisallowedChars = ";|&$`><(){}\\\n\r*?~#"

var reservedWords = map[string]bool{
	"true":  true,
	"false": true,
	"null":  true,
}

var comprehensionMacros = map[string]bool{
	"all":        true,
	"exists":     true,
	"exists_one": true,
	"existsOne":  true,
	"map":        true,
	"filter":     true,
}

var (
	errEmpty         = errors.New("expression is empty")
	errDisallowed    = errors.New("expression contains disallowed characters")
	errUndeclaredKey = errors.New("expression refers to undeclared key")
	errUnknownKey    = errors.New("expression refers to unknown key")
	errNonBoolean    = errors.New("expression must evaluate to bool")
	errCostLimit     = errors.New("expression exceeded cost limit")
)

type bindings struct {
	outcome string
	vars    map[string]string
}

func (b bindings) ResolveName(name string) (any, bool) {
	switch name {
	case outcomeKey:
		return b.outcome, true
	case varsKey:
		return b.vars, true
	}
	if !isSimpleIdent(name) {
		return nil, false
	}
	value, ok := b.vars[name]
	return value, ok
}

func (b bindings) Parent() cel.Activation {
	return nil
}

func Validate(src string, declared map[string]bool) error {
	_, _, err := compile(src, declared)
	return err
}

func Eval(src string, vars map[string]string) (bool, error) {
	declared := make(map[string]bool, len(vars))
	for name := range vars {
		declared[name] = true
	}
	env, ast, err := compile(src, declared)
	if err != nil {
		if strings.Contains(err.Error(), "undeclared reference") {
			return false, fmt.Errorf("%w: %q: %w", errUnknownKey, src, err)
		}
		return false, err
	}
	if _, ok := vars[outcomeKey]; !ok && usesOutcome(ast) {
		return false, fmt.Errorf("%w: %q missing %q", errUnknownKey, src, outcomeKey)
	}
	program, err := env.Program(ast, cel.CostLimit(costLimit))
	if err != nil {
		return false, fmt.Errorf("expression %q: %w", src, err)
	}
	result, _, err := program.Eval(bindings{outcome: vars[outcomeKey], vars: vars})
	if err != nil {
		if strings.Contains(err.Error(), "cost limit") {
			return false, fmt.Errorf("%w: %q: %w", errCostLimit, src, err)
		}
		if strings.Contains(err.Error(), "no such attribute") || strings.Contains(err.Error(), "no such key") {
			return false, fmt.Errorf("%w: %q: %w", errUnknownKey, src, err)
		}
		return false, fmt.Errorf("expression %q: %w", src, err)
	}
	value, ok := result.Value().(bool)
	if !ok {
		return false, fmt.Errorf("%w: %q got %v", errNonBoolean, src, result.Value())
	}
	return value, nil
}

func compile(src string, declared map[string]bool) (*cel.Env, *cel.Ast, error) {
	normalized, err := normalize(src, declared)
	if err != nil {
		return nil, nil, err
	}
	options := []cel.EnvOption{
		cel.Variable(outcomeKey, cel.StringType),
		cel.Variable(varsKey, cel.MapType(cel.StringType, cel.StringType)),
	}
	for _, name := range sortedKeys(declared) {
		if name == outcomeKey || name == varsKey || reservedWords[name] || !isSimpleIdent(name) {
			continue
		}
		options = append(options, cel.Variable(name, cel.StringType))
	}
	env, err := cel.NewEnv(options...)
	if err != nil {
		return nil, nil, fmt.Errorf("expression %q: %w", src, err)
	}
	ast, issues := env.Compile(normalized)
	if issues.Err() != nil {
		if strings.Contains(issues.Err().Error(), "undeclared reference") {
			return nil, nil, fmt.Errorf("%w: %q: %w", errUndeclaredKey, src, issues.Err())
		}
		return nil, nil, fmt.Errorf("expression %q: %w", src, issues.Err())
	}
	if !ast.OutputType().IsExactType(cel.BoolType) {
		return nil, nil, fmt.Errorf("%w: %q got %s", errNonBoolean, src, ast.OutputType())
	}
	if err := checkIdentifiers(ast, declared); err != nil {
		return nil, nil, fmt.Errorf("expression %q: %w", src, err)
	}
	return env, ast, nil
}

func normalize(src string, declared map[string]bool) (string, error) {
	trimmed := strings.TrimSpace(src)
	if trimmed == "" {
		return "", errEmpty
	}
	if strings.ContainsAny(src, disallowedShellChars) {
		return "", fmt.Errorf("%w: %q", errDisallowed, src)
	}
	if normalized, ok := normalizeSimpleWhen(trimmed, declared); ok {
		return normalized, nil
	}
	rewritten := rewriteDeclaredKeys(trimmed, declared)
	return normalizeLegacyValues(rewritten, declared), nil
}

type whenClause struct {
	key    string
	op     string
	values []string
}

func normalizeSimpleWhen(src string, declared map[string]bool) (string, bool) {
	parsed, ok := parseSimpleWhen(src)
	if !ok {
		return "", false
	}
	key := parsed.key
	if declared[key] && strings.ContainsAny(key, ".-") {
		key = varsKey + "[" + strconv.Quote(key) + "]"
	}
	if parsed.op == "in" {
		values := make([]string, len(parsed.values))
		for i, value := range parsed.values {
			values[i] = strconv.Quote(value)
		}
		return key + " in [" + strings.Join(values, ", ") + "]", true
	}
	return key + " " + parsed.op + " " + strconv.Quote(parsed.values[0]), true
}

func parseSimpleWhen(src string) (whenClause, bool) {
	if strings.ContainsAny(src, whenDisallowedChars) {
		return whenClause{}, false
	}
	key, rest, ok := parseWhenKey(src)
	if !ok {
		return whenClause{}, false
	}
	rest = strings.TrimSpace(rest)
	var op string
	switch {
	case strings.HasPrefix(rest, "=="):
		op = "=="
		rest = rest[2:]
	case strings.HasPrefix(rest, "!="):
		op = "!="
		rest = rest[2:]
	case hasWhenWordPrefix(rest, "in"):
		op = "in"
		rest = rest[2:]
	default:
		return whenClause{}, false
	}
	rest = strings.TrimSpace(rest)
	if op == "in" {
		values, tail, ok := parseWhenList(rest)
		if !ok || strings.TrimSpace(tail) != "" {
			return whenClause{}, false
		}
		return whenClause{key: key, op: op, values: values}, true
	}
	value, tail, ok := parseWhenValue(rest)
	if !ok || strings.TrimSpace(tail) != "" {
		return whenClause{}, false
	}
	return whenClause{key: key, op: op, values: []string{value}}, true
}

func parseWhenKey(s string) (string, string, bool) {
	if s == "" || !isIdentStart(s[0]) {
		return "", "", false
	}
	i := 1
	for i < len(s) && isWhenKeyByte(s[i]) {
		i++
	}
	return s[:i], s[i:], true
}

func isWhenKeyByte(b byte) bool {
	return isIdentByte(b) || b == '.' || b == '-'
}

func hasWhenWordPrefix(s, word string) bool {
	if !strings.HasPrefix(s, word) {
		return false
	}
	if len(s) == len(word) {
		return true
	}
	return !isWhenKeyByte(s[len(word)])
}

func parseWhenValue(s string) (string, string, bool) {
	if s == "" {
		return "", "", false
	}
	quote := s[0]
	if quote == '"' || quote == '\'' {
		end := strings.IndexByte(s[1:], quote)
		if end < 0 {
			return "", "", false
		}
		return s[1 : 1+end], s[2+end:], true
	}
	i := 0
	for i < len(s) && !strings.ContainsRune(" \t,[]\"'", rune(s[i])) {
		i++
	}
	if i == 0 {
		return "", "", false
	}
	value := s[:i]
	if value == varsKey || strings.HasPrefix(value, varsKey+".") {
		return "", "", false
	}
	return value, s[i:], true
}

func parseWhenList(s string) ([]string, string, bool) {
	s = strings.TrimSpace(s)
	if s == "" || s[0] != '[' {
		return nil, "", false
	}
	s = s[1:]
	var values []string
	for {
		s = strings.TrimSpace(s)
		if s == "" {
			return nil, "", false
		}
		if s[0] == ']' {
			return values, s[1:], true
		}
		value, tail, ok := parseWhenValue(s)
		if !ok {
			return nil, "", false
		}
		values = append(values, value)
		s = strings.TrimSpace(tail)
		if s == "" {
			return nil, "", false
		}
		switch s[0] {
		case ',':
			s = s[1:]
		case ']':
			return values, s[1:], true
		default:
			return nil, "", false
		}
	}
}

func rewriteDeclaredKeys(src string, declared map[string]bool) string {
	var keys []string
	for name := range declared {
		if strings.ContainsAny(name, ".-") {
			keys = append(keys, name)
		}
	}
	if len(keys) == 0 {
		return src
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) > len(keys[j])
		}
		return keys[i] < keys[j]
	})
	out := make([]byte, 0, len(src))
	i := 0
	for i < len(src) {
		if src[i] == '"' || src[i] == '\'' {
			j := i + 1
			for j < len(src) && src[j] != src[i] {
				j++
			}
			if j < len(src) {
				j++
			}
			out = append(out, src[i:j]...)
			i = j
			continue
		}
		matched := ""
		for _, key := range keys {
			if !strings.HasPrefix(src[i:], key) {
				continue
			}
			if i > 0 && isWordByte(src[i-1]) {
				continue
			}
			end := i + len(key)
			if end < len(src) && isKeyContinuation(src[end]) {
				continue
			}
			matched = key
			break
		}
		if matched == "" {
			out = append(out, src[i])
			i++
			continue
		}
		out = append(out, "vars["...)
		out = append(out, strconv.Quote(matched)...)
		out = append(out, ']')
		i += len(matched)
	}
	return string(out)
}

func normalizeLegacyValues(src string, declared map[string]bool) string {
	out := make([]byte, 0, len(src))
	bound := macroBoundNames(src)
	i := 0
	expectValue := false
	expectInList := false
	listDepth := 0
	listExpectValue := false
	for i < len(src) {
		c := src[i]
		if c == ' ' || c == '\t' {
			out = append(out, c)
			i++
			continue
		}
		if c == '"' || c == '\'' {
			j := i + 1
			for j < len(src) && src[j] != c {
				j++
			}
			if j < len(src) {
				j++
			}
			out = append(out, src[i:j]...)
			i = j
			expectValue = false
			expectInList = false
			if listDepth == 1 {
				listExpectValue = false
			}
			continue
		}
		if (c == '=' || c == '!') && i+1 < len(src) && src[i+1] == '=' {
			out = append(out, src[i:i+2]...)
			i += 2
			expectValue = true
			expectInList = false
			if listDepth == 1 {
				listExpectValue = false
			}
			continue
		}
		if c == '[' {
			out = append(out, c)
			i++
			if expectInList {
				listDepth = 1
				listExpectValue = true
			} else if listDepth > 0 {
				listDepth++
				listExpectValue = false
			}
			expectInList = false
			expectValue = false
			continue
		}
		if c == ']' {
			out = append(out, c)
			i++
			if listDepth > 0 {
				listDepth--
			}
			listExpectValue = false
			expectInList = false
			expectValue = false
			continue
		}
		if c == ',' {
			out = append(out, c)
			i++
			if listDepth == 1 {
				listExpectValue = true
			}
			expectInList = false
			expectValue = false
			continue
		}
		if c == '.' || !isWordByte(c) {
			out = append(out, c)
			i++
			expectInList = false
			expectValue = false
			if listDepth == 1 {
				listExpectValue = false
			}
			continue
		}
		start := i
		numericCandidate := isDigitByte(src[i]) || (src[i] == '-' && i+1 < len(src) && isDigitByte(src[i+1]))
		for i < len(src) && isWordByte(src[i]) {
			i++
			if numericCandidate && i < len(src) && src[i] == '+' && (src[i-1] == 'e' || src[i-1] == 'E') && i+1 < len(src) && isDigitByte(src[i+1]) {
				i += 2
			}
		}
		token := src[start:i]
		if token == "in" && !expectValue && listDepth == 0 {
			out = append(out, token...)
			expectInList = true
			continue
		}
		inValue := expectValue || (listDepth == 1 && listExpectValue)
		if inValue && shouldQuoteValue(token, src, i, declared, bound) {
			out = append(out, strconv.Quote(token)...)
		} else {
			out = append(out, token...)
		}
		expectInList = false
		if inValue {
			expectValue = false
			if listDepth == 1 {
				listExpectValue = false
			}
		}
	}
	return string(out)
}

func shouldQuoteValue(token, src string, next int, declared, bound map[string]bool) bool {
	if token == "" || reservedWords[token] || token == outcomeKey || declared[token] || bound[token] || hasBoundPrefix(token, bound) {
		return false
	}
	if token == varsKey || strings.HasPrefix(token, varsKey+".") {
		return false
	}
	if isNumericToken(token) {
		return false
	}
	j := skipSpace(src, next)
	if j < len(src) && src[j] == '(' {
		return false
	}
	return true
}

func macroBoundNames(src string) map[string]bool {
	names := map[string]bool{}
	for i := 0; i < len(src); {
		c := src[i]
		if c == '"' || c == '\'' {
			j := i + 1
			for j < len(src) && src[j] != c {
				j++
			}
			if j < len(src) {
				j++
			}
			i = j
			continue
		}
		if !isIdentStart(c) {
			i++
			continue
		}
		start := i
		for i < len(src) && isIdentByte(src[i]) {
			i++
		}
		if !comprehensionMacros[src[start:i]] {
			continue
		}
		j := skipSpace(src, i)
		if j >= len(src) || src[j] != '(' {
			continue
		}
		j = skipSpace(src, j+1)
		if j >= len(src) || !isIdentStart(src[j]) {
			continue
		}
		boundStart := j
		for j < len(src) && isIdentByte(src[j]) {
			j++
		}
		bound := src[boundStart:j]
		j = skipSpace(src, j)
		if j < len(src) && src[j] == ',' {
			names[bound] = true
		}
	}
	return names
}

func skipSpace(src string, i int) int {
	for i < len(src) && (src[i] == ' ' || src[i] == '\t') {
		i++
	}
	return i
}

func isWordByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '-' || b == '.'
}

func isKeyContinuation(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '-'
}

func hasBoundPrefix(token string, bound map[string]bool) bool {
	for i := 1; i < len(token); i++ {
		if token[i] == '.' || token[i] == '-' {
			return bound[token[:i]]
		}
	}
	return false
}

func isNumericToken(token string) bool {
	if token == "" {
		return false
	}
	i := 0
	if token[i] == '-' {
		i++
	}
	for {
		next, ok := scanNumber(token, i)
		if !ok {
			return false
		}
		i = next
		if i == len(token) {
			return true
		}
		if token[i] != '-' {
			return false
		}
		i++
	}
}

func scanNumber(token string, i int) (int, bool) {
	if i >= len(token) || !isDigitByte(token[i]) {
		return i, false
	}
	if token[i] == '0' && i+1 < len(token) && (token[i+1] == 'x' || token[i+1] == 'X') {
		j := i + 2
		for j < len(token) && isHexDigit(token[j]) {
			j++
		}
		if j == i+2 {
			return i, false
		}
		if j < len(token) && (token[j] == 'u' || token[j] == 'U') {
			j++
		}
		return j, true
	}
	j := i
	for j < len(token) && isDigitByte(token[j]) {
		j++
	}
	isFloat := false
	if j < len(token) && token[j] == '.' {
		isFloat = true
		j++
		for j < len(token) && isDigitByte(token[j]) {
			j++
		}
	}
	if j < len(token) && (token[j] == 'e' || token[j] == 'E') {
		k := j + 1
		if k < len(token) && (token[k] == '+' || token[k] == '-') {
			k++
		}
		start := k
		for k < len(token) && isDigitByte(token[k]) {
			k++
		}
		if k > start {
			isFloat = true
			j = k
		}
	}
	if !isFloat && j < len(token) && (token[j] == 'u' || token[j] == 'U') {
		j++
	}
	return j, true
}

func isDigitByte(b byte) bool {
	return b >= '0' && b <= '9'
}

func isHexDigit(b byte) bool {
	return isDigitByte(b) || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F'
}

func isIdentStart(b byte) bool {
	return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

func isIdentByte(b byte) bool {
	return isIdentStart(b) || b >= '0' && b <= '9'
}

func isSimpleIdent(name string) bool {
	if name == "" || !isIdentStart(name[0]) {
		return false
	}
	for i := 1; i < len(name); i++ {
		if !isIdentByte(name[i]) {
			return false
		}
	}
	return true
}

func sortedKeys(declared map[string]bool) []string {
	keys := make([]string, 0, len(declared))
	for name, ok := range declared {
		if ok {
			keys = append(keys, name)
		}
	}
	sort.Strings(keys)
	return keys
}

func checkIdentifiers(ast *cel.Ast, declared map[string]bool) error {
	missing := ""
	walkExpr(ast.NativeRep().Expr(), map[string]bool{}, func(name string, scope map[string]bool) {
		if missing != "" {
			return
		}
		if name != outcomeKey && name != varsKey && !declared[name] && !scope[name] {
			missing = name
		}
	})
	if missing == "" {
		return nil
	}
	return fmt.Errorf("%w %q", errUndeclaredKey, missing)
}

func usesOutcome(ast *cel.Ast) bool {
	used := false
	walkExpr(ast.NativeRep().Expr(), map[string]bool{}, func(name string, scope map[string]bool) {
		if name == outcomeKey && !scope[name] {
			used = true
		}
	})
	return used
}

func walkExpr(expr celast.Expr, scope map[string]bool, visit func(name string, scope map[string]bool)) {
	switch expr.Kind() {
	case celast.IdentKind:
		visit(expr.AsIdent(), scope)
	case celast.SelectKind:
		walkExpr(expr.AsSelect().Operand(), scope, visit)
	case celast.CallKind:
		call := expr.AsCall()
		if call.IsMemberFunction() {
			walkExpr(call.Target(), scope, visit)
		}
		for _, arg := range call.Args() {
			walkExpr(arg, scope, visit)
		}
	case celast.ListKind:
		for _, elem := range expr.AsList().Elements() {
			walkExpr(elem, scope, visit)
		}
	case celast.MapKind:
		for _, entry := range expr.AsMap().Entries() {
			kv := entry.AsMapEntry()
			walkExpr(kv.Key(), scope, visit)
			walkExpr(kv.Value(), scope, visit)
		}
	case celast.StructKind:
		for _, entry := range expr.AsStruct().Fields() {
			field := entry.AsStructField()
			walkExpr(field.Value(), scope, visit)
		}
	case celast.ComprehensionKind:
		comp := expr.AsComprehension()
		walkExpr(comp.IterRange(), scope, visit)
		walkExpr(comp.AccuInit(), scope, visit)
		inner := make(map[string]bool, len(scope))
		for name, ok := range scope {
			inner[name] = ok
		}
		inner[comp.IterVar()] = true
		if comp.HasIterVar2() {
			inner[comp.IterVar2()] = true
		}
		inner[comp.AccuVar()] = true
		for _, sub := range []celast.Expr{comp.LoopCondition(), comp.LoopStep(), comp.Result()} {
			walkExpr(sub, inner, visit)
		}
	}
}
