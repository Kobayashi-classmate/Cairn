// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/audit"
	"github.com/Kobayashi-classmate/Cairn/internal/config"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/tlsutil"
)

// listenStatus asks the helper where the panel listens; without it, the
// configuration tells the scope and nothing more.
func (c *cli) listenStatus(ctx context.Context) (helperapi.PanelListenStatus, bool) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var st helperapi.PanelListenStatus
	h := helperapi.NewClient(c.cfg.Paths.HelperSocket)
	if err := h.Call(ctx, helperapi.ActionPanelListenStatus, helperapi.Caller{Source: "cli"}, nil, &st); err != nil {
		port, _ := strconv.Atoi(c.cfg.Server.Port())
		return helperapi.PanelListenStatus{Scope: c.cfg.Server.Scope(), Port: port}, false
	}
	return st, true
}

// scopeName is a scope in words.
func (c *cli) scopeName(scope string) string {
	return c.t("cli.panel_listen.name."+scope, nil)
}

// panelListen is cairn panel-listen: without a scope, where the panel
// listens and what waits; with one, a switch made at once through the
// helper, without the panel's confirmation: the way back for whoever
// cannot open a tunnel to a panel that listens on this machine only (all),
// or a way to get there from the console (local).
func (c *cli) panelListen(scope string) error {
	ctx := context.Background()
	if scope == "" {
		st, _ := c.listenStatus(ctx)
		if st.Scope == helperapi.PanelListenLocal {
			fmt.Println(c.t("cli.panel_listen.local", map[string]any{"Port": st.Port}))
		} else {
			fmt.Println(c.t("cli.panel_listen.all", map[string]any{"Listen": c.cfg.Server.Listen}))
		}
		if p := st.Pending; p != nil {
			fmt.Println(c.t("cli.panel_listen.pending", map[string]any{"Scope": p.To, "Name": c.scopeName(p.To),
				"Until": time.Unix(p.Expires, 0).Format("15:04:05")}))
		}
		if st.RestartOwed {
			fmt.Println(c.t("cli.panel_listen.restart_owed", nil))
		}
		return c.printPanelURLs()
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	h := helperapi.NewClient(c.cfg.Paths.HelperSocket)
	var ch helperapi.PanelListenChange
	err := h.Call(ctx, helperapi.ActionPanelListenApply, helperapi.Caller{Source: "cli"}, helperapi.PanelListenRequest{Scope: scope}, &ch)
	if he, ok := helperapi.AsError(err); ok && he.Code == helperapi.CodePanelListenCurrent {
		fmt.Println(c.t("cli.panel_listen.already", map[string]any{"Name": c.scopeName(scope)}))
		return nil
	}
	if err != nil {
		return err
	}
	params := map[string]any{"scope": scope, "from": ch.From}
	if ch.Cancelled != nil {
		params["cancelled"] = ch.Cancelled.ID
	}
	if err := audit.Record(ctx, c.db, audit.Entry{Action: "settings.panel_listen", Params: params, Result: "ok", Source: "cli"}); err != nil {
		return err
	}
	c.cfg.Server.ListenScope, c.cfg.Server.ListenPending = "", ""
	if scope == helperapi.PanelListenLocal {
		c.cfg.Server.ListenScope = config.ListenScopeLocal
	}
	if ch.Cancelled != nil {
		fmt.Println(c.t("cli.panel_listen.cancelled", map[string]any{"Name": c.scopeName(ch.Cancelled.To)}))
	}
	fmt.Println(c.t("cli.panel_listen.done_"+scope, nil))
	if ch.RestartFailed != "" {
		fmt.Println(c.t("cli.panel_listen.restart_failed", map[string]any{"Error": ch.RestartFailed}))
	}
	return c.printPanelURLs()
}

// tunnelCommand is the command that opens the SSH tunnel to the panel on
// the administrator's computer: the panel's port forwarded to this
// machine's 127.0.0.1, through the SSH port (named when it is not 22).
// USER and SERVER are placeholders.
func tunnelCommand(port string, sshPorts []int) string {
	cmd := fmt.Sprintf("ssh -N -L %s:127.0.0.1:%s", port, port)
	if len(sshPorts) > 0 && sshPorts[0] != 22 {
		cmd += " -p " + strconv.Itoa(sshPorts[0])
	}
	return cmd + " USER@SERVER"
}

// printTunnel prints how to reach a panel that listens on this machine
// only: the tunnel's command, the address to open and what to know.
func (c *cli) printTunnel() error {
	port := c.cfg.Server.Port()
	st, _ := c.listenStatus(context.Background())
	var addrs []string
	for _, ip := range tlsutil.LocalIPs(false) {
		addrs = append(addrs, ip.String())
	}
	fmt.Println()
	fmt.Println(c.t("cli.panel_listen.tunnel", map[string]any{"Addresses": strings.Join(addrs, ", ")}))
	fmt.Println()
	fmt.Printf("  %s\n", tunnelCommand(port, st.SSHPorts))
	fmt.Println()
	fmt.Println(c.t("cli.panel_listen.open", nil))
	fmt.Println()
	fmt.Printf("  https://%s/%s\n", net.JoinHostPort(tlsutil.LocalName, port), c.cfg.Security.Entry)
	fmt.Println()
	fmt.Println(c.t("cli.panel_listen.tunnel_note", nil))
	return nil
}
