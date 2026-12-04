// SPDX-License-Identifier: AGPL-3.0-only

package core

import (
	"net/http"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/authz"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/module"
)

// overviewTimeout bounds the overview: modules that ask the root helper
// and do not answer in time are listed as unavailable.
const overviewTimeout = 8 * time.Second

func (m *Module) overview(w http.ResponseWriter, r *http.Request) error {
	p, _ := api.PrincipalFrom(r.Context())
	ov, errs := m.Modules.Summarize(r, p.Can, overviewTimeout)
	for id, err := range errs {
		m.Log.Warn("overview: module unavailable", "module", id, "err", err)
	}
	return api.WriteJSON(w, http.StatusOK, ov)
}

// Summarize implements module.Summarizer: whether the caller's own account
// has two-step sign-in; for those who may read the system's state, whether
// the port guard keeps other code off the panel's port; for those who may
// read the settings, the security check-up's summary; and for those who
// may change the settings, a notice while the panel has no entry path.
func (m *Module) Summarize(r *http.Request, can func(authz.Permission) bool) (module.Summary, error) {
	p, _ := api.PrincipalFrom(r.Context())
	c := module.Check{Code: "auth.totp_on", Status: module.StatusOK}
	if !p.TOTPEnabled {
		c = module.Check{Code: "auth.totp_off", Status: module.StatusWarn, Route: "settings"}
	}
	sum := module.Summary{Checks: []module.Check{c}}
	if can(authz.SystemRead) {
		if g, ok := m.panelGuardCheck(r); ok {
			sum.Checks = append(sum.Checks, g)
		}
		// A switch of where the panel listens whose restart did not
		// happen: the panel may listen wider than its settings say.
		if m.PanelListenRestartNeeded(r.Context()) {
			sum.Checks = append(sum.Checks, module.Check{Code: "panel.listen_restart", Status: module.StatusWarn})
		}
	}
	// The security check-up in one line: how many of its findings need
	// attention, linking to it.
	if can(authz.SettingsRead) {
		sum.Checks = append(sum.Checks, m.checkupCheck(r, can))
	}
	if can(authz.SettingsManage) {
		if n, ok := m.entryNotice(); ok {
			sum.Notices = append(sum.Notices, n)
		}
	}
	return sum, nil
}

// panelGuardCheck words whether the port guard keeps other code off the
// panel's port, where a site's code could pose as the panel while cairn-web
// restarts. Nothing when the helper cannot tell (no systemd, the port
// unknown, the helper not answering): the sign-in check still shows.
func (m *Module) panelGuardCheck(r *http.Request) (module.Check, bool) {
	if m.Helper == nil {
		return module.Check{}, false
	}
	p, _ := api.PrincipalFrom(r.Context())
	caller := helperapi.Caller{UserID: p.UserID, Username: p.Username, Remote: api.ClientIP(r), Source: "web"}
	var st helperapi.PanelGuardStatus
	if err := m.Helper.Call(r.Context(), helperapi.ActionPanelGuardStatus, caller, nil, &st); err != nil || st.Port == 0 {
		return module.Check{}, false
	}
	c := module.Check{Code: "panel.guard_off", Status: module.StatusWarn, Params: map[string]any{"port": st.Port}}
	switch {
	case st.Guarded:
		c.Code, c.Status = "panel.guard_on", module.StatusOK
	case st.Reason == helperapi.AppGuardNoNft:
		c.Code = "panel.guard_nft_missing"
	case st.Reason == helperapi.AppGuardRestart:
		c.Code = "panel.guard_restart"
	}
	return c, true
}
