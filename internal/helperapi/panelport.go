// SPDX-License-Identifier: AGPL-3.0-only

package helperapi

import (
	"regexp"
)

// The panel's port. An administrator may move the panel to another port.
// The move is made at once: the firewall lets the new port in (as far as
// panel access allows), the port guard follows, and cairn-web is restarted
// to listen on the new port only. The browser then has to confirm the move
// from the new address within PanelPortConfirmSeconds, which shows that the
// new port can be reached (a cloud provider's security group may block
// it); otherwise the panel goes back to the old port by itself. Until the
// move is confirmed or rolled back, the firewall, the port guard and the
// checks of other features treat both ports as the panel's.
const (
	ActionPanelPortStatus  = "panel.port.status"  // synchronous
	ActionPanelPortRandom  = "panel.port.random"  // synchronous: a free port to suggest
	ActionPanelPortSet     = "panel.port.set"     // synchronous: move the panel, waits for confirmation
	ActionPanelPortConfirm = "panel.port.confirm" // synchronous: keep the move (from the new address)
)

// Panel port error codes.
const (
	// CodePanelPortInvalid: the port cannot be the panel's ("reason":
	// privileged, current, web).
	CodePanelPortInvalid = "panel.port_invalid"
	// CodePanelPortInUse: something has the port already ("by": listener,
	// ssh, app, forward).
	CodePanelPortInUse     = "panel.port_in_use"
	CodePanelPortPending   = "panel.port_pending"
	CodePanelPortNoPending = "panel.port_no_pending"
	// CodePanelPortNoFree: no port is left to suggest ("min", "max").
	CodePanelPortNoFree = "panel.port_no_free"
	// CodePanelPortElsewhere: the confirmation did not come in on the new
	// port ("port").
	CodePanelPortElsewhere = "panel.port_elsewhere"
)

const (
	// PanelPortConfirmSeconds is how long a move waits for the browser to
	// confirm it from the new address.
	PanelPortConfirmSeconds = 120
	// PanelPortMin is the lowest port the panel may move to: cairn-web
	// runs without the privilege to listen below it.
	PanelPortMin = 1024
)

var (
	panelPortTxID  = regexp.MustCompile(`^p[0-9a-f]{15}$`)
	panelPortToken = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
)

// PanelPortRequest moves the panel to Port.
type PanelPortRequest struct {
	Port int `json:"port"`
}

// Validate implements the helper's request validation hook.
func (r PanelPortRequest) Validate() error {
	if r.Port < 1 || r.Port > 65535 {
		return invalid("port", "port")
	}
	if r.Port < PanelPortMin {
		return &Error{Code: CodePanelPortInvalid, Params: map[string]any{"port": r.Port, "reason": "privileged"}}
	}
	return nil
}

// PanelPortPending is a move of the panel waiting for its confirmation.
type PanelPortPending struct {
	ID      string `json:"id"`
	OldPort int    `json:"oldPort"`
	NewPort int    `json:"newPort"`
	// Expires is when the move is rolled back unless confirmed (Unix
	// seconds).
	Expires int64 `json:"expires"`
	// User asked for the move.
	User string `json:"user,omitempty"`
}

// PanelPortRollback records the last move that was rolled back.
type PanelPortRollback struct {
	ID      string `json:"id"`
	At      int64  `json:"at"`
	OldPort int    `json:"oldPort"`
	NewPort int    `json:"newPort"`
	User    string `json:"user,omitempty"`
}

// PanelPortStatus is where the panel listens and what happens to it.
type PanelPortStatus struct {
	// Port is the port cairn-web listens on (the new one while a move
	// waits for confirmation).
	Port         int                `json:"port"`
	Pending      *PanelPortPending  `json:"pending"`
	LastRollback *PanelPortRollback `json:"lastRollback"`
}

// PanelPortChange answers a move: the move, and the token that confirms it
// (told once; only its hash is kept).
type PanelPortChange struct {
	Pending PanelPortPending `json:"pending"`
	Token   string           `json:"token"`
}

// PanelPortConfirmRequest keeps a move.
type PanelPortConfirmRequest struct {
	ID    string `json:"id"`
	Token string `json:"token"`
}

// Validate implements the helper's request validation hook.
func (r PanelPortConfirmRequest) Validate() error {
	if !ValidPanelPortTxID(r.ID) {
		return invalid("id", "panel_port_id")
	}
	if !panelPortToken.MatchString(r.Token) {
		return invalid("token", "panel_port_token")
	}
	return nil
}

// PanelPortRandom is a port the panel could move to.
type PanelPortRandom struct {
	Port int `json:"port"`
}

// ValidPanelPortTxID reports whether s names a move of the panel.
func ValidPanelPortTxID(s string) bool { return panelPortTxID.MatchString(s) }
