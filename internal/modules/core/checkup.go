// SPDX-License-Identifier: AGPL-3.0-only

package core

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"sync"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/authz"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/module"
	"github.com/Kobayashi-classmate/Cairn/internal/secset"
)

// The outward security check-up (P2 plan 4.6): what the panel shows the
// world, item by item, with where each is dealt with. It changes nothing.
// An item whose information cannot be had (the caller may not read it, its
// module is off, the helper does not answer) is "unknown", never an error
// of the whole list.

// Statuses of a finding: module.StatusOK, StatusWarn, StatusBad, and
// checkupUnknown.
const checkupUnknown = "unknown"

// Permissions of other modules the check-up reads with (the modules
// define them; core does not import them).
const (
	permFirewallRead authz.Permission = "firewall.read"
	permSSHRead      authz.Permission = "ssh.read"
)

// checkupTokenUnused is how long a token unused counts as forgotten.
const checkupTokenUnused = 90 * 24 * time.Hour

// checkupCertSoon is how close to its end a certificate is bad.
const checkupCertSoon = 14 * 24 * time.Hour

// checkupForwardRecent is how recent a request through a proxy that is
// not trusted counts.
const checkupForwardRecent = 24 * time.Hour

// checkupHelperTimeout bounds each question to the helper.
const checkupHelperTimeout = 5 * time.Second

// checkupCacheFor is how long the check-up reuses an answer of the helper
// (the firewall's, intrusion prevention's, SSH's status): the overview
// runs the check-up on every load, and the firewall and guard modules ask
// the helper for their own checks too. A failed question is not kept.
// "Check again" on the page (?fresh=1) and every change of the security
// settings ask anew.
const checkupCacheFor = 30 * time.Second

// checkupCache keeps the helper's answers for checkupCacheFor, by action.
// Only the facts are kept: what a caller may see of them is decided per
// request.
type checkupCache struct {
	mu      sync.Mutex
	answers map[string]cachedAnswer
	hooked  sync.Once
}

type cachedAnswer struct {
	at    time.Time
	value any
}

func (c *checkupCache) get(action string, now time.Time) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a, ok := c.answers[action]
	if !ok || now.Sub(a.at) >= checkupCacheFor || now.Before(a.at) {
		return nil, false
	}
	return a.value, true
}

func (c *checkupCache) put(action string, now time.Time, v any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.answers == nil {
		c.answers = map[string]cachedAnswer{}
	}
	c.answers[action] = cachedAnswer{at: now, value: v}
}

func (c *checkupCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.answers = nil
}

// askCached asks the helper for action's answer, or takes it from the
// cache unless fresh; nil when the helper cannot answer.
func askCached[T any](m *Module, ctx context.Context, caller helperapi.Caller, action string, req any, fresh bool) *T {
	now := time.Now()
	if !fresh {
		if v, ok := m.checkup.get(action, now); ok {
			if t, ok := v.(T); ok {
				return &t
			}
		}
	}
	if m.Helper == nil {
		return nil
	}
	c, cancel := context.WithTimeout(ctx, checkupHelperTimeout)
	defer cancel()
	var t T
	if err := m.Helper.Call(c, action, caller, req, &t); err != nil {
		return nil
	}
	m.checkup.put(action, now, t)
	return &t
}

// followCheckupCache drops the cached answers whenever a security setting
// changes, so that the check-up after a change is a fresh one.
func (m *Module) followCheckupCache() {
	m.checkup.hooked.Do(func() {
		m.Settings.security.OnChange(func([]secset.Change) { m.checkup.clear() })
	})
}

// CertSource is what the check-up reads of the panel's TLS certificate
// (tlsutil.Holder).
type CertSource interface {
	ServesSelfSigned() bool
	GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error)
}

// checkupAction is where a finding is dealt with: a route of the page.
type checkupAction struct {
	Kind string `json:"kind"` // "route"
	To   string `json:"to"`   // the page's route name
}

