package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/codegraph"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/pipeline"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
)

var (
	sourcePathRe = regexp.MustCompile(`^[\w./+@ -]+$`)
	citationRe   = regexp.MustCompile(`([\w./+@-]+\.[\w]+):(\d+)(?:-(\d+))?`)
	hunkStartRe  = regexp.MustCompile(` \+(\d+)(?:,\d+)? @@`)
	evidenceRe   = regexp.MustCompile(`(?m)^([^:\n]+:\d+):`)
)

func SourcePath(path string) bool {
	if !sourcePathRe.MatchString(path) {
		return false
	}
	parts := strings.Split(path, "/")
	for _, part := range parts {
		if part == "" || skipDir(part) {
			return false
		}
	}
	return codegraph.IsSourceFile(parts[len(parts)-1])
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

const (
	scoutPathLimit      = 80
	scoutFileMatchLimit = 8
	scoutMatchLimit     = 40
)

var errScoutLimit = errors.New("scout result limit reached")

// scoutScope validates a scout search scope. The scope is always a project
// relative slash path, so anything absolute is rejected, whatever form it takes
// on the host: a leading slash, a drive letter, or a UNC share.
func scoutScope(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	if strings.HasPrefix(path, "/") || strings.HasPrefix(path, `\`) ||
		filepath.IsAbs(path) || filepath.VolumeName(path) != "" || filepath.IsAbs(filepath.FromSlash(path)) {
		return "", errors.New(ErrScoutScope)
	}
	for part := range strings.SplitSeq(filepath.ToSlash(path), "/") {
		if part == "" || part == "." || part == ".." || skipDir(part) {
			return "", errors.New(ErrScoutScope)
		}
	}
	clean := filepath.ToSlash(filepath.Clean(path))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", errors.New(ErrScoutScope)
	}
	return clean, nil
}

func ScoutFiles(ctx context.Context, cwd, query string) (string, error) {
	root, err := filepath.Abs(cwd)
	if err != nil {
		return "", err
	}
	var paths []string
	walkErr := walkSources(ctx, root, func(rel string) error {
		if !strings.Contains(rel, query) {
			return nil
		}
		paths = append(paths, rel)
		if len(paths) >= scoutPathLimit {
			return errScoutLimit
		}
		return nil
	})
	if walkErr != nil && !errors.Is(walkErr, errScoutLimit) {
		return "", walkErr
	}
	joined := strings.Join(paths, "\n")
	if joined == "" {
		return NoMatchingPaths, nil
	}
	return joined, nil
}

func ScoutSearch(ctx context.Context, cwd, query, path string) (string, error) {
	scope, err := scoutScope(path)
	if err != nil {
		return "", err
	}
	root, err := filepath.Abs(cwd)
	if err != nil {
		return "", err
	}
	var matches []string
	walkErr := walkSources(ctx, root, func(rel string) error {
		if scope != "" && rel != scope && !strings.HasPrefix(rel, scope+"/") {
			return nil
		}
		data, readErr := readSource(root, rel)
		if readErr != nil {
			return nil
		}
		found := 0
		for i, line := range strings.Split(string(data), "\n") {
			if !strings.Contains(line, query) {
				continue
			}
			matches = append(matches, sliceRunes(fmt.Sprintf("%s:%d: %s", rel, i+1, line), 0, 525))
			found++
			if found >= scoutFileMatchLimit || len(matches) >= scoutMatchLimit {
				break
			}
		}
		if len(matches) >= scoutMatchLimit {
			return errScoutLimit
		}
		return nil
	})
	if walkErr != nil && !errors.Is(walkErr, errScoutLimit) {
		return "", walkErr
	}
	content := TruncateHead(strings.Join(matches, "\n"), 8192).Content
	if content == "" {
		return NoMatchingLines, nil
	}
	return content, nil
}

func ScoutRead(ctx context.Context, cwd, path string, line, limit int) (string, error) {
	if line <= 0 {
		line = 1
	}
	if limit <= 0 {
		limit = 60
	}
	if !SourcePath(path) {
		return "", errors.New(ErrScoutReadPath)
	}
	root, err := filepath.Abs(cwd)
	if err != nil {
		return "", err
	}
	data, err := readSource(root, path)
	if err != nil {
		return "", errors.New(ErrScoutReadFile)
	}
	lines := strings.Split(string(data), "\n")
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
	cwd := discoveryRoot(ctx, runner, params.Cwd)
	stage := pipeline.StageDiscover
	if params.Review {
		stage = pipeline.StageReview
	}
	if _, ok := pipeline.Lookup(stage); !ok {
		return Result{}, nil, fmt.Errorf("%w: %s", llm.ErrUnknownStage, stage)
	}
	evidence := map[string]bool{}
	if params.Diff != "" {
		maps.Copy(evidence, DiffCitations(params.Diff))
	}
	tools := scoutTools(cwd, evidence, cfg.Skills, cfg.Env)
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
		Env:          cfg.Env,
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
		if errors.Is(err, llm.ErrMaxTurns) {
			result.Stderr = fmt.Sprintf(MaxTurnsAdviceFmt, loop.MaxTurns)
		}
		return result, nil, nil
	}
	result := Result{Stdout: VerifyCitations(output.Markdown, evidence)}
	output.Markdown = result.Stdout
	return result, &output, nil
}

func scoutTools(cwd string, evidence map[string]bool, source SkillSource, env []string) []llm.Tool {
	tools := []llm.Tool{
		{
			Name:        scoutFilesTool,
			Description: ScoutFilesDesc,
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["query"],"properties":{"query":{"type":"string"}}}`),
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				var parsed struct {
					Query string `json:"query"`
				}
				if err := json.Unmarshal(args, &parsed); err != nil {
					return "", err
				}
				return ScoutFiles(ctx, cwd, parsed.Query)
			},
		},
		{
			Name:        scoutSearchTool,
			Description: ScoutSearchDesc,
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["query"],"properties":{"query":{"type":"string"},"path":{"type":"string"}}}`),
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				var parsed struct {
					Query string `json:"query"`
					Path  string `json:"path"`
				}
				if err := json.Unmarshal(args, &parsed); err != nil {
					return "", err
				}
				text, err := ScoutSearch(ctx, cwd, parsed.Query, parsed.Path)
				collectEvidence(text, evidence)
				return text, err
			},
		},
		{
			Name:        scoutReadTool,
			Description: ScoutReadDesc,
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["path"],"properties":{"path":{"type":"string"},"line":{"type":"integer","minimum":1},"limit":{"type":"integer","minimum":1}}}`),
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				var parsed struct {
					Path  string `json:"path"`
					Line  int    `json:"line"`
					Limit int    `json:"limit"`
				}
				if err := json.Unmarshal(args, &parsed); err != nil {
					return "", err
				}
				text, err := ScoutRead(ctx, cwd, parsed.Path, parsed.Line, parsed.Limit)
				collectEvidence(text, evidence)
				return text, err
			},
		},
		{
			Name:        scoutSkillTool,
			Description: ScoutSkillDesc,
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["name"],"properties":{"name":{"type":"string"},"path":{"type":"string"},"line":{"type":"integer","minimum":1},"limit":{"type":"integer","minimum":1}}}`),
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
				return ScoutSkillWith(source, parsed.Name, parsed.Path, parsed.Line, parsed.Limit)
			},
		},
	}
	return append(tools, codeTools(cwd, env)...)
}

func collectEvidence(text string, evidence map[string]bool) {
	for _, groups := range evidenceRe.FindAllStringSubmatch(text, -1) {
		evidence[groups[1]] = true
	}
}
