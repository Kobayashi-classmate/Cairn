// SPDX-License-Identifier: AGPL-3.0-only

package core

import (
	"crypto/x509"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

func ptr[T any](v T) *T { return &v }

// Each item of the check-up, judged from what could be had; nil inputs are
// unknown, never an error.
func TestCheckupItems(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	day := 24 * time.Hour
	on := func(mode string) *helperapi.FirewallStatus {
		st := &helperapi.FirewallStatus{Enabled: true, Loaded: true}
		st.PanelAccess.Mode = mode
		return st
	}
	for _, tc := range []struct {
		name string
		f    func(checkupInputs) checkupFinding
		in   checkupInputs
		want string
	}{
		{"exposure unknown", panelExposure, checkupInputs{}, checkupUnknown},
		{"exposure firewall off", panelExposure, checkupInputs{firewall: &helperapi.FirewallStatus{}}, "warn"},
		{"exposure open to all", panelExposure, checkupInputs{firewall: on(helperapi.SSHAccessOpen)}, "warn"},
		{"exposure not loaded", panelExposure, checkupInputs{firewall: &helperapi.FirewallStatus{Enabled: true,
			PanelAccess: helperapi.FirewallPanelAccess{Mode: helperapi.SSHAccessSources}}}, "warn"},
		{"exposure limited", panelExposure, checkupInputs{firewall: on(helperapi.SSHAccessSources)}, "ok"},
		{"exposure closed", panelExposure, checkupInputs{firewall: on(helperapi.SSHAccessClosed)}, "ok"},
		{"exposure local only", panelExposure, checkupInputs{localOnly: true}, "ok"},
		{"exposure restart owed", panelExposure, checkupInputs{listenRestart: true, localOnly: true, firewall: on(helperapi.SSHAccessClosed)}, "bad"},

		{"admins unknown", adminsWithout2FA, checkupInputs{}, checkupUnknown},
		{"admins all enrolled", adminsWithout2FA, checkupInputs{admins: &adminCount{}}, "ok"},
		{"admins without", adminsWithout2FA, checkupInputs{admins: &adminCount{without: 2}}, "warn"},
		{"admins blocked", adminsWithout2FA, checkupInputs{admins: &adminCount{without: 2, blocked: 1}}, "bad"},

		{"entry unknown", entryPath, checkupInputs{}, checkupUnknown},
		{"entry off", entryPath, checkupInputs{entry: ptr(false)}, "warn"},
		{"entry on", entryPath, checkupInputs{entry: ptr(true)}, "ok"},

		{"cert unknown", panelCertificate, checkupInputs{}, checkupUnknown},
		{"cert deployed", panelCertificate, checkupInputs{now: now, cert: &x509.Certificate{NotAfter: now.Add(60 * day)}}, "ok"},
		{"cert self-signed", panelCertificate, checkupInputs{now: now, cert: &x509.Certificate{NotAfter: now.Add(3650 * day)}, selfSigned: true}, "warn"},
		{"cert soon", panelCertificate, checkupInputs{now: now, cert: &x509.Certificate{NotAfter: now.Add(13 * day)}}, "bad"},
		{"cert self-signed soon", panelCertificate, checkupInputs{now: now, cert: &x509.Certificate{NotAfter: now.Add(day)}, selfSigned: true}, "bad"},
		{"cert expired", panelCertificate, checkupInputs{now: now, cert: &x509.Certificate{NotAfter: now.Add(-day)}}, "bad"},
		{"cert 14 days", panelCertificate, checkupInputs{now: now, cert: &x509.Certificate{NotAfter: now.Add(14 * day)}}, "ok"},

		{"tokens unknown", tokensFinding, checkupInputs{}, checkupUnknown},
		{"tokens fine", tokensFinding, checkupInputs{tokens: &tokenCount{}}, "ok"},
		{"tokens never", tokensFinding, checkupInputs{tokens: &tokenCount{never: 1}}, "warn"},
		{"tokens unused", tokensFinding, checkupInputs{tokens: &tokenCount{unused: 3}}, "warn"},

		{"guard unknown", guardFinding, checkupInputs{}, checkupUnknown},
		{"guard off", guardFinding, checkupInputs{guard: &helperapi.GuardStatus{}}, "warn"},
		{"guard stopped", guardFinding, checkupInputs{guard: &helperapi.GuardStatus{GuardSettings: helperapi.GuardSettings{Enabled: true}}}, "bad"},
		{"guard running", guardFinding, checkupInputs{guard: &helperapi.GuardStatus{GuardSettings: helperapi.GuardSettings{Enabled: true}, Running: true}}, "ok"},

		{"ssh unknown", sshFinding, checkupInputs{}, checkupUnknown},
		{"ssh none", sshFinding, checkupInputs{ssh: &helperapi.SSHStatus{}}, "ok"},
		{"ssh keys only", sshFinding, checkupInputs{ssh: &helperapi.SSHStatus{Installed: true, PermitRootLogin: helperapi.RootLoginYes}}, "ok"},
		{"ssh passwords", sshFinding, checkupInputs{ssh: &helperapi.SSHStatus{Installed: true, PasswordAuthentication: true}}, "warn"},
		{"ssh password match", sshFinding, checkupInputs{ssh: &helperapi.SSHStatus{Installed: true, PasswordMatches: []helperapi.SSHPasswordMatch{{}}}}, "warn"},

		{"proxy never", proxyFinding, checkupInputs{now: now}, "ok"},
		{"proxy recent", proxyFinding, checkupInputs{now: now, forwardSeen: now.Add(-time.Hour)}, "warn"},
		{"proxy long ago", proxyFinding, checkupInputs{now: now, forwardSeen: now.Add(-25 * time.Hour)}, "ok"},

		{"basic unknown", basicAuthFinding, checkupInputs{}, checkupUnknown},
		{"basic off", basicAuthFinding, checkupInputs{basicAuth: ptr(false)}, "ok"},
		{"basic on", basicAuthFinding, checkupInputs{basicAuth: ptr(true)}, "ok"},

		{"step-up off", stepUpFinding, checkupInputs{}, "warn"},
		{"step-up on", stepUpFinding, checkupInputs{stepUp: true}, "ok"},
	} {
		if got := tc.f(tc.in); got.Status != tc.want {
			t.Errorf("%s: %s %v, want %s", tc.name, got.Status, got.Params, tc.want)
		}
	}
	// Tokens are managed by their owners: the finding names the accounts
	// and links to the tokens page only when the caller's own are among
	// them.
	others := tokensFinding(checkupInputs{tokens: &tokenCount{never: 2, accounts: 1, names: []string{"ops"}}})
	if others.Action != nil || others.Params["accounts"] != 1 {
		t.Errorf("others' tokens: %+v", others)
	}
	own := tokensFinding(checkupInputs{tokens: &tokenCount{never: 2, accounts: 1, own: 2, names: []string{"admin"}}})
	if own.Action == nil || own.Action.To != "settings-tokens" {
		t.Errorf("own tokens: %+v", own)
	}
	// Root with a password is said when passwords are taken.
	f := sshFinding(checkupInputs{ssh: &helperapi.SSHStatus{Installed: true, PasswordAuthentication: true, PermitRootLogin: helperapi.RootLoginYes}})
	if f.Params["rootPassword"] != true || f.Params["password"] != true {
		t.Errorf("root with a password: %v", f.Params)
	}
	// Every item, in its order, has an id; unknown ones too.
	ids := []string{"panel_exposure", "admins_without_2fa", "entry_path", "panel_certificate", "tokens", "guard", "ssh", "proxy", "basic_auth", "step_up"}
	got := checkup(checkupInputs{now: now})
	if len(got) != len(ids) {
		t.Fatalf("%d findings", len(got))
	}
	for i, f := range got {
		if f.ID != ids[i] {
			t.Errorf("finding %d: %s, want %s", i, f.ID, ids[i])
		}
	}
}
