package core

import (
	"io/fs"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
)

func codingType() Type {
	return Type{
		Name:  TypeCoding,
		Title: "Coding",
		SystemPrompt: func() (string, error) {
			data, err := fs.ReadFile(workflow.AssetFiles(), SystemPromptAsset)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
		Describe: endmin.Describe,
		New: func(host *Host, opts Options) (Driver, error) {
			judge := llm.NewScopeChecker(opts.Models, host)
			return endmin.New(host, opts.Runner, opts.Doer, endmin.Config{
				AgentDir:  opts.AgentDir,
				Models:    opts.Models,
				Secrets:   opts.Secrets,
				Skills:    opts.Skills,
				Env:       opts.Env,
				Registry:  opts.Registry,
				Scope:     judge,
				ScopeTurn: judge,
				Events: func(kind string, data any) {
					host.emit(EventType(kind), host.SessionID(), data)
				},
			}), nil
		},
	}
}
