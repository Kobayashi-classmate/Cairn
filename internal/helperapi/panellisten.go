// SPDX-License-Identifier: AGPL-3.0-only

package helperapi

import (
	"net/netip"
	"regexp"
)

// Where the panel listens (its listen scope): on its listen address
// (PanelListenAll, as installed), or on this machine only
// (PanelListenLocal: 127.0.0.1 and ::1 on the panel's port), reached
// through an SSH tunnel. A switch from the panel goes the way a move of
// its port does (panelport.go): it is made at once, while the panel keeps
// listening where it did as well, and is rolled back after
// PanelPortConfirmSeconds unless a browser confirms it over the new way
// in: through the tunnel (a connection from this machine without
// forwarding headers) for local, from another host for all. Confirmed, the
// panel listens per the new scope alone. A switch and a move of the port
// never wait at the same time. The console switches at once, without the
// wait (ActionPanelListenApply: the way back).
const (
	ActionPanelListenStatus  = "panel.listen.status"  // synchronous
	ActionPanelListenSet     = "panel.listen.set"     // synchronous: switch, waits for confirmation
	ActionPanelListenConfirm = "panel.listen.confirm" // synchronous: keep the switch (over the new way in)
	ActionPanelListenApply   = "panel.listen.apply"   // synchronous: switch at once (the console)
)

// Listen scopes.
const (
	PanelListenAll   = "all"
	PanelListenLocal = "local"
)

// Listen scope error codes.
const (
	// CodePanelListenCurrent: the panel listens so already ("scope").
	CodePanelListenCurrent = "panel.listen_current"
	// CodePanelListenPending: a switch of the scope waits for its
	// confirmation ("id"); nothing else may change where the panel
	// listens until it is confirmed or rolled back.
	CodePanelListenPending   = "panel.listen_pending"
	CodePanelListenNoPending = "panel.listen_no_pending"
	// CodePanelListenNotTunnel: a switch to local was not confirmed
	// through the tunnel (the connection did not come from this machine,
	// or came through a proxy on it).
	CodePanelListenNotTunnel = "panel.listen_not_tunnel"
	// CodePanelListenNotOutside: a switch to all was not confirmed from
	// another host.
	CodePanelListenNotOutside = "panel.listen_not_outside"
	// CodePanelListenRestartFailed: cairn-web could not be restarted
	// ("detail"), so it does not listen as the configuration says yet
	// (without systemd it is never restarted by the helper). After a
	// confirmation the switch is kept and the restart is owed: the helper
	// tries it again when it starts, and the status says so.
	CodePanelListenRestartFailed = "panel.listen_restart_failed"
)

var panelListenTxID = regexp.MustCompile(`^l[0-9a-f]{15}$`)

// ValidPanelListenTxID reports whether s names a switch of the scope.
func ValidPanelListenTxID(s string) bool { return panelListenTxID.MatchString(s) }

// ValidPanelListenScope reports whether s is a listen scope.
func ValidPanelListenScope(s string) bool { return s == PanelListenAll || s == PanelListenLocal }

// PanelListenRequest switches the panel to Scope.
type PanelListenRequest struct {
	Scope string `json:"scope"`
}

// Validate implements the helper's request validation hook.
func (r PanelListenRequest) Validate() error {
	if !ValidPanelListenScope(r.Scope) {
		return invalid("scope", "enum")
	}
	return nil
}

// PanelListenConfirmRequest keeps a switch.
type PanelListenConfirmRequest struct {
	ID string `json:"id"`
	// Client is the address and port the confirming request's connection
	// came from (127.0.0.1:<port> for a tunnel): the helper finds the SSH
	// session that holds it, whose client goes on the guard's never-block
	// list for a switch to local. Empty: none is looked for.
	Client string `json:"client,omitempty"`
}

// Validate implements the helper's request validation hook.
func (r PanelListenConfirmRequest) Validate() error {
	if !ValidPanelListenTxID(r.ID) {
		return invalid("id", "panel_listen_id")
	}
	if r.Client != "" {
		if _, err := netip.ParseAddrPort(r.Client); err != nil {
			return invalid("client", "ip")
		}
	}
	return nil
}

// PanelListenPending is a switch waiting for its confirmation.
type PanelListenPending struct {
	ID   string `json:"id"`
	From string `json:"from"`
	To   string `json:"to"`
	// Expires is when the switch is rolled back unless confirmed (Unix
	// seconds).
	Expires int64  `json:"expires"`
	User    string `json:"user,omitempty"`
}

// PanelListenRollback records the last switch that was rolled back.
type PanelListenRollback struct {
	ID   string `json:"id"`
	At   int64  `json:"at"`
	From string `json:"from"`
	To   string `json:"to"`
	User string `json:"user,omitempty"`
}

// PanelListenStatus is where the panel listens and what happens to it.
type PanelListenStatus struct {
	// Scope is the scope in force (the one before a switch that waits).
	Scope string `json:"scope"`
	// Port is the panel's port.
	Port int `json:"port"`
	// Pending is a switch waiting for confirmation.
	Pending      *PanelListenPending  `json:"pending"`
	LastRollback *PanelListenRollback `json:"lastRollback"`
	// PortPending: a move of the panel's port waits for confirmation; no
	// switch can be made until it is done.
	PortPending bool `json:"portPending"`
	// SSHPorts are the ports the SSH server listens on, for the tunnel's
	// command.
	SSHPorts []int `json:"sshPorts"`
	// RestartOwed: a switch was made (confirmed, or from the console) but
	// cairn-web has not been seen listening per the new scope since: it
	// may still listen as before. The helper tries the restart again when
	// it starts.
	RestartOwed bool `json:"restartOwed"`
	// Tunnels are the client addresses of the SSH connections that carry
	// a tunnel to the panel now (only while the panel is reached that
	// way).
	Tunnels []string `json:"tunnels"`
	// NeverBlocked are the entries of intrusion prevention's never-block
	// list the helper added for a tunnel's client (GuardOriginTunnel).
	NeverBlocked []string `json:"neverBlocked"`
}

// PanelListenChange answers a switch made at once (the console).
type PanelListenChange struct {
	Scope string `json:"scope"`
	// From is the scope before.
	From string `json:"from"`
	// Cancelled is a switch that waited and was dropped by this one.
	Cancelled *PanelListenPending `json:"cancelled,omitempty"`
	// RestartFailed says why cairn-web was not restarted: the switch is
	// made, and applies from its next start.
	RestartFailed string `json:"restartFailed,omitempty"`
}
