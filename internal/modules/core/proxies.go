// SPDX-License-Identifier: AGPL-3.0-only

package core

import (
	"net/http"
	"slices"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/secset"
)

// Clients returns what finds the client of a request under the
// trusted-proxy settings: its Handler goes in front of every handler of
// cairn-web, the entry gate included, so that api.ClientIP is the client
// behind a trusted proxy everywhere.
func (s *Settings) Clients() *api.ClientResolver { return &s.clients }

// followProxies puts the trusted-proxy settings in force now and after
// every change of them (by the API or found by a read of the database).
// The networks are parsed once per change, not per request. The registry
// calls its change hooks one change at a time, after the new values are
// in its cache, and the values are read from the cache, so the last call
// leaves the last values in force.
func (s *Settings) followProxies() {
	s.applyProxies()
	s.security.OnChange(func(changes []secset.Change) {
		for _, c := range changes {
			if c.Key == secset.TrustedProxies || c.Key == secset.ClientIPHeader {
				s.applyProxies()
				return
			}
		}
	})
}

// applyProxies parses the current trusted-proxy settings into the
// resolver. It fails closed: no proxy is trusted (every request has the
// address it connects from) when a stored value of either setting was
// ignored by the last read (proxiesIgnored), since the header would then
// be the default while the list stays in force, and a proxy chosen for
// another header would pass X-Forwarded-For through from the client; or
// should a value not parse. Calls are serialized and read the state anew,
// so the last one leaves the last state in force.
func (s *Settings) applyProxies() {
	s.proxyMu.Lock()
	defer s.proxyMu.Unlock()
	s.mu.RLock()
	ignored := proxiesIgnored(s.securityIgnored)
	s.mu.RUnlock()
	var p *api.Proxies
	if !ignored {
		var err error
		if p, err = api.NewProxies(s.security.List(secset.TrustedProxies), s.security.String(secset.ClientIPHeader)); err != nil {
			p = nil
		}
	}
	s.clients.Set(p)
}

// proxiesIgnored reports whether a stored value of a trusted-proxy setting
// is among the ignored keys.
func proxiesIgnored(keys []string) bool {
	return slices.Contains(keys, secset.TrustedProxies) || slices.Contains(keys, secset.ClientIPHeader)
}

// securityStoredClean records that the table holds no ignored security
// rows any more (a change through the API removes them, see
// secset.Registry.Apply), and puts the trusted proxies back in force.
func (s *Settings) securityStoredClean() {
	s.mu.Lock()
	s.securityIgnored = nil
	s.mu.Unlock()
	s.applyProxies()
}

// securityClient is where the request asking for the security settings
// comes from, found under the settings as they are after the request (so
// that the answer to a change shows its effect): what the page shows to
// check the trusted-proxy settings.
func (m *Module) securityClient(r *http.Request) api.Client {
	return m.Settings.clients.Resolve(r)
}
