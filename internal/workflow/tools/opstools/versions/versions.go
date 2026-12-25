// Package versions compares image tags and Helm chart releases for ops sessions.
package versions

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/ops/kube/upgrades"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// Name is the tool that looks up newer versions.
const Name = "version_check"

var description = prompt.New("tools/opstools/versions/description", "Find what container images and Helm charts can be upgraded to, read from their registry or repository now. "+
	"For an image: the newest tag of the same variant (alpine stays alpine, no pre-releases), the newest within the same major and minor version, and its digest. "+
	"For a chart: the same, the change of app version, dependencies and needed Kubernetes version, and which default values are new, changed or gone. "+
	"For one item it adds the release notes between the {{lit \"two\"}} versions when its source publishes them on GitHub or Codeberg, with the lines an upgrade must heed first. "+
	"Public registries and repositories only.")

var versionSpec = adapter.Register(adapter.ToolSpec{
	Name:          Name,
	ExecutionMode: adapter.ExecutionParallel,
	Label:         "Look up newer versions",
	Description:   description.Text(),
	Parameters: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{` +
		`"images":{"type":"array","maxItems":20,"items":{"type":"string"},"description":"Images as the containers have them, such as ghcr.io/me/app:1.2.3"},` +
		`"charts":{"type":"array","maxItems":20,"items":{"type":"object","additionalProperties":false,"required":["repo","name"],"properties":{` +
		`"repo":{"type":"string","description":"Helm repository URL, or oci:// registry path without the chart's name"},` +
		`"name":{"type":"string"},"version":{"type":"string","description":"The version in use"}}}},` +
		`"to":{"type":"string","description":"For one item: the version to compare with, instead of the newest"},` +
		`"source":{"type":"string","description":"For one item: its source repository, such as https://github.com/me/app, when it does not say itself"},` +
		`"notes":{"type":"boolean","description":"Read release notes; default only for one item, as they are long"}}}`),
})

func Tool(cache string) toolkit.Tool {
	return toolkit.Tool{
		Spec: versionSpec,
		Run: func(ctx context.Context, params json.RawMessage, update adapter.Update) (adapter.ToolResult, error) {
			var args struct {
				Images []string
				Charts []struct{ Repo, Name, Version string }
				To     string
				Source string
				Notes  *bool
			}
			if err := toolkit.Decode(params, &args); err != nil {
				return toolkit.Fail("%v", err), nil
			}
			items := len(args.Images) + len(args.Charts)
			switch {
			case items == 0:
				return toolkit.Fail("give images or charts to look up"), nil
			case items > 1 && args.To+args.Source != "":
				return toolkit.Fail("to and source are for one item; look the others up on their own"), nil
			}
			notes := items == 1
			if args.Notes != nil {
				notes = *args.Notes
			}
			client := &upgrades.Client{Cache: cache}
			var found []string
			failed := 0
			add := func(what string, look func() (string, error)) {
				if update != nil {
					update("looking up " + what)
				}
				text, err := look()
				if err != nil {
					failed++
					text = strings.TrimSpace(text + "\n" + err.Error())
				}
				found = append(found, strings.TrimSpace(text))
			}
			for _, image := range args.Images {
				add(image, func() (string, error) { return client.Image(ctx, image, args.To, args.Source, notes) })
			}
			for _, c := range args.Charts {
				add("chart "+c.Name, func() (string, error) {
					return client.Chart(ctx, c.Repo, c.Name, c.Version, args.To, args.Source, notes)
				})
			}
			if ctx.Err() != nil {
				return adapter.ToolResult{}, ctx.Err()
			}
			return adapter.ToolResult{Text: strings.Join(found, "\n\n"), IsError: failed == items}, nil
		},
	}
}
