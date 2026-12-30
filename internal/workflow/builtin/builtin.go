// Package builtin holds the workflows Endmin comes with, written as the
// manifests a user writes too. What a workflow does besides is in its own
// package under types.
package builtin

import (
	"embed"
	"io/fs"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/manifest"
)

//go:embed */*.yaml */*.md
var files embed.FS

// Names are the names of the workflows, which no other can have.
func Names() []string { return []string{"home", "coding", "ops"} }

// Load is the workflow of that name. Its prompts are templates that read the
// harness's facts; keys name what its system prompt is given besides.
func Load(name string, keys ...string) *manifest.Manifest {
	dir, err := fs.Sub(files, name)
	if err == nil {
		var m *manifest.Manifest
		m, err = manifest.Load(dir, name+".workflow.yaml", func(file, text string) *prompt.Source {
			if file == "prompt.md" {
				return prompt.New(name+"/"+file, text, keys...)
			}
			return prompt.New(name+"/"+file, text)
		})
		if err == nil {
			return m
		}
	}
	panic(err) // the files are part of the program
}
