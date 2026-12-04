// SPDX-License-Identifier: AGPL-3.0-only

// Package firewall serves the firewall page: Cairn's port rules, trusted
// and blocked addresses and ping, enforced by the root helper through the
// system's firewall. Every change is rolled back after 60 seconds unless
// the browser confirms it over a new connection, which proves the panel is
// still reachable under the new rules.
package firewall

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/audit"
	"github.com/Kobayashi-classmate/Cairn/internal/authz"
	"github.com/Kobayashi-classmate/Cairn/internal/events"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/jobs"
	"github.com/Kobayashi-classmate/Cairn/internal/module"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/modutil"
)

// Permissions of this module.
const (
	Read   authz.Permission = "firewall.read"
	Manage authz.Permission = "firewall.manage"
)

const checkEvery = time.Minute

// sshRetry is how long SSH ports that could not be let through wait before
// they are tried again.
const sshRetry = 15 * time.Minute

// systemCaller is the panel itself towards the helper.
var systemCaller = helperapi.Caller{Source: "system", Username: "cairn"}

// Module implements module.Module.
type Module struct {
	Jobs   *jobs.Manager
	Helper jobs.HelperClient
	DB     *sql.DB
	Events *events.Bus
	Log    *slog.Logger

	lastRollback int64
	// failedRollback is the change whose failed rollback was reported.
	failedRollback string
	// sshMu keeps one attempt at a time to let SSH ports through; sshFailed
	// names the ports of the last one, when it failed, and sshFailedAt when.
	sshMu       sync.Mutex
	sshFailed   string
	sshFailedAt time.Time
	// dockerMu keeps one sync of the Docker guard at a time; dockerFailedAt
	// is when the last one that had to bring it up to date failed.
	dockerMu       sync.Mutex
	dockerFailedAt time.Time
}

// ID implements module.Module.
func (m *Module) ID() string { return "firewall" }

// Info implements module.Describer.
func (m *Module) Info() module.Info {
	return module.Info{
		Optional: true,
		Permissions: []module.Permission{
			{Name: Read, Roles: []authz.Role{authz.Operator, authz.Auditor}},
			{Name: Manage},
		},
		Nav: []module.NavItem{
			{Key: "firewall", LabelKey: "common.nav.firewall", Icon: "shield-checkmark", Route: "firewall", Permission: Read, Group: module.GroupSecurity, Order: 24},
		},
	}
}

// View is the firewall page's data. ClientIP is the address the firewall
// sees the caller's request connect to the panel from: the peer of the
// connection, which behind a trusted proxy is the proxy (api.PeerIP), not
// the client the proxy names.
type View struct {
	helperapi.FirewallStatus
	ClientIP string `json:"clientIp"`
}

type addressRequest struct {
	Address string `json:"address"`
	Action  string `json:"action"`
	Note    string `json:"note,omitempty"`
}

type pingRequest struct {
	Block bool `json:"block"`
}

type confirmRequest struct {
	ID string `json:"id"`
}

// enableRequest is the optional body of switching the firewall on.
type enableRequest struct {
	// Web also opens 80 and 443 to everyone when there are no rules yet,
	// as the install-time setup does (the first-run wizard, when web
	// software is chosen or sites exist).
	Web bool `json:"web,omitempty"`
}

type jobResponse struct {
	Job jobs.Record `json:"job"`
}