// checkupFinding is one item of the check-up.
type checkupFinding struct {
	ID     string         `json:"id"`
	Status string         `json:"status"` // ok, warn, bad or unknown
	Params map[string]any `json:"params,omitempty"`
	// Action is where it is dealt with; null when there is nothing to do
	// or no place to do it.
	Action *checkupAction `json:"action"`
}

type checkupResponse struct {
	Findings []checkupFinding `json:"findings"`
}

func routeTo(name string) *checkupAction { return &checkupAction{Kind: "route", To: name} }

func unknown(id string) checkupFinding { return checkupFinding{ID: id, Status: checkupUnknown} }

// checkupInputs is what the items are judged from; a nil pointer or a
// non-nil error is information that could not be had.
type checkupInputs struct {
	now time.Time

	firewall  *helperapi.FirewallStatus
	guard     *helperapi.GuardStatus
	ssh       *helperapi.SSHStatus
	localOnly bool
	// listenRestart: cairn-web does not listen as the listen scope in
	// force says (a switch whose restart did not happen).
	listenRestart bool
	admins        *adminCount
	tokens        *tokenCount
	entry         *bool // the entry path is set
	basicAuth     *bool
	cert          *x509.Certificate
	selfSigned    bool
	forwardSeen   time.Time
	stepUp        bool
}

type adminCount struct{ without, blocked int }

// tokenCount: tokens in force that never expire, or went unused for
// checkupTokenUnused; the accounts they belong to (names, at most
// checkupMaxNames of them, in order); own: how many of them are the
// caller's.
type tokenCount struct {
	never, unused, accounts, own int
	names                        []string
}

// checkupMaxNames bounds the account names a finding lists.
const checkupMaxNames = 10

// checkup judges every item, in the order the page shows them.
func checkup(in checkupInputs) []checkupFinding {
	return []checkupFinding{
		panelExposure(in), adminsWithout2FA(in), entryPath(in), panelCertificate(in),
		tokensFinding(in), guardFinding(in), sshFinding(in), proxyFinding(in), basicAuthFinding(in), stepUpFinding(in),
	}
}

// panelExposure: the panel's port open to every address (the firewall off,
// or on without limiting panel access) is a warning.
func panelExposure(in checkupInputs) checkupFinding {
	const id = "panel_exposure"
	// The panel may listen wider than its settings say: whatever else,
	// that is to fix first, on Settings > Panel.
	if in.listenRestart {
		return checkupFinding{ID: id, Status: module.StatusBad, Params: map[string]any{"restart": true}, Action: routeTo("settings-panel")}
	}
	// Listening on this machine only (PanelListensLocalOnly, from this
	// process's own listeners), the port is closed to everyone else
	// whatever the firewall says.
	if in.localOnly {
		return checkupFinding{ID: id, Status: module.StatusOK, Params: map[string]any{"mode": "local"}}
	}
	st := in.firewall
	if st == nil {
		return unknown(id)
	}
	on := st.Enabled && st.Loaded
	if on && (st.PanelAccess.Mode == helperapi.SSHAccessSources || st.PanelAccess.Mode == helperapi.SSHAccessClosed) {
		return checkupFinding{ID: id, Status: module.StatusOK, Params: map[string]any{"mode": st.PanelAccess.Mode}, Action: routeTo("firewall")}
	}
	return checkupFinding{ID: id, Status: module.StatusWarn, Params: map[string]any{"firewall": on}, Action: routeTo("firewall")}
}

// adminsWithout2FA: enabled administrators without a second factor are a
// warning; bad once the requirement covers them and the grace period of
// one of them is over.
func adminsWithout2FA(in checkupInputs) checkupFinding {
	const id = "admins_without_2fa"
	a := in.admins
	if a == nil {
		return unknown(id)
	}
	f := checkupFinding{ID: id, Status: module.StatusOK, Params: map[string]any{"count": a.without}, Action: routeTo("users")}
	switch {
	case a.blocked > 0:
		f.Status, f.Params["blocked"] = module.StatusBad, a.blocked
	case a.without > 0:
		f.Status = module.StatusWarn
	}
	return f
}

