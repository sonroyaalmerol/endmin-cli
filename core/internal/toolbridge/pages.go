package toolbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
)

// An agent may not show a model a long tool result: agy writes one over
// 10 KiB to a file and gives the model a link instead, which the model rarely
// opens. Results it would treat so come in parts, each small enough, and the
// model asks for the next with read_more.

const (
	// pageBytes is how much of a result one part holds.
	pageBytes = workflow.ReadMorePartBytes
	// keptResults is how many long results wait for their next parts.
	keptResults   = 16
	keptPageBytes = 2 << 20

	pageNoteFmt = "\n\n[Part %d of %d of this result. Read the next with read_more {\"id\":%q,\"part\":%d}.]"
	pageLastFmt = "\n\n[Part %d of %d of this result; it ends here.]"

	shortestFirstPart = 200
	standingSep       = "\n\n"
)

func FitsFirstPart(text, standing string) bool {
	return min(len(text), shortestFirstPart)+len(standingSep)+len(standing) <= pageBytes
}

var readMoreDescription = prompt.New("toolbridge/read_more", `Read the next part of a long tool result, as its end says.`)

// pages are the long results of a session, until their parts are read.
type Pages struct {
	mu    sync.Mutex
	next  int
	order []string
	parts map[string][]string
	sizes map[string]int
	bytes int
}

// split cuts text into parts of at most size bytes, at a line end where it
// can.
func split(text string, size int) []string {
	var parts []string
	for len(text) > size {
		cut := size
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		if line := strings.LastIndexByte(text[:cut], '\n'); line > size/2 {
			cut = line + 1
		}
		parts = append(parts, text[:cut])
		text = text[cut:]
	}
	return append(parts, text)
}

// keep keeps a long text and returns its first part.
func (p *Pages) Keep(text string) string {
	return p.KeepWith(text, "")
}

func (p *Pages) KeepWith(text, standing string) string {
	if standing != "" {
		standing = standingSep + standing
	}
	if len(text)+len(standing) <= pageBytes {
		return text + standing
	}
	first := split(text, pageBytes-len(standing))[0]
	parts := append([]string{first}, split(text[len(first):], pageBytes)...)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.parts == nil {
		p.parts = map[string][]string{}
		p.sizes = map[string]int{}
	}
	p.next++
	id := "r" + strconv.Itoa(p.next)
	size := 0
	for _, part := range parts {
		size += len(part)
	}
	p.parts[id], p.order = parts, append(p.order, id)
	p.sizes[id] = size
	p.bytes += size
	dropped := 0
	for len(p.order)-dropped > 1 && (len(p.order)-dropped > keptResults || p.bytes > keptPageBytes) {
		old := p.order[dropped]
		p.bytes -= p.sizes[old]
		delete(p.parts, old)
		delete(p.sizes, old)
		dropped++
	}
	if dropped > 0 {
		n := copy(p.order, p.order[dropped:])
		clear(p.order[n:])
		p.order = p.order[:n]
	}
	return first + standing + fmt.Sprintf(pageNoteFmt, 1, len(parts), id, 2)
}

func (p *Pages) ReadMoreTool() toolloop.Tool {
	return toolloop.Tool{
		Name:        workflow.ReadMoreTool,
		Description: readMoreDescription.Text(),
		Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["id","part"],"properties":{"id":{"type":"string"},"part":{"type":"integer","minimum":2}}}`),
		Run: func(_ context.Context, args json.RawMessage) (string, error) {
			var input struct {
				ID   string `json:"id"`
				Part int    `json:"part"`
			}
			if err := toolloop.DecodeArgs(args, &input); err != nil {
				return "", err
			}

			p.mu.Lock()
			parts := p.parts[input.ID]
			p.mu.Unlock()
			switch {
			case parts == nil:
				return "", errors.New("that result is gone; call its tool again")
			case input.Part < 1 || input.Part > len(parts):
				return "", fmt.Errorf("that result has parts 1 to %d", len(parts))
			case input.Part == len(parts):
				return parts[input.Part-1] + fmt.Sprintf(pageLastFmt, input.Part, len(parts)), nil
			}
			return parts[input.Part-1] + fmt.Sprintf(pageNoteFmt, input.Part, len(parts), input.ID, input.Part+1), nil
		},
	}
}