// Routes implements module.Module.
func (m *Module) Routes(r *api.Router) {
	doc := func(s string) api.RouteOption { return api.Doc("firewall", s) }
	change := api.Returns(200, helperapi.FirewallChange{})
	job := api.Returns(202, jobResponse{})
	r.Handle("GET /api/v1/firewall", m.status, api.Require(Read), doc("The firewall: backend, rules, addresses, a pending change"), api.Returns(200, View{}))
	r.Handle("POST /api/v1/firewall/rules", m.addRule, api.Require(Manage), api.StepUp(), api.Body(helperapi.FirewallRule{}),
		doc("Add a port rule (confirm it within 60 s)"), change)
	r.Handle("PUT /api/v1/firewall/rules/{id}", m.updateRule, api.Require(Manage), api.StepUp(), api.Body(helperapi.FirewallRule{}),
		doc("Change a rule; another feature's rule only takes new sources (confirm within 60 s)"), change)
	r.Handle("DELETE /api/v1/firewall/rules/{id}", m.deleteRule, api.Require(Manage), api.StepUp(), doc("Delete a rule (confirm within 60 s)"), change)
	r.Handle("POST /api/v1/firewall/addresses", m.addAddress, api.Require(Manage), api.StepUp(), api.Body(addressRequest{}),
		doc("Trust or block an address (confirm within 60 s)"), change)
	r.Handle("DELETE /api/v1/firewall/addresses/{id}", m.deleteAddress, api.Require(Manage), api.StepUp(),
		doc("Remove an address entry (confirm within 60 s)"), change)
	r.Handle("POST /api/v1/firewall/forwards", m.addForward, api.Require(Manage), api.StepUp(), api.Body(helperapi.FirewallForward{}),
		doc("Forward a port to another port of this host or of another IPv4 host (confirm within 60 s)"), change)
	r.Handle("PUT /api/v1/firewall/forwards/{id}", m.updateForward, api.Require(Manage), api.StepUp(), api.Body(helperapi.FirewallForward{}),
		doc("Change a port forward (confirm within 60 s)"), change)
	r.Handle("DELETE /api/v1/firewall/forwards/{id}", m.deleteForward, api.Require(Manage), api.StepUp(),
		doc("Delete a port forward (confirm within 60 s)"), change)
	r.Handle("PUT /api/v1/firewall/ping", m.ping, api.Require(Manage), api.StepUp(), api.Body(pingRequest{}),
		doc("Block or allow ping (confirm within 60 s)"), change)
	r.Handle("PUT /api/v1/firewall/ssh-access", m.sshAccess, api.Require(Manage), api.StepUp(), api.Body(helperapi.FirewallSSHAccess{}),
		doc("Let every host, only some sources or no other host reach SSH; only while the firewall is on (confirm within 60 s)"), change)
	r.Handle("PUT /api/v1/firewall/panel-access", m.panelAccess, api.Require(Manage), api.StepUp(), api.Body(helperapi.FirewallPanelAccess{}),
		doc("Let every host, only some sources or no other host reach the panel; only while the firewall is on (confirm within 60 s)"), change)
	r.Handle("POST /api/v1/firewall/confirm", m.confirm, api.Require(Manage), api.Body(confirmRequest{}),
		doc("Keep a pending change; must arrive over a connection opened after the change"), api.Returns(200, struct{}{}))
	r.Handle("POST /api/v1/firewall/rollback", m.rollback, api.Require(Manage), api.Body(confirmRequest{}),
		doc("Undo a pending change now instead of waiting for its rollback"), api.Returns(200, struct{}{}))
	r.Handle("GET /api/v1/firewall/plan", m.plan, api.Require(Manage),
		doc("What switching the firewall on would do: the rules that let every host through and the listening ports it would close "+
			"(?web=true: with 80 and 443 opened when there are no rules yet, as enable with web does)"), api.Returns(200, helperapi.FirewallPlan{}))
	r.Handle("POST /api/v1/firewall/enable", m.enable, api.Require(Manage), api.StepUp(), api.Body(enableRequest{}),
		doc("Switch the firewall on, installing it when needed (starts a job; confirm within 60 s); "+
			"the body is optional, web opens 80 and 443 when there are no rules yet"), job)
	r.Handle("POST /api/v1/firewall/disable", m.disable, api.Require(Manage), api.StepUp(), api.NoBody(),
		doc("Switch the firewall off (starts a job)"), job)
	r.Handle("GET /api/v1/firewall/docker", m.dockerPorts, api.Require(Read),
		doc("The ports running containers publish, and whether the firewall lets other hosts reach them"),
		api.Returns(200, helperapi.FirewallDockerPorts{}))
	r.Handle("POST /api/v1/firewall/docker/open", m.dockerOpen, api.Require(Manage), api.StepUp(), api.Body(helperapi.FirewallDockerPortRequest{}),
		doc("Let every host reach a port a container publishes, with a rule of the container's or its project's (confirm within 60 s)"), change)
	r.Handle("POST /api/v1/firewall/docker/close", m.dockerClose, api.Require(Manage), api.StepUp(), api.Body(helperapi.FirewallDockerPortRequest{}),
		doc("Take the container's or its project's rule for a published port away (confirm within 60 s)"), change)
}

// callerOf is the caller of the firewall's actions, with both of its
// addresses behind a trusted proxy (the client and the proxy): the
// helper's lock-out checks keep each reachable where it connects.
func callerOf(r *http.Request) helperapi.Caller {
	who := modutil.ActorOf(r)
	remote, peer := modutil.Addresses(r)
	return helperapi.Caller{UserID: who.UserID, Username: who.Username, Remote: remote, Peer: peer, Source: who.Source}
}

