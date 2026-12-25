// Package preview is the preview tool: it shows the user what is being
// built, wherever they are. The harness knows how the user reaches this
// machine and serves the preview the same way (see internal/ui/preview), so no
// model has to think of hosts, ports or tunnels.
package preview

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/risk"
	"github.com/sonroyaalmerol/endmin-cli/internal/ui/preview"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/toolkit"
)

// Name is the tool's name.
const Name = "preview"

// Prompt tells a model when to use the tool.
var Prompt = prompt.New("tools/preview", "Previews: the user may be on another machine, where your localhost is not theirs. "+
	"Whenever there is something to open in a browser, such as a dev server you started, a page, a report or a prototype, "+
	"open it with the {{tool \"preview\"}} tool and give the user the link it returns, never a localhost address you made up. "+
	"Do not bind servers to {{lit \"0.0.0.0\"}}, set up tunnels or ask the user to forward ports: the tool takes care of how they reach it.")

var schema = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["action"],"properties":{` +
	`"action":{"type":"string","enum":["open","list","stop"],"description":"open: show target and get its links. list: what is shown, with links for where the user is now. stop: end the preview of target, or all without one"},` +
	`"target":{"type":"string","description":"The port a server listens at, such as 3000; a URL of this machine, such as http://localhost:3000/admin; or a file or folder of the project, such as dist or report.html. stop: as list names it"},` +
	`"public":{"type":"boolean","description":"open: also make a link that works for anyone on the internet who has it. Only when the user asked to share it, or to use it from a device that is not theirs; the user is asked to confirm"}}}`)

// Lending gives every workflow the tool.
func Lending() adapter.Lending {
	return adapter.Lending{Tool: Tool}
}

type args struct {
	Action string `json:"action"`
	Target string `json:"target"`
	Public bool   `json:"public"`
}

const (
	optionShare = "Make it public"
	optionNo    = "Don't"
)

var description = prompt.New("tools/preview/description", "Show the user a dev server, page or folder of this machine in their own browser, wherever they are: on this machine, "+
	"over ssh, on another of their devices or anywhere else. It returns the link that works from where they are. "+
	"Start a server first, in the background, as it is bound: hot reload and websockets work through the preview. "+
	"A preview ends with the session. Each port needs its own: when a page calls an API on another port, prefer the dev server's proxy for it.")

var toolSpec = adapter.Register(adapter.ToolSpec{
	Name: Name, Label: "Show a preview", Description: description.Text(), Parameters: schema, Prompt: Prompt.Text(), Deferred: true,
})

func Tool(deps adapter.Deps) toolkit.Tool {
	return toolkit.Tool{
		Spec: toolSpec,
		Run: func(ctx context.Context, params json.RawMessage, _ adapter.Update) (adapter.ToolResult, error) {
			var a args
			if err := toolkit.Decode(params, &a); err != nil {
				return toolkit.Fail("%v", err), nil
			}
			if deps.Previews == nil {
				return toolkit.Fail("previews are served by the endmin daemon, which this session does not run in"), nil
			}
			switch a.Action {
			case "open":
				return open(ctx, deps, a)
			case "list":
				return list(deps.Previews), nil
			case "stop":
				n := deps.Previews.Stop(strings.TrimSpace(a.Target))
				if n == 0 {
					return toolkit.Fail("nothing like that is shown; list says what is"), nil
				}
				return toolkit.Text(fmt.Sprintf("Ended %d preview(s).", n)), nil
			}
			return toolkit.Fail("unknown action %q: use open, list or stop", a.Action), nil
		},
	}
}

func open(ctx context.Context, deps adapter.Deps, a args) (adapter.ToolResult, error) {
	if strings.TrimSpace(a.Target) == "" {
		return toolkit.Fail("open needs a target: a port, a URL of this machine, or a file or folder"), nil
	}
	if a.Public {
		if deps.Host == nil || !deps.Host.HasUI() {
			return toolkit.Fail("nobody is there to agree to a public link; open it without public"), nil
		}
		question := fmt.Sprintf("Make %s public? Anyone on the internet who has the link can open and use it, until this session ends or the preview is stopped.", a.Target)
		if verdict := risk.Ask(ctx, deps.Host, risk.Extreme, question, optionShare, optionNo); verdict != risk.Approved {
			return toolkit.Fail("%s", verdict.Told("The user does not want it public. Open it without public instead.")), nil
		}
	}
	shown, err := deps.Previews.Open(ctx, a.Target, a.Public)
	if err != nil {
		return toolkit.Fail("%v", err), nil
	}
	return toolkit.Text(describe(shown)), nil
}

func list(previews preview.ForRun) adapter.ToolResult {
	shown := previews.List()
	if len(shown) == 0 {
		return toolkit.Text("Nothing is shown.")
	}
	parts := make([]string, len(shown))
	for i, p := range shown {
		parts[i] = describe(p)
	}
	return toolkit.Text(strings.Join(parts, "\n\n"))
}

func describe(p preview.Preview) string {
	var b base.TextBuffer
	b.Addf("%s is shown.", p.Target)
	var others []preview.Link
	for _, link := range p.Links {
		if link.Yours {
			b.Addf("\nGive the user this link, which works from where they are now: %s", link.URL)
			continue
		}
		others = append(others, link)
	}
	for _, link := range others {
		b.Addf("\nFor %s: %s", link.For, link.URL)
	}
	if p.Hint != "" {
		b.Addf("\n%s", p.Hint)
	}
	return b.String()
}
