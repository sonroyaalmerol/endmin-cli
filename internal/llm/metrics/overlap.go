package metrics

import (
	"encoding/json"
	"hash/maphash"
	"strings"
)

const maxLines = 16384

type LineDigest struct {
	key  uint64
	size int
}

func ReadLines(name, args, text string) []LineDigest {
	if name != "read_file" || text == "" {
		return nil
	}
	var in struct{ Path string }
	if json.Unmarshal([]byte(args), &in) != nil || in.Path == "" {
		return nil
	}
	path := maphash.String(inputSeed, in.Path)
	var lines []LineDigest
	for line := range strings.SplitSeq(text, "\n") {
		if len(line) < 4 || strings.HasPrefix(line, "[lines ") {
			continue
		}
		lines = append(lines, LineDigest{path ^ maphash.String(inputSeed, line), len(line)})
		if len(lines) >= maxLines {
			break
		}
	}
	return lines
}

type lineOwner struct {
	worker     uint64
	generation int
}

func (p *unitProgress) measureOverlap(key conversationKey, r *ToolRecord) {
	if key.worker == 0 || len(r.ReadLines) == 0 {
		return
	}
	if p.lines == nil {
		p.lines = make(map[uint64]lineOwner)
	}
	current := lineOwner{key.worker, p.compactions[key]}
	for _, line := range r.ReadLines {
		prior, ok := p.lines[line.key]
		if ok && prior.worker != current.worker {
			r.SharedBytes += int64(line.size)
		} else if ok && prior.generation != current.generation {
			r.RecoveredBytes += int64(line.size)
		}
		if !ok && len(p.lines) >= maxLines {
			clear(p.lines)
		}
		p.lines[line.key] = current
	}
}
