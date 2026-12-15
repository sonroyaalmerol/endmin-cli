package agent

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	basepkg "github.com/sonroyaalmerol/endmin-cli/internal/base"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const AgyAgentName = "endmin"

var (
	ErrAgyAgentFallback = errors.New("agyagent: agy could not load the custom agent and fell back to the default")

	namePattern  = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	runIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

type AgyAgentSpec struct {
	Name        string
	Description string
	Server      string
	Tools       []string
	Body        string
}

type AgyProfile struct {
	Name      string
	GeminiDir string
	AgentFile string
	LogFile   string
	Warnings  []string
}

func (p AgyProfile) Args() []string {
	args := make([]string, 0, 6)
	if p.Name != "" {
		args = append(args, "--agent", p.Name)
	}
	if p.GeminiDir != "" {
		args = append(args, "--gemini-dir", p.GeminiDir)
	}
	if p.LogFile != "" {
		args = append(args, "--log-file", p.LogFile)
	}
	return args
}

func RenderAgyAgent(spec AgyAgentSpec) ([]byte, error) {
	if !namePattern.MatchString(spec.Name) {
		return nil, fmt.Errorf("agyagent: invalid agent name %q", spec.Name)
	}
	if !namePattern.MatchString(spec.Server) {
		return nil, fmt.Errorf("agyagent: invalid server name %q", spec.Server)
	}
	description := strings.TrimSpace(spec.Description)
	if description == "" {
		return nil, errors.New("agyagent: the agent description is required")
	}
	if strings.ContainsAny(description, "\r\n") {
		return nil, errors.New("agyagent: the agent description must be a single line")
	}
	tools, err := normalizeTools(spec.Tools)
	if err != nil {
		return nil, err
	}
	lines := []string{
		"---",
		"name: " + spec.Name,
		"description: " + strconv.Quote(description),
		"mainAgent: true",
		"subagent: false",
		"tools: []",
		"skills: []",
		"inheritCustomizations: false",
		"mcpServers:",
		"  - name: " + spec.Server,
	}
	if len(tools) == 0 {
		lines = append(lines, "    tools: {}")
	} else {
		lines = append(lines, "    tools:")
		for _, tool := range tools {
			lines = append(lines, "      "+tool+": {eager: true}")
		}
	}
	lines = append(lines, "---", "# "+spec.Name)
	if body := strings.TrimSpace(spec.Body); body != "" {
		lines = append(lines, "", body)
	}
	return []byte(strings.Join(lines, "\n") + "\n"), nil
}

func normalizeTools(tools []string) ([]string, error) {
	seen := make(map[string]bool, len(tools))
	normalized := make([]string, 0, len(tools))
	for _, tool := range tools {
		if !namePattern.MatchString(tool) {
			return nil, fmt.Errorf("agyagent: invalid tool name %q", tool)
		}
		if seen[tool] {
			continue
		}
		seen[tool] = true
		normalized = append(normalized, tool)
	}
	sort.Strings(normalized)
	return normalized, nil
}

// Install renders the agent definition into the shared agent directory and links
// the agy app data. Concurrent endmin-cli processes share that directory, so the
// symlink replacement and the agent file write happen under an exclusive lock.
func InstallAgyAgent(agentDir, home string, spec AgyAgentSpec, runID string) (profile AgyProfile, err error) {
	data, err := RenderAgyAgent(spec)
	if err != nil {
		return AgyProfile{}, err
	}
	if strings.TrimSpace(agentDir) == "" {
		return AgyProfile{}, errors.New("agyagent: the agent directory is required")
	}
	if strings.TrimSpace(home) == "" {
		return AgyProfile{}, errors.New("agyagent: the home directory is required")
	}
	if !runIDPattern.MatchString(runID) {
		return AgyProfile{}, fmt.Errorf("agyagent: invalid run id %q", runID)
	}
	base, err := filepath.Abs(agentDir)
	if err != nil {
		return AgyProfile{}, fmt.Errorf("agyagent: resolve the agent directory: %w", err)
	}
	homeAbs, err := filepath.Abs(home)
	if err != nil {
		return AgyProfile{}, fmt.Errorf("agyagent: resolve the home directory: %w", err)
	}
	installDir := filepath.Join(base, "agy")
	if err := os.MkdirAll(installDir, 0o700); err != nil {
		return AgyProfile{}, fmt.Errorf("agyagent: create %s: %w", installDir, err)
	}
	unlock, err := basepkg.LockFile(filepath.Join(installDir, "install.lock"))
	if err != nil {
		return AgyProfile{}, fmt.Errorf("agyagent: lock %s: %w", installDir, err)
	}
	defer func() {
		err = errors.Join(err, unlock())
	}()
	geminiDir := filepath.Join(base, "agy", "gemini")
	agentsDir := filepath.Join(geminiDir, "config", "agents", spec.Name)
	logsDir := filepath.Join(base, "agy", "logs")
	for _, dir := range []string{agentsDir, logsDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return AgyProfile{}, fmt.Errorf("agyagent: create %s: %w", dir, err)
		}
	}
	profile = AgyProfile{
		Name:      spec.Name,
		GeminiDir: geminiDir,
		AgentFile: filepath.Join(agentsDir, "agent.md"),
		LogFile:   filepath.Join(logsDir, "acp-"+runID+".log"),
	}
	warnings, err := linkAppData(filepath.Join(geminiDir, "antigravity-cli"), filepath.Join(homeAbs, ".gemini", "antigravity-cli"))
	if err != nil {
		return AgyProfile{}, err
	}
	profile.Warnings = warnings
	if err := basepkg.WriteFileAtomic(profile.AgentFile, data, 0o600); err != nil {
		return AgyProfile{}, fmt.Errorf("agyagent: write %s: %w", profile.AgentFile, err)
	}
	installed, err := os.ReadFile(profile.AgentFile)
	if err != nil {
		return AgyProfile{}, fmt.Errorf("agyagent: verify %s: %w", profile.AgentFile, err)
	}
	if !bytes.Equal(installed, data) {
		return AgyProfile{}, fmt.Errorf("agyagent: %s does not match the rendered agent", profile.AgentFile)
	}
	return profile, nil
}