func helperError(err error) error {
	he, ok := helperapi.AsError(err)
	if !ok {
		return err
	}
	switch he.Code {
	case helperapi.CodeFirewallNotFound:
		return api.NewError(http.StatusNotFound, he.Code, he.Params)
	case "validation.invalid", helperapi.CodeFirewallDenyNeedsSrc, helperapi.CodeFirewallOverlap, helperapi.CodeFirewallSelfBlock,
		helperapi.CodeFirewallPanelSelf, helperapi.CodeFirewallSSHTunnel, helperapi.CodeFirewallSSHLocalClosed:
		return api.NewError(http.StatusBadRequest, he.Code, he.Params)
	}
	return api.NewError(http.StatusConflict, he.Code, he.Params)
}

func (m *Module) helperStatus(ctx context.Context, c helperapi.Caller) (helperapi.FirewallStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var st helperapi.FirewallStatus
	err := m.Helper.Call(ctx, helperapi.ActionFirewallStatus, c, nil, &st)
	return st, err
}

func (m *Module) status(w http.ResponseWriter, r *http.Request) error {
	st, err := m.helperStatus(r.Context(), callerOf(r))
	if err != nil {
		return helperError(err)
	}
	return api.WriteJSON(w, http.StatusOK, View{FirewallStatus: st, ClientIP: api.PeerIP(r)})
}

// detach gives a request that changes the firewall a context of its own.
// The browser may go away while the helper works (a closed tab, a proxy's
// timeout); the change, its confirmation or its rollback is then finished
// and audited all the same, instead of ending wherever it happened to be.
func detach(r *http.Request, limit time.Duration) (*http.Request, context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), limit)
	return r.WithContext(ctx), ctx, cancel
}

// apply sends a change to the helper. The answer closes the connection:
// the browser must confirm over a new one.
func (m *Module) apply(w http.ResponseWriter, r *http.Request, action, auditAction string, req any, params map[string]any) error {
	r, ctx, cancel := detach(r, 10*time.Minute)
	defer cancel()
	var ch helperapi.FirewallChange
	if err := m.Helper.Call(ctx, action, callerOf(r), req, &ch); err != nil {
		modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), auditAction, modutil.ErrorCode(helperError(err)), params)
		return helperError(err)
	}
	if ch.Pending != nil {
		params["pending"] = ch.Pending.ID
		api.CloseConnection(w)
	}
	if ch.Rule != nil {
		params["rule"] = ch.Rule.ID
	}
	if ch.Address != nil {
		params["address"] = ch.Address.ID
	}
	if ch.Forward != nil {
		params["forward"] = ch.Forward.ID
	}
	modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), auditAction, "ok", params)
	return api.WriteJSON(w, http.StatusOK, ch)
}

func validation(err error) error {
	var he *helperapi.Error
	if errors.As(err, &he) {
		return api.NewError(http.StatusBadRequest, he.Code, he.Params)
	}
	return err
}

func ruleParams(q helperapi.FirewallRule) map[string]any {
	p := map[string]any{"action": q.Action, "protocol": q.Protocol, "ports": strings.Join(q.Ports, ",")}
	if len(q.Sources) > 0 {
		p["sources"] = strings.Join(q.Sources, ",")
	}
	return p
}

func (m *Module) addRule(w http.ResponseWriter, r *http.Request) error {
	var q helperapi.FirewallRule
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	q.ID, q.Owner = "", ""
	if err := q.Validate(); err != nil {
		return validation(err)
	}
	return m.apply(w, r, helperapi.ActionFirewallRuleSet, "firewall.rule_add", q, ruleParams(q))
}

func (m *Module) updateRule(w http.ResponseWriter, r *http.Request) error {
	var q helperapi.FirewallRule
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	q.ID, q.Owner = r.PathValue("id"), ""
	if !helperapi.ValidFirewallRuleID(q.ID) {
		return api.NewError(http.StatusNotFound, helperapi.CodeFirewallNotFound, map[string]any{"id": q.ID})
	}
	if err := q.Validate(); err != nil {
		return validation(err)
	}
	params := ruleParams(q)
	params["rule"] = q.ID
	return m.apply(w, r, helperapi.ActionFirewallRuleSet, "firewall.rule_update", q, params)
}

