package lsp

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

const (
	lengthHeader    = "Content-Length"
	maxMessageBytes = 8 << 20
)

var errFrame = errors.New("lsp: a message has no usable length")

func writeFrame(w io.Writer, body []byte) error {
	frame := fmt.Appendf(nil, "%s: %d\r\n\r\n", lengthHeader, len(body))
	_, err := w.Write(append(frame, body...))
	return err
}

func readFrame(r *bufio.Reader) ([]byte, error) {
	length := -1
	for {
		line, err := r.ReadSlice('\n')
		if err != nil {
			return nil, err
		}
		header := strings.TrimSpace(string(line))
		if header == "" {
			break
		}
		name, value, _ := strings.Cut(header, ":")
		if !strings.EqualFold(name, lengthHeader) {
			continue
		}
		if length, err = strconv.Atoi(strings.TrimSpace(value)); err != nil {
			return nil, errFrame
		}
	}
	if length < 0 || length > maxMessageBytes {
		return nil, errFrame
	}
	body := make([]byte, length)
	_, err := io.ReadFull(r, body)
	return body, err
}
