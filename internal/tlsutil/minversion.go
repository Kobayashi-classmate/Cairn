// SPDX-License-Identifier: AGPL-3.0-only

package tlsutil

import "crypto/tls"

// The lowest TLS versions the panel may be set to accept
// (security.tls_min_version).
const (
	MinVersion12 = "1.2"
	MinVersion13 = "1.3"
)

// VersionName is a TLS version as the settings write it ("1.2", "1.3"),
// "" for any other.
func VersionName(v uint16) string {
	switch v {
	case tls.VersionTLS12:
		return MinVersion12
	case tls.VersionTLS13:
		return MinVersion13
	}
	return ""
}

// WithMinVersion returns base for a server whose lowest TLS version
// follows min ("1.3", or anything else for 1.2), read anew for every
// handshake: a change applies to the next connection, without a restart,
// while connections already made go on as they are.
//
// Each handshake is given one of two configurations made here once (no
// allocation per handshake), copies of base with nothing changed but the
// minimum. They carry no session ticket keys of their own, so crypto/tls
// keeps using the keys of the configuration the server runs with: a
// session resumes across a change of the minimum as before. A resumption
// never gets below it: the version is agreed on before a ticket is
// looked at, and a ticket of another version is not taken.
//
// base must already have the NextProtos the server needs (net/http's
// ServeTLS adds h2 and http/1.1 to its own copy only, which the
// configurations given out here would not have).
func WithMinVersion(base *tls.Config, min func() string) *tls.Config {
	derive := func(v uint16) *tls.Config {
		c := base.Clone()
		c.MinVersion = v
		c.GetConfigForClient = nil
		return c
	}
	v12, v13 := derive(tls.VersionTLS12), derive(tls.VersionTLS13)
	out := base.Clone()
	out.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) {
		if min() == MinVersion13 {
			return v13, nil
		}
		return v12, nil
	}
	return out
}