func (m *Module) deleteRule(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if !helperapi.ValidFirewallRuleID(id) {
		return api.NewError(http.StatusNotFound, helperapi.CodeFirewallNotFound, map[string]any{"id": id})
	}
	return m.apply(w, r, helperapi.ActionFirewallRuleDelete, "firewall.rule_delete", helperapi.FirewallRef{ID: id}, map[string]any{"rule": id})
}

func (m *Module) addAddress(w http.ResponseWriter, r *http.Request) error {
	var q addressRequest
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	a := helperapi.FirewallAddress{Address: strings.TrimSpace(q.Address), Action: q.Action, Note: q.Note}
	if err := a.Validate(); err != nil {
		return validation(err)
	}
	return m.apply(w, r, helperapi.ActionFirewallAddressSet, "firewall.address_add", a, map[string]any{"address": a.Address, "action": a.Action})
}

func (m *Module) deleteAddress(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if !helperapi.ValidFirewallAddressID(id) {
		return api.NewError(http.StatusNotFound, helperapi.CodeFirewallNotFound, map[string]any{"id": id})
	}
	return m.apply(w, r, helperapi.ActionFirewallAddressDelete, "firewall.address_delete", helperapi.FirewallRef{ID: id}, map[string]any{"address": id})
}

func forwardParams(q helperapi.FirewallForward) map[string]any {
	p := map[string]any{"protocol": q.Protocol, "port": q.Port, "toPort": q.ToPort}
	if q.ToAddress != "" {
		p["toAddress"] = q.ToAddress
	}
	return p
}

func decodeForward(r *http.Request) (helperapi.FirewallForward, error) {
	var q helperapi.FirewallForward
	if err := api.DecodeJSON(r, &q); err != nil {
		return q, err
	}
	q.ToAddress = strings.TrimSpace(q.ToAddress)
	q.Note = strings.TrimSpace(q.Note)
	return q, nil
}

func (m *Module) addForward(w http.ResponseWriter, r *http.Request) error {
	q, err := decodeForward(r)
	if err != nil {
		return err
	}
	q.ID = ""
	if err := q.Validate(); err != nil {
		return validation(err)
	}
	return m.apply(w, r, helperapi.ActionFirewallForwardSet, "firewall.forward_add", q, forwardParams(q))
}

func (m *Module) updateForward(w http.ResponseWriter, r *http.Request) error {
	q, err := decodeForward(r)
	if err != nil {
		return err
	}
	q.ID = r.PathValue("id")
	if !helperapi.ValidFirewallForwardID(q.ID) {
		return api.NewError(http.StatusNotFound, helperapi.CodeFirewallNotFound, map[string]any{"id": q.ID})
	}
	if err := q.Validate(); err != nil {
		return validation(err)
	}
	params := forwardParams(q)
	params["forward"] = q.ID
	return m.apply(w, r, helperapi.ActionFirewallForwardSet, "firewall.forward_update", q, params)
}

func (m *Module) deleteForward(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if !helperapi.ValidFirewallForwardID(id) {
		return api.NewError(http.StatusNotFound, helperapi.CodeFirewallNotFound, map[string]any{"id": id})
	}
	return m.apply(w, r, helperapi.ActionFirewallForwardDelete, "firewall.forward_delete", helperapi.FirewallRef{ID: id}, map[string]any{"forward": id})
}

// DockerPorts asks the helper for the ports running containers publish,
// with what the firewall does with each (also for the Docker page).
func DockerPorts(ctx context.Context, h jobs.HelperClient, c helperapi.Caller) (helperapi.FirewallDockerPorts, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var out helperapi.FirewallDockerPorts
	if err := h.Call(ctx, helperapi.ActionFirewallDockerPorts, c, nil, &out); err != nil {
		return out, err
	}
	if out.Ports == nil {
		out.Ports = []helperapi.FirewallDockerPort{}
	}
	return out, nil
}

func (m *Module) dockerPorts(w http.ResponseWriter, r *http.Request) error {
	out, err := DockerPorts(r.Context(), m.Helper, callerOf(r))
	if err != nil {
		return helperError(err)
	}
	return api.WriteJSON(w, http.StatusOK, out)
}

func (m *Module) dockerPort(w http.ResponseWriter, r *http.Request, action, auditAction string) error {
	var q helperapi.FirewallDockerPortRequest
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	if err := q.Validate(); err != nil {
		return validation(err)
	}
	return m.apply(w, r, action, auditAction, q, map[string]any{"container": q.Container, "port": q.Port, "protocol": q.Protocol})
}

