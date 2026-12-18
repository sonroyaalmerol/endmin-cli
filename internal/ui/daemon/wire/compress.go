package wire

import (
	"compress/flate"
	"io"
	"net"
	"sync"
)

// Compress is conn with what goes over it compressed, for a link where bytes
// cost time. Writes are held until Flush, which sends them as one block the
// other side decodes at once; both ends of a link compress or neither does.
func Compress(conn net.Conn) net.Conn {
	w, err := flate.NewWriter(conn, flate.BestSpeed)
	if err != nil {
		// Only an invalid level fails, which BestSpeed is not.
		panic(err)
	}
	return &compressed{Conn: conn, w: w, r: flate.NewReader(conn)}
}

// Flusher is a link that holds writes until Flush.
type Flusher interface {
	Flush() error
}

type compressed struct {
	net.Conn
	mu sync.Mutex
	w  *flate.Writer
	r  io.ReadCloser
}

func (c *compressed) Read(p []byte) (int, error) { return c.r.Read(p) }

func (c *compressed) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.w.Write(p)
}

func (c *compressed) Flush() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.w.Flush()
}

// Close ends the link. What was written and not flushed is not sent: every
// write that matters is flushed when it is made.
// The reader is left to fail on the closed link: closing it would race a
// read in progress.
func (c *compressed) Close() error {
	return c.Conn.Close()
}
