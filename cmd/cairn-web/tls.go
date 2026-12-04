// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"crypto/tls"

	"github.com/Kobayashi-classmate/Cairn/internal/tlsutil"
)

// panelTLS is the server's TLS configuration: the certificate from
// getCert, and the lowest version the security setting gives at each
// handshake (minVersion). NextProtos are those ServeTLS would add (HTTP/2
// first), so that the configurations given out per handshake offer them
// too.
func panelTLS(getCert func(*tls.ClientHelloInfo) (*tls.Certificate, error), minVersion func() string) *tls.Config {
	base := &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: getCert, NextProtos: []string{"h2", "http/1.1"}}
	return tlsutil.WithMinVersion(base, minVersion)
}
