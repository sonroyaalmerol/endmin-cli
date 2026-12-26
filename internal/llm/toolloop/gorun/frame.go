package gorun

import (
	"encoding/binary"
	"errors"
	"io"
	"slices"
	"sync"
)

type frameKind byte

const (
	frameRequest frameKind = iota + 1
	frameStdout
	frameStderr
	frameCall
	frameReply
	frameTemp
)

const (
	mebibyte       = 1 << 20
	maxCallBytes   = 8 * mebibyte
	pumpChunkBytes = 32 << 10
)

const (
	frameSizeAt = 1
	frameHead   = frameSizeAt + 4
	callHead    = 4
)

const (
	replyCodeAt = 1
	replySizeAt = replyCodeAt + 8
	replyHead   = replySizeAt + 4
)

var errFrame = errors.New("the script sent a malformed frame")

type frameWriter struct {
	mu   sync.Mutex
	w    io.Writer
	head [frameHead]byte
}

func (f *frameWriter) send(kind frameKind, text string, parts ...[]byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	size := len(text)
	for _, part := range parts {
		size += len(part)
	}
	f.head[0] = byte(kind)
	binary.BigEndian.PutUint32(f.head[frameSizeAt:], uint32(size))
	if _, err := f.w.Write(f.head[:]); err != nil {
		return err
	}
	for _, part := range parts {
		if _, err := f.w.Write(part); err != nil {
			return err
		}
	}
	_, err := io.WriteString(f.w, text)
	return err
}

type frameReader struct {
	r    io.Reader
	head [frameHead]byte
	buf  []byte
}

func (f *frameReader) next(want frameKind) ([]byte, error) {
	if _, err := io.ReadFull(f.r, f.head[:]); err != nil {
		return nil, err
	}
	if frameKind(f.head[0]) != want {
		return nil, errFrame
	}
	size := int(binary.BigEndian.Uint32(f.head[frameSizeAt:]))
	f.buf = slices.Grow(f.buf[:0], size)[:size]
	_, err := io.ReadFull(f.r, f.buf)
	return f.buf, err
}

type frameSink struct {
	stdout, stderr io.Writer
	calls          chan<- []byte

	head   [frameHead]byte
	filled int
	left   int
	call   []byte
	temp   string
}

func (s *frameSink) Write(p []byte) (int, error) {
	total := len(p)
	for len(p) > 0 {
		if s.left == 0 {
			n := copy(s.head[s.filled:], p)
			s.filled += n
			p = p[n:]
			if s.filled < frameHead {
				break
			}
			s.filled = 0
			s.left = int(binary.BigEndian.Uint32(s.head[frameSizeAt:]))
			if kind := frameKind(s.head[0]); kind == frameCall || kind == frameTemp {
				if s.left > maxCallBytes {
					return 0, errFrame
				}
				s.call = make([]byte, 0, s.left)
			}
			continue
		}
		n := min(len(p), s.left)
		s.left -= n
		if err := s.take(p[:n]); err != nil {
			return 0, err
		}
		p = p[n:]
	}
	return total, nil
}

func (s *frameSink) take(part []byte) error {
	var err error
	switch frameKind(s.head[0]) {
	case frameStdout:
		_, err = s.stdout.Write(part)
	case frameStderr:
		_, err = s.stderr.Write(part)
	case frameCall:
		s.call = append(s.call, part...)
		if s.left == 0 {
			s.calls <- s.call
		}
	case frameTemp:
		s.call = append(s.call, part...)
		if s.left > 0 {
			break
		}
		if s.temp != "" {
			return errFrame
		}
		s.temp = string(s.call)
	default:
		err = errFrame
	}
	return err
}

func pump(frames *frameWriter, kind frameKind, r io.Reader) error {
	chunk := make([]byte, pumpChunkBytes)
	for {
		n, err := r.Read(chunk)
		if n > 0 {
			if sendErr := frames.send(kind, "", chunk[:n]); sendErr != nil {
				return sendErr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