// entryPath: no secret entry path is a warning. The path is a secret: it
// is never in the finding.
func entryPath(in checkupInputs) checkupFinding {
	const id = "entry_path"
	if in.entry == nil {
		return unknown(id)
	}
	if *in.entry {
		return checkupFinding{ID: id, Status: module.StatusOK, Action: routeTo("settings-panel")}
	}
	return checkupFinding{ID: id, Status: module.StatusWarn, Action: routeTo("settings-panel")}
}

// panelCertificate: expired or ending within checkupCertSoon is bad; the
// panel's self-signed certificate is a warning.
func panelCertificate(in checkupInputs) checkupFinding {
	const id = "panel_certificate"
	c := in.cert
	if c == nil {
		return unknown(id)
	}
	left := c.NotAfter.Sub(in.now)
	days := int(left.Hours() / 24)
	f := checkupFinding{ID: id, Status: module.StatusOK, Params: map[string]any{"days": max(days, 0), "selfSigned": in.selfSigned},
		Action: routeTo("settings-panel")}
	switch {
	case left <= 0:
		f.Status, f.Params["expired"] = module.StatusBad, true
	case left < checkupCertSoon:
		f.Status = module.StatusBad
	case in.selfSigned:
		f.Status = module.StatusWarn
	}
	return f
}

// tokensFinding: API tokens that never expire, and tokens unused for
// checkupTokenUnused, are a warning (counts over every account).
func tokensFinding(in checkupInputs) checkupFinding {
	const id = "tokens"
	t := in.tokens
	if t == nil {
		return unknown(id)
	}
	f := checkupFinding{ID: id, Status: module.StatusOK, Params: map[string]any{"never": t.never, "unused": t.unused, "days": int(checkupTokenUnused / day)}}
	if t.never > 0 || t.unused > 0 {
		// Tokens are managed by their owners only (there is no
		// administrators' view of them): the finding names the accounts,
		// and links to the tokens page only when the caller's own tokens
		// are among them.
		f.Status = module.StatusWarn
		f.Params["accounts"], f.Params["names"] = t.accounts, t.names
		if t.own > 0 {
			f.Action = routeTo("settings-tokens")
		}
	}
	return f
}

// guardFinding: intrusion prevention off is a warning; switched on but not
// running, bad.
func guardFinding(in checkupInputs) checkupFinding {
	const id = "guard"
	g := in.guard
	if g == nil {
		return unknown(id)
	}
	f := checkupFinding{ID: id, Status: module.StatusOK, Action: routeTo("firewall")}
	switch {
	case !g.Enabled:
		f.Status, f.Params = module.StatusWarn, map[string]any{"state": "off"}
	case !g.Running:
		f.Status, f.Params = module.StatusBad, map[string]any{"state": "stopped"}
	}
	return f
}

// sshFinding: SSH taking passwords, and root signing in with a password,
// are warnings. No SSH server is nothing to warn of.
func sshFinding(in checkupInputs) checkupFinding {
	const id = "ssh"
	st := in.ssh
	if st == nil {
		return unknown(id)
	}
	if !st.Installed {
		return checkupFinding{ID: id, Status: module.StatusOK, Params: map[string]any{"installed": false}}
	}
	password := st.PasswordAuthentication || len(st.PasswordMatches) > 0
	rootPassword := password && st.PermitRootLogin == helperapi.RootLoginYes
	f := checkupFinding{ID: id, Status: module.StatusOK, Params: map[string]any{"password": password, "rootPassword": rootPassword}, Action: routeTo("ssh")}
	if password {
		f.Status = module.StatusWarn
	}
	return f
}

// proxyFinding: a signed-in request came through a proxy that is not on
// the trusted list within checkupForwardRecent (since the panel started).
func proxyFinding(in checkupInputs) checkupFinding {
	const id = "proxy"
	f := checkupFinding{ID: id, Status: module.StatusOK, Action: routeTo("settings-security")}
	if !in.forwardSeen.IsZero() && in.now.Sub(in.forwardSeen) < checkupForwardRecent {
		f.Status, f.Params = module.StatusWarn, map[string]any{"seen": in.forwardSeen.Unix()}
	}
	return f
}

