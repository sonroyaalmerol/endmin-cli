package ports

func CapMaxTokens(models Models, ref ModelRef, limit int) int {
	if models == nil {
		return limit
	}
	informer, ok := models.(ModelInfoer)
	if !ok {
		return limit
	}
	info, ok := informer.Info(ref.Provider, ref.ID)
	if !ok || info.MaxTokens <= 0 {
		return limit
	}
	return min(limit, info.MaxTokens)
}
