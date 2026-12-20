// Package modelsdev knows what models.dev publishes about each model: its
// name, context window, output limit, prices and what it can take in. A
// snapshot is built in, and the daemon keeps a fresher copy beside it.
package modelsdev

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

// URL is the whole catalog of models.dev.
const URL = "https://models.dev/api.json"

// maxAge is how long a copy is trusted before it is fetched again.
const maxAge = 24 * time.Hour

// Model is what is known of one model. Prices are USD per million tokens.
type Model struct {
	Name    string `json:"n,omitempty"`
	Context int    `json:"c,omitempty"`
	Output  int    `json:"o,omitempty"`
	// Chat says it answers in text, unlike a speech, image or embedding model.
	Chat   bool    `json:"t,omitempty"`
	Tools  bool    `json:"f,omitempty"`
	Vision bool    `json:"v,omitempty"`
	In     float64 `json:"i,omitempty"`
	Out    float64 `json:"x,omitempty"`
	Read   float64 `json:"r,omitempty"`
	Write  float64 `json:"w,omitempty"`
}

// Catalog is models.dev's models of the providers endmin knows, by endmin's
// provider names.
type Catalog struct {
	Fetched   time.Time                   `json:"at"`
	Providers map[string]map[string]Model `json:"p"`
}

// sources are models.dev's names of the providers endmin names otherwise.
var sources = map[string]string{
	spec.ProviderGemini:      "google",
	spec.ProviderMoonshot:    "moonshotai",
	"moonshot-cn":            "moonshotai-cn",
	"together":               "togetherai",
	"fireworks":              "fireworks-ai",
	"vercel-ai-gateway":      "vercel",
	"zai-coding":             "zai-coding-plan",
	"zai-coding-cn":          "zhipuai-coding-plan",
	"kimi-coding":            "kimi-code-plan-global",
	"kimi-coding-cn":         "kimi-code-plan-cn",
	"ant-ling":               "bailing",
	spec.ProviderCloudflare:  "cloudflare-workers-ai",
	spec.ProviderClaudeOAuth: "anthropic",
}

// Parse reads the whole catalog of models.dev and keeps the providers endmin
// has built in.
func Parse(raw []byte) (*Catalog, error) {
	var all map[string]struct {
		Models map[string]struct {
			Name       string `json:"name"`
			Type       string `json:"type"`
			ToolCall   bool   `json:"tool_call"`
			Modalities struct {
				Input  []string `json:"input"`
				Output []string `json:"output"`
			} `json:"modalities"`
			Limit struct {
				Context int `json:"context"`
				Output  int `json:"output"`
			} `json:"limit"`
			Cost struct {
				Input      float64 `json:"input"`
				Output     float64 `json:"output"`
				CacheRead  float64 `json:"cache_read"`
				CacheWrite float64 `json:"cache_write"`
			} `json:"cost"`
		} `json:"models"`
	}
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, fmt.Errorf("models.dev: %w", err)
	}
	out := &Catalog{Providers: map[string]map[string]Model{}}
	for name := range spec.BuiltinProviders() {
		from, ok := all[source(name)]
		if !ok {
			continue
		}
		models := make(map[string]Model, len(from.Models))
		for id, m := range from.Models {
			models[id] = Model{
				Name: m.Name, Context: m.Limit.Context, Output: m.Limit.Output,
				Chat:  (m.Type == "" || m.Type == "chat") && slices.Contains(m.Modalities.Output, "text"),
				Tools: m.ToolCall, Vision: slices.Contains(m.Modalities.Input, "image"),
				In: m.Cost.Input, Out: m.Cost.Output, Read: m.Cost.CacheRead, Write: m.Cost.CacheWrite,
			}
		}
		out.Providers[name] = models
	}
	if len(out.Providers) == 0 {
		return nil, errors.New("models.dev: none of the providers endmin knows")
	}
	return out, nil
}

func source(provider string) string {
	if name, ok := sources[provider]; ok {
		return name
	}
	return provider
}