// basicAuthFinding tells whether Basic Auth guards the entry path; off is
// no warning (it is an extra layer).
func basicAuthFinding(in checkupInputs) checkupFinding {
	const id = "basic_auth"
	if in.basicAuth == nil {
		return unknown(id)
	}
	return checkupFinding{ID: id, Status: module.StatusOK, Params: map[string]any{"on": *in.basicAuth}, Action: routeTo("settings-panel")}
}

// stepUpFinding: re-authentication for sensitive operations switched off
// is a warning.
func stepUpFinding(in checkupInputs) checkupFinding {
	const id = "step_up"
	if in.stepUp {
		return checkupFinding{ID: id, Status: module.StatusOK, Action: routeTo("settings-security")}
	}
	return checkupFinding{ID: id, Status: module.StatusWarn, Action: routeTo("settings-security")}
}

// checkupInputsOf gathers what the items are judged from, as far as the
// caller may read it: the helper's answers for the firewall, intrusion
// prevention and SSH (at once, each bounded, from the cache unless fresh),
// the rest from the database and the panel's own state.
func (m *Module) checkupInputsOf(r *http.Request, can func(authz.Permission) bool, fresh bool) checkupInputs {
	ctx := r.Context()
	in := checkupInputs{now: time.Now(), localOnly: m.PanelListensLocalOnly(ctx), stepUp: m.Settings.StepUpRequired(),
		forwardSeen: m.Settings.clients.ForwardedSeen()}
	p, _ := api.PrincipalFrom(ctx)
	caller := helperapi.Caller{UserID: p.UserID, Username: p.Username, Remote: api.ClientIP(r), Source: "web"}
	enabled := func(id string) bool { return m.Modules == nil || m.Modules.Enabled(id) }
	var wg sync.WaitGroup
	if can(permFirewallRead) && enabled("firewall") {
		wg.Go(func() {
			in.firewall = askCached[helperapi.FirewallStatus](m, ctx, caller, helperapi.ActionFirewallStatus, nil, fresh)
		})
		wg.Go(func() {
			in.guard = askCached[helperapi.GuardStatus](m, ctx, caller, helperapi.ActionGuardStatus, helperapi.GuardStatusRequest{History: 1}, fresh)
		})
	}
	// Where the panel listens, as the helper's configuration says, against
	// this process's listeners (PanelListenRestartNeeded, through the
	// cache like the other answers of the helper).
	wg.Go(func() {
		if st := askCached[helperapi.PanelListenStatus](m, ctx, caller, helperapi.ActionPanelListenStatus, nil, fresh); st != nil {
			in.listenRestart = restartNeeded(*st, m.Listening())
		}
	})
	if can(permSSHRead) && enabled("ssh") {
		wg.Go(func() {
			in.ssh = askCached[helperapi.SSHStatus](m, ctx, caller, helperapi.ActionSSHStatus, nil, fresh)
		})
	}
	// What is about other accounts only for those who manage accounts (the
	// Users page); the entry path and Basic Auth only for those the
	// General settings page shows them to (settings.manage).
	if can(authz.UsersManage) {
		if a, err := m.countAdmins(ctx, in.now); err == nil {
			in.admins = a
		} else {
			m.Log.Warn("security check-up: counting administrators failed", "err", err)
		}
		if t, err := m.countTokens(ctx, in.now, p.UserID); err == nil {
			in.tokens = t
		} else {
			m.Log.Warn("security check-up: counting tokens failed", "err", err)
		}
	}
	if m.Entry != nil && can(authz.SettingsManage) {
		set, basic := m.Entry.Path() != "", m.Entry.BasicUser() != ""
		in.entry, in.basicAuth = &set, &basic
	}
	if m.TLS != nil {
		if c, err := m.TLS.GetCertificate(nil); err == nil && c != nil {
			if leaf := c.Leaf; leaf != nil {
				in.cert = leaf
			} else if len(c.Certificate) > 0 {
				in.cert, _ = x509.ParseCertificate(c.Certificate[0])
			}
			in.selfSigned = m.TLS.ServesSelfSigned()
		}
	}
	wg.Wait()
	return in
}

