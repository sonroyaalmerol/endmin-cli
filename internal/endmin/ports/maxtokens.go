package ports

// CapMaxTokens clamps a requested completion limit against the model's own
// output cap and its context window. Either bound may be missing (<= 0); the
// surviving bound still applies, so a model that only publishes a context
// window is not treated as unbounded.
func CapMaxTokens(models Models, ref ModelRef, limit int) int {
	if models == nil {
		return limit
	}
	informer, ok := models.(ModelInfoer)
	if !ok {
		return limit
	}
	info, ok := informer.Info(ref.Provider, ref.ID)
	if !ok {
		return limit
	}
	capped := limit
	if info.MaxTokens > 0 {
		capped = min(capped, info.MaxTokens)
	}
	if info.ContextWindow > 0 {
		capped = min(capped, info.ContextWindow)
	}
	return capped
}
