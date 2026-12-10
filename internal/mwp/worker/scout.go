package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	sourcePathRe = regexp.MustCompile(`^[\w./+@ -]+$`)
	secretPartRe = regexp.MustCompile(`(?i)^(?:node_modules|vendor|secrets?|credentials?|private[-_]?keys?)(?:[._-]|$)`)
	citationRe   = regexp.MustCompile(`([\w./+@-]+\.[\w]+):(\d+)(?:-(\d+))?`)
	hunkStartRe  = regexp.MustCompile(` \+(\d+)(?:,\d+)? @@`)
	headLineRe   = regexp.MustCompile(`^HEAD:([^:]+):(\d+):`)
	evidenceRe   = regexp.MustCompile(`(?m)^([^:\n]+:\d+):`)
)

var (
	sourceExtensions = map[string]bool{
		".c": true, ".cc": true, ".cjs": true, ".cpp": true, ".cs": true, ".css": true, ".go": true, ".h": true,
		".hpp": true, ".html": true, ".java": true, ".js": true, ".jsx": true, ".kt": true, ".md": true, ".mjs": true,
		".php": true, ".proto": true, ".py": true, ".rb": true, ".rs": true, ".sh": true, ".sql": true, ".svelte": true,
		".swift": true, ".templ": true, ".ts": true, ".tsx": true, ".vue": true,
	}
	sourceNames = map[string]bool{"Dockerfile": true, "Makefile": true, "go.mod": true}
)

func SourcePath(path string) bool {
	if !sourcePathRe.MatchString(path) {
		return false
	}
	parts := strings.Split(path, "/")
	for _, part := range parts {
		if part == "" || strings.HasPrefix(part, ".") || secretPartRe.MatchString(part) {
			return false
		}
	}
	return sourceExtensions[jsExtname(path)] || sourceNames[parts[len(parts)-1]]
}

func jsExtname(path string) string {
	base := path[strings.LastIndexByte(path, '/')+1:]
	idx := strings.LastIndexByte(base, '.')
	if idx <= 0 {
		return ""
	}
	return base[idx:]
}

func VerifyCitations(text string, evidence map[string]bool) string {
	return citationRe.ReplaceAllStringFunc(text, func(citation string) string {
		groups := citationRe.FindStringSubmatch(citation)
		path, start, end := groups[1], groups[2], groups[3]
		if !evidence[path+":"+start] {
			return path + " (line unverified)"
		}
		if end != "" && !evidence[path+":"+end] {
			return path + ":" + start
		}
		return citation
	})
}

func DiffCitations(diff string) map[string]bool {
	evidence := map[string]bool{}
	path := ""
	number := 0
	for line := range strings.SplitSeq(diff, "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			path = ""
			number = 0
		case number == 0 && strings.HasPrefix(line, "+++ b/"):
			path = strings.TrimRight(line[6:], whitespaceChars)
		case strings.HasPrefix(line, "@@ "):
			number = hunkStart(line)
		case path != "" && number > 0 && (strings.HasPrefix(line, "+") || strings.HasPrefix(line, " ")):
			evidence[fmt.Sprintf("%s:%d", path, number)] = true
			number++
		}
	}
	return evidence
}

const whitespaceChars = " \t\n\v\f\r\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff"

func hunkStart(line string) int {
	groups := hunkStartRe.FindStringSubmatch(line)
	if groups == nil {
		return 0
	}
	n, err := strconv.Atoi(groups[1])
	if err != nil {
		return 0
	}
	return n
}

func scoutOpts(cwd string) RunOpts {
	return RunOpts{Cwd: cwd, Timeout: 5 * time.Second, MaxBuffer: 1024 * 1024}
}