// countAdmins counts the enabled administrators without a second factor,
// and those of them the two-step requirement covers whose grace period is
// over.
func (m *Module) countAdmins(ctx context.Context, now time.Time) (*adminCount, error) {
	var a adminCount
	if err := m.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role = ? AND disabled = 0 AND totp_enabled = 0`,
		string(authz.Admin)).Scan(&a.without); err != nil {
		return nil, err
	}
	policy := m.Settings.SecondFactor()
	if a.without > 0 && policy.Covers(string(authz.Admin)) {
		// An administrator without a start yet gets one at the next
		// request: not blocked before.
		if err := m.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role = ? AND disabled = 0 AND totp_enabled = 0
			AND mfa_required_since > 0 AND mfa_required_since + ? <= ?`,
			string(authz.Admin), int64(policy.Grace/time.Second), now.Unix()).Scan(&a.blocked); err != nil {
			return nil, err
		}
	}
	return &a, nil
}

// countTokens counts the API tokens in force (not expired) that never
// expire, and those unused for checkupTokenUnused (since their last use,
// their creation, or being taken back into use).
func (m *Module) countTokens(ctx context.Context, now time.Time, caller int64) (*tokenCount, error) {
	rows, err := m.DB.QueryContext(ctx, `SELECT t.user_id, u.username,
		COALESCE(SUM(t.expires_at = 0), 0),
		COALESCE(SUM(MAX(t.last_used_at, t.created_at, t.reenabled_at) < ?), 0)
		FROM api_tokens t JOIN users u ON u.id = t.user_id
		WHERE t.expires_at = 0 OR t.expires_at > ?
		GROUP BY t.user_id, u.username ORDER BY u.username`,
		now.Add(-checkupTokenUnused).Unix(), now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	t := tokenCount{names: []string{}}
	for rows.Next() {
		var id int64
		var name string
		var never, unused int
		if err := rows.Scan(&id, &name, &never, &unused); err != nil {
			return nil, err
		}
		if never+unused == 0 {
			continue
		}
		t.never += never
		t.unused += unused
		t.accounts++
		if len(t.names) < checkupMaxNames {
			t.names = append(t.names, name)
		}
		if id == caller {
			t.own += never + unused
		}
	}
	return &t, rows.Err()
}

// getCheckup answers GET /security/checkup; ?fresh=1 asks the helper
// anew instead of taking its answers from the last 30 seconds.
func (m *Module) getCheckup(w http.ResponseWriter, r *http.Request) error {
	p, _ := api.PrincipalFrom(r.Context())
	fresh := r.URL.Query().Get("fresh") == "1"
	return api.WriteJSON(w, http.StatusOK, checkupResponse{Findings: checkup(m.checkupInputsOf(r, p.Can, fresh))})
}

// checkupCheck sums the check-up up for the overview: one check, a warning
// with the number of findings that need attention (bad when one of them
// is bad), linking to the check-up on settings › Security.
func (m *Module) checkupCheck(r *http.Request, can func(authz.Permission) bool) module.Check {
	warn, bad := 0, 0
	for _, f := range checkup(m.checkupInputsOf(r, can, false)) {
		switch f.Status {
		case module.StatusWarn:
			warn++
		case module.StatusBad:
			bad++
		}
	}
	c := module.Check{Code: "security.checkup_ok", Status: module.StatusOK, Route: "settings-security"}
	if warn+bad > 0 {
		c.Code, c.Status, c.Params = "security.checkup_attention", module.StatusWarn, map[string]any{"count": warn + bad}
		if bad > 0 {
			c.Status = module.StatusBad
		}
	}
	return c
}