func (m *Module) dockerOpen(w http.ResponseWriter, r *http.Request) error {
	return m.dockerPort(w, r, helperapi.ActionFirewallDockerOpen, "firewall.docker_open")
}

func (m *Module) dockerClose(w http.ResponseWriter, r *http.Request) error {
	return m.dockerPort(w, r, helperapi.ActionFirewallDockerClose, "firewall.docker_close")
}

func (m *Module) ping(w http.ResponseWriter, r *http.Request) error {
	var q pingRequest
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	return m.apply(w, r, helperapi.ActionFirewallPing, "firewall.ping", helperapi.FirewallPingRequest{Block: q.Block}, map[string]any{"block": q.Block})
}

// sshAccess limits who may reach the SSH ports from other hosts, or lifts
// the limit. Kept only once confirmed over a new connection, which shows
// the panel, where it is undone, can still be reached.
func (m *Module) sshAccess(w http.ResponseWriter, r *http.Request) error {
	var q helperapi.FirewallSSHAccess
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	for i, s := range q.Sources {
		q.Sources[i] = strings.TrimSpace(s)
	}
	if err := q.Validate(); err != nil {
		return validation(err)
	}
	params := map[string]any{"mode": q.Mode}
	if len(q.Sources) > 0 {
		params["sources"] = strings.Join(q.Sources, ", ")
	}
	return m.apply(w, r, helperapi.ActionFirewallSSHAccess, "firewall.ssh_access", q, params)
}

// panelAccess limits who may reach the panel's port from other hosts, or
// lifts the limit. Kept only once confirmed over a new connection: one the
// browser that asked for it could open under the new rules. The helper
// refuses a setting under which this browser's address could not.
func (m *Module) panelAccess(w http.ResponseWriter, r *http.Request) error {
	var q helperapi.FirewallPanelAccess
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	for i, s := range q.Sources {
		q.Sources[i] = strings.TrimSpace(s)
	}
	if err := q.Validate(); err != nil {
		return validation(err)
	}
	params := map[string]any{"mode": q.Mode}
	if len(q.Sources) > 0 {
		params["sources"] = strings.Join(q.Sources, ", ")
	}
	return m.apply(w, r, helperapi.ActionFirewallPanelAccess, "firewall.panel_access", q, params)
}

// panelAccessEvents are the notifications of a confirmed change of panel
// access.
var panelAccessEvents = map[string]string{
	helperapi.SSHAccessClosed:  events.FirewallPanelClosed,
	helperapi.SSHAccessSources: events.FirewallPanelLimited,
	helperapi.SSHAccessOpen:    events.FirewallPanelOpened,
}

// announcePanelAccess tells every administrator who may reach the panel
// now, once a change of it was kept: closing it changes how everyone gets
// in.
func (m *Module) announcePanelAccess(r *http.Request, st helperapi.FirewallStatus, tx string) {
	typ, ok := panelAccessEvents[st.PanelAccess.Mode]
	if !ok {
		return
	}
	ports := make([]string, len(st.PanelPorts))
	for i, p := range st.PanelPorts {
		ports[i] = strconv.Itoa(p)
	}
	if len(ports) == 0 {
		ports = []string{strconv.Itoa(st.PanelPort)}
	}
	params := map[string]any{"user": modutil.ActorOf(r).Username, "ports": strings.Join(ports, ", ")}
	if len(st.PanelAccess.Sources) > 0 {
		params["sources"] = strings.Join(st.PanelAccess.Sources, ", ")
	}
	m.Events.Publish(events.Event{Type: typ, Level: events.Warning, Params: params, DedupeKey: "firewall.panel_access:" + tx})
}

// sshAccessEvents are the notifications of a confirmed change of SSH access.
var sshAccessEvents = map[string]string{
	helperapi.SSHAccessClosed:  events.FirewallSSHClosed,
	helperapi.SSHAccessSources: events.FirewallSSHLimited,
	helperapi.SSHAccessOpen:    events.FirewallSSHOpened,
}

// announceSSHAccess tells every administrator who may reach SSH now, once
// a change of it was kept: closing SSH changes how everyone gets in.
func (m *Module) announceSSHAccess(r *http.Request, st helperapi.FirewallStatus, tx string) {
	typ, ok := sshAccessEvents[st.SSHAccess.Mode]
	if !ok {
		return
	}
	ports := make([]string, len(st.SSHPorts))
	for i, p := range st.SSHPorts {
		ports[i] = strconv.Itoa(p)
	}
	params := map[string]any{"user": modutil.ActorOf(r).Username, "ports": strings.Join(ports, ", ")}
	if len(st.SSHAccess.Sources) > 0 {
		params["sources"] = strings.Join(st.SSHAccess.Sources, ", ")
	}
	m.Events.Publish(events.Event{Type: typ, Level: events.Warning, Params: params, DedupeKey: "firewall.ssh_access:" + tx})
}

