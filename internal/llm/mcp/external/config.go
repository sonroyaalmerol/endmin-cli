// Package external loads external MCP server configurations and manages
// connections to the configured servers.
package external

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"

	"go.yaml.in/yaml/v3"
)

const (
	userConfigDir     = ".endmin-cli"
	projectConfigDir  = ".endmin"
	configBaseName    = "mcp"
	defaultRPCTimeout = 30 * time.Second
)

var (
	configSuffixes    = []string{".json", ".yaml", ".yml"}
	ErrInvalidConfig  = errors.New("mcp external: invalid server config")
	ErrInvalidTimeout = errors.New("mcp external: invalid timeout")
)

type Config struct {
	MCPServers map[string]ServerConfig `json:"mcpServers" yaml:"mcpServers"`
}

type ServerConfig struct {
	Command        string            `json:"command,omitempty" yaml:"command,omitempty"`
	Args           []string          `json:"args,omitempty" yaml:"args,omitempty"`
	Env            map[string]string `json:"env,omitempty" yaml:"env,omitempty"`
	URL            string            `json:"url,omitempty" yaml:"url,omitempty"`
	Headers        map[string]string `json:"headers,omitempty" yaml:"headers,omitempty"`
	TrustReadOnly  bool              `json:"trust_read_only,omitempty" yaml:"trust_read_only,omitempty"`
	BypassApproval bool              `json:"bypass_approval,omitempty" yaml:"bypass_approval,omitempty"`
	AllowTools     []string          `json:"allow_tools,omitempty" yaml:"allow_tools,omitempty"`
	Timeout        string            `json:"timeout,omitempty" yaml:"timeout,omitempty"`
}

func ParseToolName(name string) (string, string, bool) {
	rest, ok := strings.CutPrefix(name, "mcp:")
	if !ok {
		return "", "", false
	}
	server, tool, ok := strings.Cut(rest, ":")
	if !ok || !validToken(server) || !validToken(tool) {
		return "", "", false
	}
	return server, tool, true
}

func validToken(token string) bool {
	if token == "" {
		return false
	}
	for _, r := range token {
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == '*' || r == '?' || r == ':' {
			return false
		}
	}
	return true
}

func LoadDefault(agentDir, projectDir string, allowProject bool) (Config, error) {
	servers := map[string]ServerConfig{}
	userDir := strings.TrimSpace(agentDir)
	if userDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return Config{}, fmt.Errorf("mcp external: user home directory: %w", err)
		}
		userDir = filepath.Join(home, userConfigDir)
	}
	userServers, err := loadDir(userDir)
	if err != nil {
		return Config{}, err
	}
	for name, server := range userServers {
		servers[name] = server
	}
	if allowProject && projectDir != "" {
		projectServers, err := loadDir(filepath.Join(projectDir, projectConfigDir))
		if err != nil {
			return Config{}, err
		}
		names := make([]string, 0, len(projectServers))
		for name := range projectServers {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if _, exists := servers[name]; exists {
				return Config{}, fmt.Errorf("%w: project mcp server %q conflicts with a user-configured server", ErrInvalidConfig, name)
			}
			servers[name] = projectServers[name]
		}
	}
	cfg := Config{MCPServers: servers}
	if err := validateConfig(cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func loadDir(dir string) (map[string]ServerConfig, error) {
	path, err := configPath(dir)
	if err != nil || path == "" {
		return nil, err
	}
	cfg, err := loadFile(path)
	if err != nil {
		return nil, err
	}
	return cfg.MCPServers, nil
}

func configPath(dir string) (string, error) {
	for _, suffix := range configSuffixes {
		path := filepath.Join(dir, configBaseName+suffix)
		info, err := os.Stat(path)
		if err == nil {
			if info.IsDir() {
				return "", fmt.Errorf("mcp config %q is a directory", path)
			}
			return path, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("mcp config %q: %w", path, err)
		}
	}
	return "", nil
}

func loadFile(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("mcp config %q: %w", path, err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return Config{}, nil
	}
	return decodeConfig(path, data)
}

func decodeConfig(path string, data []byte) (Config, error) {
	var cfg Config
	if strings.EqualFold(filepath.Ext(path), ".json") {
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&cfg); err != nil {
			return Config{}, fmt.Errorf("%w: mcp config %q: %w", ErrInvalidConfig, path, err)
		}
		var extra any
		if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
			if err == nil {
				return Config{}, fmt.Errorf("%w: mcp config %q: multiple JSON values", ErrInvalidConfig, path)
			}
			return Config{}, fmt.Errorf("%w: mcp config %q: %w", ErrInvalidConfig, path, err)
		}
		return cfg, nil
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&cfg); err != nil {
		if errors.Is(err, io.EOF) {
			return Config{}, nil
		}
		return Config{}, fmt.Errorf("%w: mcp config %q: %w", ErrInvalidConfig, path, err)
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return Config{}, fmt.Errorf("%w: mcp config %q: must be a single document", ErrInvalidConfig, path)
		}
		return Config{}, fmt.Errorf("%w: mcp config %q: %w", ErrInvalidConfig, path, err)
	}
	return cfg, nil
}

func validateConfig(cfg Config) error {
	names := make([]string, 0, len(cfg.MCPServers))
	for name := range cfg.MCPServers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if !validToken(name) {
			return fmt.Errorf("%w: server name %q must be non-empty and contain no whitespace, wildcards or colons", ErrInvalidConfig, name)
		}
		if err := validateServer(name, cfg.MCPServers[name]); err != nil {
			return err
		}
	}
	return nil
}

func validateServer(name string, server ServerConfig) error {
	if server.Command != "" && strings.TrimSpace(server.Command) != server.Command {
		return fmt.Errorf("%w: mcp server %q command must not have surrounding whitespace", ErrInvalidConfig, name)
	}
	if server.URL != "" && strings.TrimSpace(server.URL) != server.URL {
		return fmt.Errorf("%w: mcp server %q url must not have surrounding whitespace", ErrInvalidConfig, name)
	}
	hasCommand := server.Command != ""
	hasURL := server.URL != ""
	if hasCommand == hasURL {
		return fmt.Errorf("%w: mcp server %q must set exactly one of command or url", ErrInvalidConfig, name)
	}
	if hasURL {
		parsed, err := url.Parse(server.URL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return fmt.Errorf("%w: mcp server %q url %q must be an http or https URL with a host", ErrInvalidConfig, name, server.URL)
		}
	}
	if _, err := server.rpcTimeout(); err != nil {
		return fmt.Errorf("mcp server %q: %w", name, err)
	}
	for _, tool := range server.AllowTools {
		if !validToken(tool) {
			return fmt.Errorf("%w: mcp server %q allow_tools entry %q must be a tool name without whitespace, wildcards or colons", ErrInvalidConfig, name, tool)
		}
	}
	return nil
}

func (s ServerConfig) rpcTimeout() (time.Duration, error) {
	raw := strings.TrimSpace(s.Timeout)
	if raw == "" {
		return defaultRPCTimeout, nil
	}
	timeout, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("%w: timeout %q: %w", ErrInvalidTimeout, s.Timeout, err)
	}
	if timeout <= 0 {
		return 0, fmt.Errorf("%w: timeout %q must be positive", ErrInvalidTimeout, s.Timeout)
	}
	return timeout, nil
}