func linkAppData(link, target string) ([]string, error) {
	info, err := os.Lstat(link)
	switch {
	case err == nil && info.Mode()&os.ModeSymlink != 0:
		current, readErr := os.Readlink(link)
		if readErr != nil {
			return nil, fmt.Errorf("agyagent: read %s: %w", link, readErr)
		}
		if current != target {
			if err := os.Remove(link); err != nil {
				return nil, fmt.Errorf("agyagent: replace %s: %w", link, err)
			}
			if err := linkDir(target, link); err != nil {
				return nil, fmt.Errorf("agyagent: link %s: %w", link, err)
			}
		}
	case err == nil:
		return nil, fmt.Errorf("agyagent: %s exists and is not a symlink", link)
	case !errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("agyagent: inspect %s: %w", link, err)
	default:
		if err := linkDir(target, link); err != nil {
			return nil, fmt.Errorf("agyagent: link %s: %w", link, err)
		}
	}
	if _, err := os.Stat(target); err != nil {
		return []string{fmt.Sprintf("agyagent: %s is missing; agy may fail to authenticate", target)}, nil
	}
	return nil, nil
}

func AgyFallbackSince(logFile, name string, offset int64) (fell bool, next int64, err error) {
	file, err := os.Open(logFile)
	if err != nil {
		return false, offset, err
	}
	defer basepkg.JoinErr(&err, file.Close)
	info, err := file.Stat()
	if err != nil {
		return false, offset, err
	}
	next = info.Size()
	if offset < 0 || offset > next {
		offset = 0
	}
	if offset == next {
		return false, next, nil
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return false, next, err
	}
	want := fmt.Sprintf("Agent %q not found, falling back to default", name)
	reader := bufio.NewReader(file)
	for {
		line, err := reader.ReadString('\n')
		if strings.Contains(line, want) {
			return true, next, nil
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return false, next, nil
			}
			return false, next, err
		}
	}
}