// confirm keeps a pending change, but only over a connection opened after
// the change: one that already existed would survive the new rules even
// if they lock the panel out.
func (m *Module) confirm(w http.ResponseWriter, r *http.Request) error {
	var q confirmRequest
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	if !helperapi.ValidFirewallTxID(q.ID) {
		return api.NewError(http.StatusConflict, helperapi.CodeFirewallNoPending, map[string]any{"id": q.ID})
	}
	st, err := m.helperStatus(r.Context(), callerOf(r))
	if err != nil {
		return helperError(err)
	}
	if st.Pending == nil || st.Pending.ID != q.ID {
		return api.NewError(http.StatusConflict, helperapi.CodeFirewallNoPending, map[string]any{"id": q.ID})
	}
	// The change's time is known to the second only (it was made somewhen
	// in that second): a connection is new for sure from the next second.
	created := time.Unix(st.Pending.Expires-helperapi.FirewallConfirmSeconds, 0)
	if started := api.ConnStarted(r); started.IsZero() || started.Before(created.Add(time.Second)) {
		api.CloseConnection(w)
		return api.NewError(http.StatusConflict, helperapi.CodeFirewallConfirmRetry, nil)
	}
	r, ctx, cancel := detach(r, 3*time.Minute)
	defer cancel()
	if err := m.Helper.Call(ctx, helperapi.ActionFirewallConfirm, callerOf(r), helperapi.FirewallRef{ID: q.ID}, nil); err != nil {
		return helperError(err)
	}
	modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), "firewall.confirm", "ok", map[string]any{"pending": q.ID, "kind": st.Pending.Kind})
	// The status read above already has the change in place.
	switch st.Pending.Kind {
	case "ssh.access":
		m.announceSSHAccess(r, st, q.ID)
	case "panel.access":
		m.announcePanelAccess(r, st, q.ID)
	}
	return api.WriteJSON(w, http.StatusOK, struct{}{})
}

// rollback undoes a pending change at once. It needs no new connection:
// it brings back rules under which the caller could already connect.
func (m *Module) rollback(w http.ResponseWriter, r *http.Request) error {
	var q confirmRequest
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	if !helperapi.ValidFirewallTxID(q.ID) {
		return api.NewError(http.StatusConflict, helperapi.CodeFirewallNoPending, map[string]any{"id": q.ID})
	}
	r, ctx, cancel := detach(r, 10*time.Minute)
	defer cancel()
	if err := m.Helper.Call(ctx, helperapi.ActionFirewallRollback, callerOf(r), helperapi.FirewallRef{ID: q.ID}, nil); err != nil {
		modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), "firewall.rollback", modutil.ErrorCode(helperError(err)), map[string]any{"pending": q.ID})
		return helperError(err)
	}
	modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), "firewall.rollback", "ok", map[string]any{"pending": q.ID})
	return api.WriteJSON(w, http.StatusOK, struct{}{})
}

// plan tells what switching the firewall on would do, for the first-run
// wizard to show before it does it.
func (m *Module) plan(w http.ResponseWriter, r *http.Request) error {
	q := helperapi.FirewallPlanRequest{Web: r.URL.Query().Get("web") == "true"}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var plan helperapi.FirewallPlan
	if err := m.Helper.Call(ctx, helperapi.ActionFirewallPlan, callerOf(r), q, &plan); err != nil {
		return helperError(err)
	}
	if plan.Open == nil {
		plan.Open = []helperapi.FirewallRule{}
	}
	if plan.SSHPorts == nil {
		plan.SSHPorts = []int{}
	}
	return api.WriteJSON(w, http.StatusOK, plan)
}

