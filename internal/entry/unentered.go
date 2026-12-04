// SPDX-License-Identifier: AGPL-3.0-only

package entry

import (
	"bufio"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"
)

// The styles of the answer to a request that did not come through the
// entry (the panel's setting security.unentered_response).
const (
	// StyleNginx answers as an nginx with no site configured does for a
	// page it does not have, with server_tokens off.
	StyleNginx = "nginx"
	// StylePlain is the shortest 404 there is, Go's own text: the answer
	// before the setting existed, for monitoring that relies on it.
	StylePlain = "plain"
	// StyleClose answers nothing: the connection (HTTP/1.x) or the stream
	// (HTTP/2) is dropped.
	StyleClose = "close"
)

// Styles lists the styles, the default first.
var Styles = []string{StyleNginx, StylePlain, StyleClose}

// NginxNotFound is the body of nginx's built-in 404 page with
// server_tokens off: ngx_http_error_404_page followed by
// ngx_http_error_tail in src/http/ngx_http_special_response.c (with
// server_tokens on, the footer names the version). Line ends are CRLF as
// there. Checked byte for byte, with the head of the answer, against
// nginx 1.30.5 (the official nginx:stable image) with no site of its own.
// nginx pads error pages with a comment for old MSIE user agents
// (msie_padding); that is left out.
const NginxNotFound = "<html>\r\n" +
	"<head><title>404 Not Found</title></head>\r\n" +
	"<body>\r\n" +
	"<center><h1>404 Not Found</h1></center>\r\n" +
	"<hr><center>nginx</center>\r\n" +
	"</body>\r\n" +
	"</html>\r\n"

// PlainNotFound is the body of StylePlain: Go's http.NotFound text.
const PlainNotFound = "404 page not found\n"

// No answer waits for a request's body: like nginx, the gate answers at
// once. After an HTTP/1.x nginx answer, what the client still sends (the
// body among it) is read and thrown away for at most lingerTime and
// lingerBytes before the connection is closed (lingering close): closing
// a connection with unread data resets it, and the client may lose the
// answer with it.
const (
	lingerTime  = 5 * time.Second
	lingerBytes = 64 << 10
	writeTime   = 10 * time.Second
)

// Unentered answers a request that did not come through the entry in the
// given style (an unknown one is StyleNginx). Every method and path gets
// the same answer; HEAD gets the head of it. The answer carries no header
// of the panel's: w must have none set yet.
func Unentered(w http.ResponseWriter, r *http.Request, style string) {
	switch style {
	case StylePlain:
		plain(w, r)
	case StyleClose:
		drop(w, r)
	default:
		nginx(w, r)
	}
}

// plain is the 404 the gate answered with before the styles existed.
func plain(w http.ResponseWriter, r *http.Request) {
	skipBody(w, r)
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, PlainNotFound)
}

// hijack takes over an HTTP/1.x connection; ok is false for HTTP/2 and
// whenever the connection cannot be taken over.
func hijack(w http.ResponseWriter, r *http.Request) (net.Conn, *bufio.ReadWriter, bool) {
	if r.ProtoMajor != 1 {
		return nil, nil, false
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		return nil, nil, false
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return nil, nil, false
	}
	return conn, rw, true
}

// drop answers nothing. An HTTP/1.x connection is closed below TLS, so
// that not even a close_notify alert is sent; an HTTP/2 stream is reset
// (net/http does that for http.ErrAbortHandler and logs nothing).
func drop(w http.ResponseWriter, r *http.Request) {
	conn, _, ok := hijack(w, r)
	if !ok {
		panic(http.ErrAbortHandler)
	}
	if tc, isTLS := conn.(*tls.Conn); isTLS {
		_ = tc.NetConn().Close()
		return
	}
	_ = conn.Close()
}

// nginx answers as nginx does. net/http writes its headers in an order of
// its own and in its own case, so an HTTP/1.x answer is written on the
// connection itself, byte for byte as nginx writes it, and the connection
// closed after it ("Connection: close", as nginx says when it closes). An
// HTTP/2 answer goes through the writer: the same status, headers and
// body, the header names in lower case as HTTP/2 has them, without
// Connection, which HTTP/2 forbids.
func nginx(w http.ResponseWriter, r *http.Request) {
	head := r.Method == http.MethodHead
	date := time.Now().UTC().Format(http.TimeFormat)
	if conn, rw, ok := hijack(w, r); ok {
		answer := "HTTP/1.1 404 Not Found\r\n" +
			"Server: nginx\r\n" +
			"Date: " + date + "\r\n" +
			"Content-Type: text/html\r\n" +
			"Content-Length: " + strconv.Itoa(len(NginxNotFound)) + "\r\n" +
			"Connection: close\r\n" +
			"\r\n"
		if !head {
			answer += NginxNotFound
		}
		_ = conn.SetWriteDeadline(time.Now().Add(writeTime))
		if _, err := io.WriteString(conn, answer); err != nil {
			_ = conn.Close()
			return
		}
		lingerClose(conn, rw.Reader)
		return
	}
	// The body is never read here: an HTTP/2 stream with one still coming
	// is reset once the answer is done.
	skipBody(w, r)
	h := w.Header()
	h.Set("Server", "nginx")
	h.Set("Date", date)
	h.Set("Content-Type", "text/html")
	h.Set("Content-Length", strconv.Itoa(len(NginxNotFound)))
	w.WriteHeader(http.StatusNotFound)
	if !head {
		_, _ = io.WriteString(w, NginxNotFound)
	}
}

// skipBody keeps net/http from waiting for an HTTP/1.x request's body
// when the answer goes through the writer: before it writes the answer,
// net/http reads what the handler left of the body (up to 256 KiB, so
// that the connection can be used again), and a body that was declared
// but never comes would hold the answer back for good (the server has no
// read timeout). A read deadline in the past ends that read at once:
// net/http then closes the connection after the answer. Nothing reads
// the body, so net/http never sends "100 Continue" either.
func skipBody(w http.ResponseWriter, r *http.Request) {
	if r.ProtoMajor != 1 || r.ContentLength == 0 {
		return
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now())
}

// lingerClose ends a connection after its answer: the write side first
// (TLS's close_notify, as nginx sends it), then what the client still
// sends is read for a while, at most lingerBytes, before the close.
func lingerClose(conn net.Conn, r io.Reader) {
	if cw, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
	_ = conn.SetReadDeadline(time.Now().Add(lingerTime))
	// The client reads the answer and closes (Connection: close), which
	// ends this read.
	_, _ = io.Copy(io.Discard, io.LimitReader(r, lingerBytes))
	_ = conn.Close()
}
