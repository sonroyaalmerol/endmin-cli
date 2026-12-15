package settings

import (
	"os"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
)

func EnvFunc(store *Store, base func(string) string) func(string) string {
	if base == nil {
		base = os.Getenv
	}
	return func(key string) string {
		if store == nil || key != llm.WebBraveKeyEnv {
			return base(key)
		}
		value, ok, err := store.Secret(SecretBrave)
		if err != nil || !ok {
			return base(key)
		}
		return strings.TrimSpace(value)
	}
}
