package artifact

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/storage/packed"
)

const recordKind = 1

type header struct {
	URI          string `json:"uri"`
	Rev          int64  `json:"rev"`
	GlossaryHash string `json:"glossary_hash,omitempty"`
	At           int64  `json:"at"`
}

func (h header) revision(uri URI, content []byte) Revision {
	return Revision{URI: uri, Rev: h.Rev, GlossaryHash: h.GlossaryHash, ContentHash: contentHash(content), At: time.Unix(h.At, 0)}
}

// encodeRecord packs content behind its header.
func encodeRecord(head header, content []byte) ([]byte, error) {
	encoded, err := json.Marshal(head)
	if err != nil {
		return nil, err
	}
	payload := make([]byte, 0, binary.MaxVarintLen64+len(encoded)+len(content))
	payload = binary.AppendUvarint(payload, uint64(len(encoded)))
	payload = append(payload, encoded...)
	return packed.Pack(append(payload, content...))
}

func decodeRecord(payload []byte) (header, []byte, error) {
	length, read := binary.Uvarint(payload)
	if read <= 0 || length > uint64(len(payload)-read) {
		return header{}, nil, fmt.Errorf("%w: bad artifact record", packed.ErrCorrupt)
	}
	end := read + int(length)
	var head header
	if err := json.Unmarshal(payload[read:end], &head); err != nil {
		return header{}, nil, fmt.Errorf("%w: %w", packed.ErrCorrupt, err)
	}
	return head, payload[end:], nil
}