func ScoutFiles(ctx context.Context, runner Runner, cwd, query string) (string, error) {
	result, err := runner.Run(ctx, "git", []string{"ls-tree", "-rz", "--name-only", "HEAD"}, scoutOpts(cwd), nil)
	if err != nil {
		return "", err
	}
	if result.Code != 0 {
		return "", errors.New(ErrScoutListPaths)
	}
	var paths []string
	for path := range strings.SplitSeq(result.Stdout, "\x00") {
		if SourcePath(path) && strings.Contains(path, query) {
			paths = append(paths, path)
		}
	}
	if len(paths) > 80 {
		paths = paths[:80]
	}
	joined := strings.Join(paths, "\n")
	if joined == "" {
		return NoMatchingPaths, nil
	}
	return joined, nil
}

func ScoutSearch(ctx context.Context, runner Runner, cwd, query, path string) (string, error) {
	if path != "" {
		for part := range strings.SplitSeq(path, "/") {
			if part == "" || strings.HasPrefix(part, ".") {
				return "", errors.New(ErrScoutScope)
			}
		}
	}
	scope := ":(top)"
	if path != "" {
		scope = ":(top,literal)" + path
	}
	args := []string{"--no-pager", "grep", "--full-name", "--no-color", "-nIF", "-m", "8", "-e", query, "HEAD", "--", scope}
	result, err := runner.Run(ctx, "git", args, scoutOpts(cwd), nil)
	if err != nil {
		return "", err
	}
	if result.Code != 0 && result.Code != 1 {
		return "", errors.New(ErrScoutSearch)
	}
	var matches []string
	for line := range strings.SplitSeq(result.Stdout, "\n") {
		groups := headLineRe.FindStringSubmatch(line)
		if groups == nil || !SourcePath(groups[1]) {
			continue
		}
		matches = append(matches, sliceRunes(line, 5, 525))
	}
	if len(matches) > 40 {
		matches = matches[:40]
	}
	content := TruncateHead(strings.Join(matches, "\n"), 8192).Content
	if content == "" {
		return NoMatchingLines, nil
	}
	return content, nil
}

func ScoutRead(ctx context.Context, runner Runner, cwd, path string, line, limit int) (string, error) {
	if line <= 0 {
		line = 1
	}
	if limit <= 0 {
		limit = 60
	}
	if !SourcePath(path) {
		return "", errors.New(ErrScoutReadPath)
	}
	result, err := runner.Run(ctx, "git", []string{"--no-pager", "show", "--no-textconv", "HEAD:" + path}, scoutOpts(cwd), nil)
	if err != nil {
		return "", err
	}
	if result.Code != 0 || strings.Contains(result.Stdout, "\x00") {
		return "", errors.New(ErrScoutReadFile)
	}
	lines := strings.Split(result.Stdout, "\n")
	start := line - 1
	end := start + limit
	if start > len(lines) {
		start = len(lines)
	}
	if end > len(lines) {
		end = len(lines)
	}
	excerpt := make([]string, 0, end-start)
	for i, text := range lines[start:end] {
		excerpt = append(excerpt, fmt.Sprintf("%s:%d: %s", path, line+i, text))
	}
	content := TruncateHead(strings.Join(excerpt, "\n"), 8192).Content
	if content == "" {
		return NoLinesInRange, nil
	}
	return content, nil
}

const (
	scoutTimeout   = 10 * time.Minute
	scoutIdle      = 90 * time.Second
	scoutMaxBuffer = 4 * 1024 * 1024
)

func (c Config) piBinary() string {
	if c.PiBinary != "" {
		return c.PiBinary
	}
	return "pi"
}

func (c Config) piAgentDir(agentDir string) string {
	if c.PiAgentDir != "" {
		return c.PiAgentDir
	}
	return agentDir
}

func (c Config) scoutExtension(agentDir string) string {
	if c.ScoutExtension != "" {
		return c.ScoutExtension
	}
	return filepath.Join(agentDir, "extensions", "agy-worker", "scout.ts")
}

func providerExtension(model, extension string) []string {
	if strings.HasPrefix(model, "ollama-cloud/") {
		return []string{"--extension", extension}
	}
	return nil
}

