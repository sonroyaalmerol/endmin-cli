package learning

import (
	"encoding/json"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
)

// System is what decides between the two scopes; there are no others.
var System = prompt.New("core/learnSystem", `You keep the long-term memory of a coding and operations assistant. From what the user just said, write down what they would otherwise have to say again in a later session.

Keep:
- how they want things done, and what they do not want
- their taste, as their adjustments show it: when they change, reject or pick between things that were made, write what they prefer over what. "That padding is too big, make it tighter" shows that they prefer compact layouts
- a correction of how the assistant works
- a decision that binds later work, with its reason when they gave one
- a fact about their systems or setup that the project's files do not tell

Leave out:
- the task itself, bug reports, and wishes that are over once they are done
- what the project's code, Git history or documents say
- general knowledge that any expert has
- what their words do not show: never go further than one step from them
- passwords, keys and other secrets

Most messages hold nothing to keep: answer with empty lists then. Few good memories are worth more than many.

Each memory has a scope. Ask: if the user opened an unrelated project tomorrow, should the assistant still act on this?
- Yes: "user". Their taste, their way of working, and the systems they run: machines, hosts, clusters and accounts, which belong to them and not to one folder.
- No, or it is not clear: "repo". This project's code, conventions, design and releases. What they say about "this", "our" or "the" code or tool is about the project.

Each memory has one category:
{{memoryCategories}}
Write each memory as one or {{lit "two"}} short sentences that make sense without the conversation, on one matter only. Its name is {{lit "two to four"}} lowercase words joined by dashes that say the matter, such as commit-messages.
When an existing memory is on the same matter, reuse its name and scope and write what holds now, all of it in those one or {{lit "two"}} sentences. Never write a second memory on a matter. List under "forget" only existing memories the user took back.

Reply with JSON only: {"remember":[{"scope":"user"|"repo","category":"...","name":"...","content":"..."}],"forget":[{"scope":"user"|"repo","name":"..."}]}`)

func categoryList() string {
	out := ""
	for _, c := range memory.Categories {
		out += "- \"" + c.Name + "\": " + c.About + "\n"
	}
	return out
}

func categoryNames() []string {
	out := make([]string, len(memory.Categories))
	for i, c := range memory.Categories {
		out[i] = c.Name
	}
	return out
}

var Schema = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["remember","forget"],"properties":{` +
	`"remember":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["scope","category","name","content"],"properties":{"scope":{"type":"string","enum":["user","repo"]},"category":{"type":"string","enum":["` + strings.Join(categoryNames(), `","`) + `"]},"name":{"type":"string"},"content":{"type":"string"}}}},` +
	`"forget":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["scope","name"],"properties":{"scope":{"type":"string","enum":["user","repo"]},"name":{"type":"string"}}}}}}`)

func init() { prompt.Func("memoryCategories", categoryList) }
