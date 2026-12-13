package agycatalog

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/modelconfig"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/ports"
)

const (
	AgyModelsTimeout = 20 * time.Second
	AgyCatalogTTL    = 10 * time.Minute
	AgyErrorTTL      = 30 * time.Second
	AgyProviderName  = "Antigravity"

	agyModelsArgs = "models"
	agyDiagnostic = 200
)

var (
	ErrNoAgyModels         = errors.New("agy lists no models")
	ErrAntigravityDisabled = errors.New("agycatalog: " + DetailAntigravityDisabled)
)

const DetailAntigravityDisabled = "antigravity is disabled on this server"

func ParseAgyModels(stdout string) []ports.Model {
	var out []ports.Model
	seen := map[string]bool{}
	for line := range strings.SplitSeq(stdout, "\n") {
		id, name, ok := strings.Cut(strings.TrimRight(line, "\r"), "\t")
		id = strings.TrimSpace(id)
		if !ok || id == "" || strings.ContainsAny(id, " \t") || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, ports.Model{Provider: modelconfig.DriverProvider, ID: id, Name: strings.TrimSpace(name), ProviderName: AgyProviderName})
	}
	return out
}

type CommandOutput struct {
	Stdout string
	Stderr string
	Code   int
}

type CommandRunner interface {
	RunCommand(ctx context.Context, name string, args []string) (CommandOutput, error)
}

type CommandFunc func(ctx context.Context, name string, args []string) (CommandOutput, error)

func (f CommandFunc) RunCommand(ctx context.Context, name string, args []string) (CommandOutput, error) {
	return f(ctx, name, args)
}

type AgyCatalog struct {
	runner CommandRunner
	now    func() time.Time

	mu      sync.Mutex
	models  []ports.Model
	fetched time.Time
	err     error
	loaded  bool
}

func NewAgyCatalog(runner CommandRunner) *AgyCatalog {
	return &AgyCatalog{runner: runner, now: time.Now}
}

func (c *AgyCatalog) SetNow(now func() time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = now
}

func (c *AgyCatalog) Models(ctx context.Context) ([]ports.Model, error) {
	if c == nil {
		return nil, errors.New("the Antigravity inventory is not available here")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	now := c.now
	if c.loaded && now().Sub(c.fetched) < c.ttl(c.err) {
		models, err := slices.Clone(c.models), c.err
		c.mu.Unlock()
		return models, err
	}
	c.mu.Unlock()

	models, err := AgyModels(ctx, c.runner)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.models, c.err, c.fetched, c.loaded = models, err, c.now(), true
	return slices.Clone(c.models), c.err
}

func (c *AgyCatalog) ttl(err error) time.Duration {
	if err != nil {
		return AgyErrorTTL
	}
	return AgyCatalogTTL
}

func AgyModels(ctx context.Context, runner CommandRunner) ([]ports.Model, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if runner == nil {
		return nil, errors.New("agy models: the agy CLI runner is not available here")
	}
	runCtx, cancel := context.WithTimeout(ctx, AgyModelsTimeout)
	defer cancel()
	out, err := runner.RunCommand(runCtx, "agy", []string{agyModelsArgs})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("agy models: %w", err)
	}
	models := ParseAgyModels(out.Stdout)
	if out.Code != 0 && len(models) == 0 {
		return nil, fmt.Errorf("agy models: exited with code %d%s", out.Code, agyTail(out.Stderr))
	}
	if len(models) == 0 {
		return nil, ErrNoAgyModels
	}
	return models, nil
}

func agyTail(stderr string) string {
	last := ""
	for line := range strings.SplitSeq(stderr, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			last = trimmed
		}
	}
	if last == "" {
		return ""
	}
	runes := []rune(last)
	if len(runes) > agyDiagnostic {
		last = string(runes[:agyDiagnostic])
	}
	return ": " + last
}
