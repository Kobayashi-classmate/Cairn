// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"log/slog"
	"net"
	"net/http"

	"github.com/Kobayashi-classmate/Cairn/internal/config"
	"github.com/Kobayashi-classmate/Cairn/internal/tlsutil"
)

// listenPanel opens the listeners the configuration's scope asks for
// (config.Server.ListenAddresses): the listen address; 127.0.0.1 and ::1
// when the panel listens on this machine only; both while a switch of the
// scope waits. A required address that cannot be listened on fails the
// start (nothing stays open); another one is logged and left out (::1 on
// a host without IPv6, a loopback address a specific listen address
// already holds).
func listenPanel(s config.Server, log *slog.Logger) ([]net.Listener, error) {
	addrs := s.ListenAddresses()
	if len(addrs) == 0 {
		return nil, errors.New("server.listen has no port")
	}
	var out []net.Listener
	for _, a := range addrs {
		ln, err := net.Listen("tcp", a.Addr)
		if err != nil {
			if a.Required {
				for _, l := range out {
					_ = l.Close()
				}
				return nil, err
			}
			log.Warn("an address the panel would also listen on is not available; left out", "addr", a.Addr, "err", err)
			continue
		}
		out = append(out, ln)
	}
	return out, nil
}

// serveTLS serves srv over every listener, as ServeTLS does, each wrapped
// so that a connection that does not start with a TLS handshake (plain
// HTTP to this port) is closed without net/http's own 400. It returns
// the first error of any of them: http.ErrServerClosed once Shutdown
// began.
func serveTLS(srv *http.Server, listeners []net.Listener) error {
	errs := make(chan error, len(listeners))
	for _, ln := range listeners {
		go func() { errs <- srv.ServeTLS(tlsutil.HandshakeOnly(ln), "", "") }()
	}
	err := <-errs
	if !errors.Is(err, http.ErrServerClosed) {
		// One listener failed: the others stop with it, and systemd starts
		// the panel again.
		_ = srv.Close()
	}
	return err
}
