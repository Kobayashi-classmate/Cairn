// SPDX-License-Identifier: AGPL-3.0-only

package guard

import (
	"context"
	"slices"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// The panel's trusted proxies are never banned (plan P2 4.4): everyone
// behind a banned proxy would be cut off the panel. The helper keeps a copy
// for the guard's configuration; the panel sends the setting when it
// starts (the first check), when it changes (ProxiesChanged), when a
// status shows the helper's copy differs (a helper whose state was lost or
// restored), and at least every proxiesResend otherwise, so that the copy
// cannot stay stale.
const proxiesResend = 5 * time.Minute

// currentProxies is the setting now (none without Proxies).
func (m *Module) currentProxies() []string {
	if m.Proxies == nil {
		return nil
	}
	return m.Proxies()
}

// ProxiesChanged sends the trusted proxies at once: the setting changed.
// It does not wait for the helper.
func (m *Module) ProxiesChanged() {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), helperTimeout)
		defer cancel()
		m.proxyMu.Lock()
		m.proxyAt = time.Time{}
		m.proxyMu.Unlock()
		m.sendProxies(ctx, nil)
	}()
}

// sendProxies tells the helper the trusted proxies when helperHas (the
// helper's copy from a status; nil: not known) differs from them, when
// they changed since they were last sent, or when that was proxiesResend
// ago. A failure is logged and tried again with the next check.
func (m *Module) sendProxies(ctx context.Context, helperHas []string) {
	if m.Proxies == nil {
		return
	}
	want := m.currentProxies()
	if want == nil {
		want = []string{}
	}
	m.proxyMu.Lock()
	defer m.proxyMu.Unlock()
	now := m.now()
	differs := helperHas != nil && !slices.Equal(helperHas, want)
	if !differs && slices.Equal(m.proxySent, want) && m.proxySent != nil && now.Sub(m.proxyAt) < proxiesResend && !now.Before(m.proxyAt) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, helperTimeout)
	defer cancel()
	if err := m.Helper.Call(ctx, helperapi.ActionGuardProxies, systemCaller, helperapi.GuardProxiesRequest{Proxies: want}, nil); err != nil {
		m.Log.Warn("telling intrusion prevention the trusted proxies failed: it may ban them", "err", err)
		m.proxySent, m.proxyAt = nil, time.Time{}
		return
	}
	m.proxySent, m.proxyAt = slices.Clone(want), now
}
