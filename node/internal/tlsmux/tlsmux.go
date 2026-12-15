// Package tlsmux serves plain HTTP and HTTPS on the same port: it looks at
// the first byte of each connection (a TLS handshake starts with 0x16) and
// wraps it in TLS when a certificate is available. Nodes keep talking plain
// HTTP to each other on their usual port; phones get https on the same port.
package tlsmux

import (
	"crypto/tls"
	"net"
	"sync"
	"time"
)

// Listener wraps inner. cfg returns the TLS config, or nil while there is no
// certificate (then TLS connections are closed).
func Listener(inner net.Listener, cfg func() *tls.Config) net.Listener {
	return &listener{Listener: inner, cfg: cfg}
}

type listener struct {
	net.Listener
	cfg func() *tls.Config
}

func (l *listener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &conn{Conn: c, cfg: l.cfg}, nil
}

// conn decides on its first read or write whether it is TLS.
type conn struct {
	net.Conn
	cfg  func() *tls.Config
	once sync.Once
	real net.Conn
	err  error
	TLS  bool
}

type peeked struct {
	net.Conn
	first []byte
}

func (p *peeked) Read(b []byte) (int, error) {
	if len(p.first) > 0 {
		n := copy(b, p.first)
		p.first = p.first[n:]
		return n, nil
	}
	return p.Conn.Read(b)
}

func (c *conn) init() {
	c.once.Do(func() {
		buf := make([]byte, 1)
		n, err := c.Conn.Read(buf) // under the HTTP server's header deadline
		if err != nil || n == 0 {
			c.err = err
			c.real = c.Conn
			return
		}
		p := &peeked{Conn: c.Conn, first: buf[:n]}
		if buf[0] == 0x16 {
			cfg := c.cfg()
			if cfg == nil {
				c.Conn.Close()
				c.real, c.err = c.Conn, net.ErrClosed
				return
			}
			c.real, c.TLS = tls.Server(p, cfg), true
			return
		}
		c.real = p
	})
}

func (c *conn) Read(b []byte) (int, error) {
	c.init()
	if c.err != nil {
		return 0, c.err
	}
	return c.real.Read(b)
}

func (c *conn) Write(b []byte) (int, error) {
	c.init()
	if c.err != nil {
		return 0, c.err
	}
	return c.real.Write(b)
}

func (c *conn) Close() error {
	if c.real != nil && c.real != c.Conn {
		_ = c.real.Close()
	}
	return c.Conn.Close()
}

func (c *conn) SetDeadline(t time.Time) error      { return c.Conn.SetDeadline(t) }
func (c *conn) SetReadDeadline(t time.Time) error  { return c.Conn.SetReadDeadline(t) }
func (c *conn) SetWriteDeadline(t time.Time) error { return c.Conn.SetWriteDeadline(t) }