// startJob starts kind and audits it with params (the job's ID added).
func (m *Module) startJob(w http.ResponseWriter, r *http.Request, kind string, params map[string]any, fn jobs.Func) error {
	who := modutil.ActorOf(r)
	remote, peer := modutil.Addresses(r)
	job, err := m.Jobs.Start(r.Context(), jobs.Spec{
		Kind: kind, Params: map[string]any{}, Permission: Read, ManagePermission: Manage, Locks: []string{"firewall"},
		// Both addresses, like callerOf: switching the firewall on checks
		// that the caller can still reach the panel. The job records the
		// client.
		Actor: jobs.Actor{UserID: who.UserID, Username: who.Username, Source: who.Source, Remote: remote, Peer: peer},
	}, fn)
	if err != nil {
		return err
	}
	params["job"] = job.ID
	modutil.Audit(r, m.DB, m.Log, who, kind, "ok", params)
	return api.WriteJSON(w, http.StatusAccepted, jobResponse{Job: job})
}

func (m *Module) enable(w http.ResponseWriter, r *http.Request) error {
	var q enableRequest
	// The firewall page sends no body.
	if r.ContentLength != 0 {
		if err := api.DecodeJSON(r, &q); err != nil {
			return err
		}
	}
	params := map[string]any{}
	if q.Web {
		params["web"] = true
	}
	return m.startJob(w, r, "firewall.enable", params, func(_ context.Context, j *jobs.Job) error {
		var res helperapi.FirewallChange
		if err := j.RunOp(helperapi.ActionFirewallEnable, helperapi.FirewallEnableRequest{Confirm: true, Web: q.Web}, &res); err != nil {
			return err
		}
		// The page confirms this change: it finds it by its ID.
		if res.Pending != nil {
			j.SetParam("pending", res.Pending.ID)
		}
		return nil
	})
}

func (m *Module) disable(w http.ResponseWriter, r *http.Request) error {
	return m.startJob(w, r, "firewall.disable", map[string]any{}, func(_ context.Context, j *jobs.Job) error {
		return j.RunOp(helperapi.ActionFirewallDisable, nil, nil)
	})
}

