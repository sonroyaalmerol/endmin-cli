package backup

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strconv"
	"time"
	"unicode/utf8"
)

// MarshalJSON writes the ID as a JSON string without a string in between.
func (id ID) MarshalJSON() ([]byte, error) { return id.appendJSON(make([]byte, 0, 2*len(id)+2)), nil }

func (id ID) appendJSON(dst []byte) []byte {
	dst = append(dst, '"')
	dst = hex.AppendEncode(dst, id[:])
	return append(dst, '"')
}

// UnmarshalJSON reads the hex of a JSON string straight into the ID.
func (id *ID) UnmarshalJSON(data []byte) error {
	if len(data) != 2*len(id)+2 || data[0] != '"' || data[len(data)-1] != '"' {
		return fmt.Errorf("%s is not an ID", data)
	}
	if _, err := hex.Decode(id[:], data[1:len(data)-1]); err != nil {
		return fmt.Errorf("%s is not an ID: %w", data, err)
	}
	return nil
}

// appendNode writes a node byte for byte as encoding/json writes restic's,
// with no reflection and nothing but dst to hold it.
func appendNode(dst []byte, n *Node) []byte {
	dst = append(dst, `{"name":`...)
	dst = appendString(dst, quotedName(n.Name))
	dst = append(dst, `,"type":`...)
	dst = appendString(dst, n.Type)
	if n.Mode != 0 {
		dst = append(dst, `,"mode":`...)
		dst = strconv.AppendUint(dst, uint64(n.Mode), 10)
	}
	dst = appendTime(append(dst, `,"mtime":`...), n.ModTime)
	dst = appendTime(append(dst, `,"atime":`...), n.AccessTime)
	dst = appendTime(append(dst, `,"ctime":`...), n.ChangeTime)
	dst = strconv.AppendUint(append(dst, `,"uid":`...), uint64(n.UID), 10)
	dst = strconv.AppendUint(append(dst, `,"gid":`...), uint64(n.GID), 10)
	if n.User != "" {
		dst = appendString(append(dst, `,"user":`...), n.User)
	}
	if n.Group != "" {
		dst = appendString(append(dst, `,"group":`...), n.Group)
	}
	for _, field := range [...]struct {
		name  string
		value uint64
	}{{`,"inode":`, n.Inode}, {`,"device_id":`, n.DeviceID}, {`,"size":`, n.Size}, {`,"links":`, n.Links}} {
		if field.value != 0 {
			dst = strconv.AppendUint(append(dst, field.name...), field.value, 10)
		}
	}
	if n.LinkTarget != "" {
		dst = appendString(append(dst, `,"linktarget":`...), n.LinkTarget)
		if !utf8.ValidString(n.LinkTarget) {
			dst = append(dst, `,"linktarget_raw":"`...)
			dst = base64.StdEncoding.AppendEncode(dst, []byte(n.LinkTarget))
			dst = append(dst, '"')
		}
	}
	dst = append(dst, `,"content":`...)
	if n.Content == nil {
		dst = append(dst, "null"...)
	} else {
		dst = append(dst, '[')
		for i, id := range n.Content {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = id.appendJSON(dst)
		}
		dst = append(dst, ']')
	}
	if n.Subtree != nil {
		dst = n.Subtree.appendJSON(append(dst, `,"subtree":`...))
	}
	return append(dst, '}')
}

// quotedName is a name as restic keeps it: quoted by strconv.Quote, without
// the quotes. Most names need nothing, and are not copied.
func quotedName(name string) string {
	for i := 0; i < len(name); i++ {
		if c := name[i]; c < ' ' || c > '~' || c == '"' || c == '\\' {
			quoted := strconv.Quote(name)
			return quoted[1 : len(quoted)-1]
		}
	}
	return name
}

func appendTime(dst []byte, t time.Time) []byte {
	dst = append(dst, '"')
	dst = fixTime(t).AppendFormat(dst, time.RFC3339Nano)
	return append(dst, '"')
}

const hexDigits = "0123456789abcdef"

// appendString writes a JSON string as encoding/json does, HTML characters
// and invalid UTF-8 included.
func appendString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			if c >= ' ' && c != '"' && c != '\\' && c != '<' && c != '>' && c != '&' {
				i++
				continue
			}
			dst = append(dst, s[start:i]...)
			switch c {
			case '"', '\\':
				dst = append(dst, '\\', c)
			case '\b':
				dst = append(dst, '\\', 'b')
			case '\f':
				dst = append(dst, '\\', 'f')
			case '\n':
				dst = append(dst, '\\', 'n')
			case '\r':
				dst = append(dst, '\\', 'r')
			case '\t':
				dst = append(dst, '\\', 't')
			default:
				dst = append(dst, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0xf])
			}
			i++
			start = i
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			dst = append(dst, s[start:i]...)
			dst = append(dst, `�`...)
			i += size
			start = i
			continue
		}
		if r == ' ' || r == ' ' {
			dst = append(dst, s[start:i]...)
			dst = append(dst, '\\', 'u', '2', '0', '2', hexDigits[r&0xf])
			i += size
			start = i
			continue
		}
		i += size
	}
	dst = append(dst, s[start:]...)
	return append(dst, '"')
}
