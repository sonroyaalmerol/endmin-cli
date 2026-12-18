// Command gen writes the snapshot of models.dev that endmin has built in.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelsdev"
)

func main() {
	if err := run(); err != nil {
		if _, writeErr := fmt.Fprintln(os.Stderr, err); writeErr != nil {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

func run() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cat, err := modelsdev.Fetch(ctx, http.DefaultClient)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(cat)
	if err != nil {
		return err
	}
	return os.WriteFile("snapshot.json", append(raw, '\n'), 0o644)
}
