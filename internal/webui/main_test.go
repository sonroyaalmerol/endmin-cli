package webui

import (
	"os"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.RunWithoutAgy(m)) }