// Run reports rolled back changes, and rollbacks that failed, and lets SSH
// ports moved outside the panel through the firewall, until ctx ends.
func (m *Module) Run(ctx context.Context) {
	t := time.NewTicker(checkEvery)
	defer t.Stop()
	for {
		m.Check(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Check publishes firewall.rolled_back once for a change that was rolled
// back since the last check, and firewall.rollback_failed once for a
// change that could not be undone: its rules are still in force, which
// whoever is locked out by them must learn some other way than the panel.
// SSH ports that the rules miss are let through (syncSSH).
func (m *Module) Check(ctx context.Context) {
	st, err := m.helperStatus(ctx, systemCaller)
	if err != nil {
		return
	}
	if len(st.SSHMissing) > 0 {
		m.syncSSH(ctx, st.SSHMissing)
	}
	if g := st.DockerGuard; g.Stale || g.Owned > 0 {
		m.syncDocker(ctx, g.Stale)
	}
	if p := st.Pending; p != nil && p.RollbackFailed != nil && p.ID != m.failedRollback {
		m.failedRollback = p.ID
		m.Events.Publish(events.Event{Type: events.FirewallRollbackFailed, Level: events.Critical,
			Params:    map[string]any{"kind": p.Kind, "detail": p.RollbackFailed.Detail, "attempts": p.RollbackFailed.Attempts},
			DedupeKey: "firewall.rollback_failed:" + p.ID})
	}
	if st.LastRollback == nil {
		return
	}
	at := st.LastRollback.At
	if m.lastRollback == 0 {
		// After a restart, report only what happened in the last minutes.
		m.lastRollback = time.Now().Add(-10 * time.Minute).Unix()
	}
	if at <= m.lastRollback {
		return
	}
	m.lastRollback = at
	if st.LastRollback.Requested {
		return // the user asked for it: nothing to tell
	}
	m.Events.Publish(events.Event{Type: events.FirewallRolledBack, Level: events.Warning,
		Params: map[string]any{"kind": st.LastRollback.Kind}, DedupeKey: "firewall.rollback:" + st.LastRollback.ID})
}

// syncSSH has the helper let through the SSH ports that the firewall's
// rules miss (SSH was moved outside the panel: without this they would
// stay closed until the next change of the firewall), and records it in
// the audit log. A failure is recorded once and tried again after
// sshRetry, not at every check.
func (m *Module) syncSSH(ctx context.Context, missing []int) {
	m.sshMu.Lock()
	defer m.sshMu.Unlock()
	key := fmt.Sprint(missing)
	if key == m.sshFailed && time.Since(m.sshFailedAt) < sshRetry {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	var res helperapi.FirewallSSHSync
	err := m.Helper.Call(ctx, helperapi.ActionFirewallSSHSync, systemCaller, nil, &res)
	ports, result := res.Opened, "ok"
	if err != nil {
		m.Log.Error("letting the SSH ports through the firewall failed", "ports", missing, "err", err)
		again := key == m.sshFailed
		m.sshFailed, m.sshFailedAt = key, time.Now()
		if again {
			return // recorded the first time
		}
		ports, result = missing, modutil.ErrorCode(helperError(err))
	} else {
		m.sshFailed = ""
		if len(ports) == 0 {
			return
		}
		m.Log.Warn("SSH ports changed outside the panel were let through the firewall", "ports", ports)
	}
	list := make([]string, len(ports))
	for i, p := range ports {
		list[i] = strconv.Itoa(p)
	}
	if err := audit.Record(context.WithoutCancel(ctx), m.DB, audit.Entry{Action: "firewall.ssh_ports", Result: result,
		Params: map[string]any{"ports": strings.Join(list, ", ")}, Source: "system"}); err != nil {
		m.Log.Error("audit write failed", "action", "firewall.ssh_ports", "err", err)
	}
}

// syncDocker has the helper bring the guard of the containers' published
// ports up to date (Docker came or went, the firewall went off outside the
// panel) and remove the rules of containers that are gone, and records in
// the audit log what it removed. A failure to bring the guard up to date is
// recorded once and tried again after sshRetry, not at every check.
func (m *Module) syncDocker(ctx context.Context, stale bool) {
	m.dockerMu.Lock()
	defer m.dockerMu.Unlock()
	if stale && !m.dockerFailedAt.IsZero() && time.Since(m.dockerFailedAt) < sshRetry {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	var res helperapi.FirewallDockerSync
	err := m.Helper.Call(ctx, helperapi.ActionFirewallDockerSync, systemCaller, nil, &res)
	switch {
	case err != nil && stale:
		if m.dockerFailedAt.IsZero() {
			m.Log.Error("bringing the guard of the containers' published ports up to date failed", "err", err)
		}
		m.dockerFailedAt = time.Now()
	case err != nil:
		m.Log.Warn("removing the firewall rules of containers that are gone failed", "err", err)
	default:
		m.dockerFailedAt = time.Time{}
	}
	if res.Guard {
		m.Log.Info("the guard of the containers' published ports was brought up to date")
	}
	if len(res.Removed) == 0 {
		return
	}
	if err := audit.Record(context.WithoutCancel(ctx), m.DB, audit.Entry{Action: "firewall.docker_cleanup", Result: "ok",
		Params: map[string]any{"owners": strings.Join(res.Removed, ", ")}, Source: "system"}); err != nil {
		m.Log.Error("audit write failed", "action", "firewall.docker_cleanup", "err", err)
	}
}

// Summarize implements module.Summarizer: whether the firewall is on. While
// it is off, and no change of it waits for confirmation, a notice at the
// top of the overview says so as well.
func (m *Module) Summarize(r *http.Request, can func(authz.Permission) bool) (module.Summary, error) {
	if !can(Read) {
		return module.Summary{}, nil
	}
	st, err := m.helperStatus(r.Context(), callerOf(r))
	if err != nil {
		return module.Summary{}, err
	}
	c := module.Check{Route: "firewall"}
	switch {
	case st.Pending != nil && st.Pending.RollbackFailed != nil:
		// Whatever else is true, rules nobody confirmed are in force.
		c.Code, c.Status, c.Params = "firewall.rollback_failed", module.StatusBad, map[string]any{"kind": st.Pending.Kind}
	case !st.Systemd || st.Backend == "":
		c.Code, c.Status = "firewall.unavailable", module.StatusWarn
	case st.Conflict != "":
		c.Code, c.Status, c.Params = "firewall.conflict", module.StatusBad, map[string]any{"conflict": st.Conflict}
	case st.Enabled && st.Loaded:
		c.Code, c.Status, c.Params = "firewall.on", module.StatusOK, map[string]any{"backend": st.Backend, "rules": len(st.Rules)}
	case st.Enabled:
		c.Code, c.Status, c.Params = "firewall.not_loaded", module.StatusBad, map[string]any{"backend": st.Backend}
	default:
		c.Code, c.Status, c.Params = "firewall.off", module.StatusWarn, map[string]any{"backend": st.Backend}
	}
	sum := module.Summary{Checks: []module.Check{c}}
	if c.Code == "firewall.off" && st.Pending == nil {
		sum.Notices = []module.Check{c}
	}
	return sum, nil
}
