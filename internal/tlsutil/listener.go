// SPDX-License-Identifier: AGPL-3.0-only

package tlsutil

import (
	"errors"
	"net"
	"sync"
)

// recordHandshake is the content type of a TLS handshake record, the
// first byte every TLS client sends (RFC 8446, 5.1).
const recordHandshake = 0x16

// ErrNotTLS ends a connection whose client did not start with a TLS
// handshake.
var ErrNotTLS = errors.New("the client did not start a TLS handshake")

// HandshakeOnly wraps l so that a connection whose first byte is not the
// start of a TLS handshake fails at its first read with ErrNotTLS and is
// closed without an answer. net/http answers plain HTTP sent to its TLS
// port with "HTTP/1.0 400 Bad Request ... Client sent an HTTP request to
// an HTTPS server.", text of its own that tells a Go server apart; with
// this, the TLS layer never sees such a record. The check is made in
// Read, during the handshake that net/http runs in the connection's own
// goroutine under its handshake timeout, never in Accept: a slow client
// holds up nobody else.
func HandshakeOnly(l net.Listener) net.Listener { return handshakeListener{l} }

type handshakeListener struct{ net.Listener }

func (l handshakeListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &handshakeConn{Conn: c}, nil
}

// handshakeConn checks the first byte read from the connection.
type handshakeConn struct {
	net.Conn
	mu      sync.Mutex
	checked bool
	refused bool
}

func (c *handshakeConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	if c.checked {
		refused := c.refused
		c.mu.Unlock()
		if refused {
			return 0, ErrNotTLS
		}
		return c.Conn.Read(p)
	}
	defer c.mu.Unlock()
	n, err := c.Conn.Read(p)
	if n == 0 {
		return n, err
	}
	c.checked = true
	if p[0] != recordHandshake {
		c.refused = true
		return 0, ErrNotTLS
	}
	return n, err
}
