// Package contextbudget decides when a conversation no longer fits its model's
// context window and which parts of it give way first.
package contextbudget

import (
	"errors"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelsdev"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const (
	DefaultWindow = 128_000

	percentWhole     = 100
	watermarkPercent = 80
	headroomPercent  = 80
)

func ConfiguredWindow(models spec.ModelConfig, model string) int {
	if size := models.ContextWindowFor(model); size > 0 {
		return size
	}
	known, _ := modelsdev.Default().Key(model)
	return known.Context
}

func WindowOrDefault(window int) int64 {
	if window > 0 {
		return int64(window)
	}
	return DefaultWindow
}

var ErrWindow = errors.New("the required prompt, tools and reply exceed the model window")

type Budget struct {
	Window       int64
	Output       int64
	SchemaTokens int64
	Calibration  Calibration
}

func (b Budget) limit() int64 {
	return min(b.Window*watermarkPercent/percentWhole, b.Window-b.Output)
}

func (b Budget) Exceeded(promptTokens int64) bool {
	return promptTokens >= b.limit()
}

func (b Budget) Fits(messages []llm.Message) bool {
	estimated := PromptTokens(messages, nil) + b.SchemaTokens
	return min(b.Calibration.Grown(estimated), b.Calibration.Tokens(estimated)) <= b.Window-b.Output
}

func (b Budget) Target() int {
	return b.MessageRoom(min(b.Window/2, b.limit()*headroomPercent/percentWhole))
}

func (b Budget) MessageRoom(promptTokens int64) int {
	return int(max(b.Calibration.EstimateFor(promptTokens)-b.SchemaTokens, 1) * BytesPerToken)
}