// Model finds a model by its provider's name for it.
func (c *Catalog) Model(provider, id string) (Model, bool) {
	if c == nil {
		return Model{}, false
	}
	id, _ = spec.SplitEffort(id)
	models := c.Providers[strings.ToLower(strings.TrimSpace(provider))]
	if m, ok := models[id]; ok {
		return m, true
	}
	// Gemini lists its models as "models/<id>".
	m, ok := models[strings.TrimPrefix(id, "models/")]
	return m, ok
}

// Key finds a model by its "provider/id" key.
func (c *Catalog) Key(key string) (Model, bool) {
	provider, id, ok := strings.Cut(key, "/")
	if !ok {
		return Model{}, false
	}
	return c.Model(provider, id)
}

// Chat are the IDs of a provider's models that answer in text, in order.
func (c *Catalog) Chat(provider string) []string {
	if c == nil {
		return nil
	}
	var out []string
	for id, m := range c.Providers[provider] {
		if m.Chat {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// Info is a model's prices and limits, for spec.ModelInfoer.
func (c *Catalog) Info(provider, id string) (spec.ModelInfo, bool) {
	m, ok := c.Model(provider, id)
	if !ok {
		return spec.ModelInfo{}, false
	}
	return spec.ModelInfo{CostIn: m.In, CostOut: m.Out, CacheRead: m.Read, CacheWrite: m.Write, ContextWindow: m.Context, MaxTokens: m.Output}, true
}

//go:generate go run ./gen

//go:embed snapshot.json
var snapshot []byte

var shared struct {
	mu   sync.RWMutex
	cat  *Catalog
	path string
}

// Default is the freshest catalog there is: the daemon's copy, else the one
// built in.
func Default() *Catalog {
	shared.mu.RLock()
	cat := shared.cat
	shared.mu.RUnlock()
	if cat != nil {
		return cat
	}
	shared.mu.Lock()
	defer shared.mu.Unlock()
	if shared.cat == nil {
		shared.cat = builtIn()
	}
	return shared.cat
}

func builtIn() *Catalog {
	var cat Catalog
	if err := json.Unmarshal(snapshot, &cat); err != nil {
		panic("modelsdev: the built-in snapshot does not read: " + err.Error())
	}
	return &cat
}

// Use keeps the fresher copy at path, and takes it now when it is newer than
// the one built in.
func Use(path string) {
	cat := builtIn()
	if raw, err := os.ReadFile(path); err == nil {
		var kept Catalog
		if json.Unmarshal(raw, &kept) == nil && kept.Fetched.After(cat.Fetched) {
			cat = &kept
		}
	}
	shared.mu.Lock()
	shared.cat, shared.path = cat, path
	shared.mu.Unlock()
}

// Refresh fetches the catalog when the copy in use is a day old, and keeps it
// at the path Use was given.
func Refresh(ctx context.Context, client *http.Client) error {
	shared.mu.RLock()
	path := shared.path
	shared.mu.RUnlock()
	if path == "" || time.Since(Default().Fetched) < maxAge {
		return nil
	}
	cat, err := Fetch(ctx, client)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(cat)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := fileio.WriteAtomic(path, raw, 0o600); err != nil {
		return err
	}
	shared.mu.Lock()
	shared.cat = cat
	shared.mu.Unlock()
	return nil
}

// Fetch reads the catalog from models.dev.
func Fetch(ctx context.Context, client *http.Client) (cat *Catalog, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, URL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer base.JoinErr(&err, resp.Body.Close)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("models.dev: %s", resp.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, err
	}
	cat, err = Parse(raw)
	if err != nil {
		return nil, err
	}
	cat.Fetched = time.Now().UTC()
	return cat, nil
}

// Live prices models with whichever catalog is in use at the time.
type Live struct{}

func (Live) Info(provider, id string) (spec.ModelInfo, bool) { return Default().Info(provider, id) }