func (c Config) limitsArgs(piDir, model string) ([]string, []string) {
	for _, dir := range []string{filepath.Dir(c.scoutExtension(piDir)), filepath.Join(piDir, "extensions", "snry-mwp-pi")} {
		path := filepath.Join(dir, "limits.ts")
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			var env []string
			if n := c.Models.MaxTokensFor(model); n > 0 {
				env = []string{"SNRY_MWP_MAX_TOKENS=" + strconv.Itoa(n)}
			}
			return []string{"--extension", path}, env
		}
	}
	return nil, nil
}

func writePiConfig(config, agentDir, settings string) error {
	if err := writeFile0600(filepath.Join(config, "settings.json"), []byte(settings)); err != nil {
		return err
	}
	if err := os.Symlink(filepath.Join(agentDir, "auth.json"), filepath.Join(config, "auth.json")); err != nil {
		return err
	}
	models := filepath.Join(agentDir, "models.json")
	if _, err := os.Stat(models); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	return os.Symlink(models, filepath.Join(config, "models.json"))
}

func writeFile0600(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

func RunScout(ctx context.Context, runner Runner, cfg Config, agentDir, model, task, cwd, diff string, feed *Feed, extraEnv []string) (Result, error) {
	git, err := runner.Run(ctx, "git", []string{"rev-parse", "--show-toplevel"}, RunOpts{Cwd: cwd, Timeout: 5 * time.Second, MaxBuffer: 4096}, nil)
	if err != nil {
		return Result{}, err
	}
	if git.Code != 0 || strings.TrimSpace(git.Stdout) == "" {
		return Result{}, errors.New(ErrDiscoveryNeedsGit)
	}
	config, err := os.MkdirTemp("", ScoutConfigPrefix)
	if err != nil {
		return Result{}, err
	}
	defer func() {
		if err := os.RemoveAll(config); err != nil {
			return
		}
	}()
	piDir := cfg.piAgentDir(agentDir)
	if err := writePiConfig(config, piDir, ScoutSettingsJSON); err != nil {
		return Result{}, err
	}
	args := []string{"--agent-dir", config, "--no-approve", "--no-extensions"}
	args = append(args, providerExtension(model, cfg.ollamaExtension(piDir))...)
	limits, env := cfg.limitsArgs(piDir, model)
	env = append(env, TargetsAgentDirEnv+"="+piDir)
	env = append(env, extraEnv...)
	args = append(args, limits...)
	args = append(args,
		"--extension", cfg.scoutExtension(piDir),
		"--no-mcp", "--no-skills", "--no-context-files", "--no-prompt-templates", "--no-session",
		"--tools", ScoutTools, "--model", model, "--thinking", "low",
		"--system-prompt", ScoutSystemPrompt,
		"--mode", "json", "--print", task,
	)
	col := newPiCollector(nil)
	if diff != "" {
		col.evidence = DiffCitations(diff)
	}
	var onLine func(string)
	if feed != nil {
		onLine = teeLines(col.line, JSONLines(PiEventLines, feed))
	} else {
		onLine = col.line
	}
	result, err := runner.Run(ctx, cfg.piBinary(), args, RunOpts{Env: env, Cwd: strings.TrimSpace(git.Stdout), Timeout: scoutTimeout, Idle: scoutIdle, MaxBuffer: scoutMaxBuffer}, onLine)
	if err != nil {
		return Result{}, err
	}
	if result.Killed {
		result.Stdout = ""
		result.Stderr = ""
		return result, nil
	}
	col.fromStdout(result.Stdout)
	message := col.message
	evidence := col.evidence
	valid := result.Code == 0 && message != nil && message["stopReason"] == "stop"
	if valid {
		result.Stdout = VerifyCitations(strings.Join(textBlocks(message["content"]), "\n"), evidence)
		result.Stderr = ""
		return result, nil
	}
	if result.Code == 0 {
		result.Code = 1
	}
	result.Stdout = ""
	diagnostic := str(message["errorMessage"])
	if diagnostic == "" {
		diagnostic = result.Stderr
	}
	if diagnostic == "" {
		diagnostic = ErrScoutIncomplete
	}
	result.Stderr = diagnostic
	return result, nil
}
