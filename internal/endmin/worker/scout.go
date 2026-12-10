package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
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
	scoutTimeout    = 10 * time.Minute
	scoutMaxTurns   = 40
	scoutFilesTool  = "scout_files"
	scoutSearchTool = "scout_search"
	scoutReadTool   = "scout_read"
	scoutSkillTool  = "scout_skill"
)

type ScoutParams struct {
	Client  *llm.Client
	Model   ports.ModelRef
	Task    string
	Cwd     string
	Diff    string
	Review  bool
	Feed    *Feed
	Mount   *llm.Mount
	MaxTurn int
}

func RunScout(ctx context.Context, runner Runner, cfg Config, params ScoutParams) (Result, *pipeline.Output, error) {
	git, err := runner.Run(ctx, "git", []string{"rev-parse", "--show-toplevel"}, RunOpts{Cwd: params.Cwd, Timeout: 5 * time.Second, MaxBuffer: 4096}, nil)
	if err != nil {
		return Result{}, nil, err
	}
	if git.Code != 0 || strings.TrimSpace(git.Stdout) == "" {
		return Result{}, nil, errors.New(ErrDiscoveryNeedsGit)
	}
	cwd := strings.TrimSpace(git.Stdout)
	stage := pipeline.StageDiscover
	if params.Review {
		stage = pipeline.StageReview
	}
	if _, ok := pipeline.Lookup(stage); !ok {
		return Result{}, nil, fmt.Errorf("%w: %s", llm.ErrUnknownStage, stage)
	}
	evidence := map[string]bool{}
	if params.Diff != "" {
		for key, value := range DiffCitations(params.Diff) {
			evidence[key] = value
		}
	}
	tools := scoutTools(runner, cwd, evidence)
	loop := &llm.Loop{
		Client:       params.Client,
		Model:        params.Model,
		Stage:        stage,
		SystemPrompt: ScoutSystemPrompt,
		Prompt:       params.Task,
		Workspace:    cwd,
		Mount:        params.Mount,
		Tools:        tools,
		Builtins:     []string{},
		MaxTurns:     params.MaxTurn,
		Deadline:     scoutTimeout,
		OnTool: func(name, arguments string) {
			if params.Feed != nil {
				params.Feed.Add(Arrow + name + " " + clip(arguments, 120))
			}
		},
	}
	if loop.MaxTurns <= 0 {
		loop.MaxTurns = scoutMaxTurns
	}
	output, err := loop.Run(ctx)
	if err != nil {
		result := Result{Code: 1, Stderr: err.Error()}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			result.Killed = true
			result.Stderr = ""
			result.Code = 0
		}
		return result, nil, nil
	}
	result := Result{Stdout: VerifyCitations(output.Markdown, evidence)}
	output.Markdown = result.Stdout
	return result, &output, nil
}

func scoutTools(runner Runner, cwd string, evidence map[string]bool) []llm.Tool {
	tools := []llm.Tool{
		{
			ToolSpec: llm.ToolSpec{
				Name:        scoutFilesTool,
				Description: ScoutFilesDesc,
				Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["query"],"properties":{"query":{"type":"string"}}}`),
			},
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				var parsed struct {
					Query string `json:"query"`
				}
				if err := json.Unmarshal(args, &parsed); err != nil {
					return "", err
				}
				return ScoutFiles(ctx, runner, cwd, parsed.Query)
			},
		},
		{
			ToolSpec: llm.ToolSpec{
				Name:        scoutSearchTool,
				Description: ScoutSearchDesc,
				Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["query"],"properties":{"query":{"type":"string"},"path":{"type":"string"}}}`),
			},
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				var parsed struct {
					Query string `json:"query"`
					Path  string `json:"path"`
				}
				if err := json.Unmarshal(args, &parsed); err != nil {
					return "", err
				}
				text, err := ScoutSearch(ctx, runner, cwd, parsed.Query, parsed.Path)
				collectEvidence(text, evidence)
				return text, err
			},
		},
		{
			ToolSpec: llm.ToolSpec{
				Name:        scoutReadTool,
				Description: ScoutReadDesc,
				Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["path"],"properties":{"path":{"type":"string"},"line":{"type":"integer","minimum":1},"limit":{"type":"integer","minimum":1}}}`),
			},
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				var parsed struct {
					Path  string `json:"path"`
					Line  int    `json:"line"`
					Limit int    `json:"limit"`
				}
				if err := json.Unmarshal(args, &parsed); err != nil {
					return "", err
				}
				text, err := ScoutRead(ctx, runner, cwd, parsed.Path, parsed.Line, parsed.Limit)
				collectEvidence(text, evidence)
				return text, err
			},
		},
		{
			ToolSpec: llm.ToolSpec{
				Name:        scoutSkillTool,
				Description: ScoutSkillDesc,
				Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["name"],"properties":{"name":{"type":"string"},"path":{"type":"string"},"line":{"type":"integer","minimum":1},"limit":{"type":"integer","minimum":1}}}`),
			},
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				var parsed struct {
					Name  string `json:"name"`
					Path  string `json:"path"`
					Line  int    `json:"line"`
					Limit int    `json:"limit"`
				}
				if err := json.Unmarshal(args, &parsed); err != nil {
					return "", err
				}
				return ScoutSkill(parsed.Name, parsed.Path, parsed.Line, parsed.Limit)
			},
		},
	}
	return append(tools, codeTools(cwd)...)
}

func collectEvidence(text string, evidence map[string]bool) {
	for _, groups := range evidenceRe.FindAllStringSubmatch(text, -1) {
		evidence[groups[1]] = true
	}
}
