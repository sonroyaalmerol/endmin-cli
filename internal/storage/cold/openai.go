package cold

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const (
	embeddingsPath       = "/embeddings"
	defaultEmbedTimeout  = 30 * time.Second
	maxEmbeddingsMiB     = 16
	maxEmbeddingsAnswer  = maxEmbeddingsMiB << 20
	embedErrorBodyLength = 200
	embedErrorBodyRead   = 4 << 10
)

type OpenAIConfig struct {
	BaseURL string
	Model   string
	APIKey  string
	Timeout time.Duration
	Doer    spec.Doer
}

type OpenAIEmbedder struct {
	endpoint string
	model    string
	apiKey   string
	timeout  time.Duration
	doer     spec.Doer
}

func NewOpenAIEmbedder(cfg OpenAIConfig) (*OpenAIEmbedder, error) {
	if cfg.Model == "" {
		return nil, errors.New("cold: an embedder needs a model")
	}
	endpoint, err := embeddingsEndpoint(cfg.BaseURL)
	if err != nil {
		return nil, err
	}
	e := &OpenAIEmbedder{endpoint: endpoint, model: cfg.Model, apiKey: cfg.APIKey, timeout: cfg.Timeout, doer: cfg.Doer}
	if e.timeout <= 0 {
		e.timeout = defaultEmbedTimeout
	}
	if e.doer == nil {
		e.doer = &http.Client{}
	}
	return e, nil
}

func embeddingsEndpoint(baseURL string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("cold: embedder base URL %q: %w", baseURL, err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" || parsed.Host == "" {
		return "", fmt.Errorf("cold: embedder base URL %q is not an http or https URL", baseURL)
	}
	if strings.HasSuffix(parsed.Path, embeddingsPath) {
		return trimmed, nil
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/") + embeddingsPath
	return parsed.String(), nil
}

func (e *OpenAIEmbedder) Embed(ctx context.Context, texts []string) (vectors [][]float32, err error) {
	if len(texts) == 0 {
		return nil, nil
	}
	body, err := json.Marshal(struct {
		Model string   `json:"model"`
		Input []string `json:"input"`
	}{e.model, texts})
	if err != nil {
		return nil, fmt.Errorf("cold: encode the request: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("cold: build the request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if e.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+e.apiKey)
	}
	resp, err := e.doer.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cold: send the request: %w", err)
	}
	defer base.JoinErr(&err, resp.Body.Close)
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		head, err := io.ReadAll(io.LimitReader(resp.Body, embedErrorBodyRead))
		if err != nil {
			return nil, fmt.Errorf("cold: read the %s answer: %w", resp.Status, err)
		}
		return nil, fmt.Errorf("cold: embeddings answered %s: %s", resp.Status, base.Clip(string(head), embedErrorBodyLength))
	}
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxEmbeddingsAnswer+1))
	if err != nil {
		return nil, fmt.Errorf("cold: read the answer: %w", err)
	}
	if len(answer) > maxEmbeddingsAnswer {
		return nil, fmt.Errorf("cold: the answer is larger than %d MiB", maxEmbeddingsMiB)
	}
	return decodeEmbeddings(answer, len(texts))
}

func decodeEmbeddings(answer []byte, wanted int) ([][]float32, error) {
	var decoded struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(answer, &decoded); err != nil {
		return nil, fmt.Errorf("cold: decode the answer: %w", err)
	}
	if len(decoded.Data) != wanted {
		return nil, fmt.Errorf("cold: %d embeddings for %d texts", len(decoded.Data), wanted)
	}
	vectors := make([][]float32, wanted)
	dimensions := len(decoded.Data[0].Embedding)
	for _, item := range decoded.Data {
		if item.Index < 0 || item.Index >= wanted {
			return nil, fmt.Errorf("cold: embedding index %d is out of range", item.Index)
		}
		if vectors[item.Index] != nil {
			return nil, fmt.Errorf("cold: embedding index %d is there twice", item.Index)
		}
		if len(item.Embedding) == 0 {
			return nil, fmt.Errorf("cold: embedding %d is empty", item.Index)
		}
		if len(item.Embedding) != dimensions {
			return nil, fmt.Errorf("%w: %d and %d", ErrDimensions, dimensions, len(item.Embedding))
		}
		vectors[item.Index] = item.Embedding
	}
	return vectors, nil
}
