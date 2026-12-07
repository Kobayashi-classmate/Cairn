// SPDX-License-Identifier: AGPL-3.0-only

package guard

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Where the daemon's files are.
const (
	// ConfigPath is written by the helper and only read by the daemon.
	ConfigPath = "/etc/cairn-guard/config.json"
	// StateDir is the daemon's own (StateDirectory= of its unit).
	StateDir = "/var/lib/cairn-guard"
	// SocketPath is the control socket (RuntimeDirectory= of its unit).
	SocketPath = "/run/cairn-guard/guard.sock"

	stateFile    = "state.json"
	tickInterval = 30 * time.Second
	// checkInterval is how often the daemon makes sure its table is
	// there: one "nft -t list table" (without the sets' elements) when it
	// is. A flush of the whole ruleset that nothing tells the daemon of
	// (nft flush ruleset by hand, nftables.service stopped) leaves nothing
	// banned for at most this long.
	checkInterval = 10 * time.Second
)

// Options are the daemon's paths; the zero value means the defaults.
type Options struct {
	ConfigPath, StateDir, SocketPath string
	// Passwd is where sshd's user is looked up (/etc/passwd).
	Passwd string
	Log    *slog.Logger
}

// sshdUIDs are the users sshd logs as: root, and the unprivileged user
// its pre-authentication process runs as.
func sshdUIDs(passwd string) []string {
	uids := []string{"0"}
	data, err := os.ReadFile(passwd) //nolint:gosec // G304: /etc/passwd, or a test's.
	if err != nil {
		return uids
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		f := strings.Split(line, ":")
		if len(f) >= 3 && f[0] == "sshd" {
			if _, err := strconv.ParseUint(f[2], 10, 32); err == nil && f[2] != "0" {
				uids = append(uids, f[2])
			}
		}
	}
	return uids
}

// Run is the daemon: it loads the table, follows the journal and answers
// the control socket until ctx ends. SIGHUP reads the configuration
// again. The table stays when Run returns: the unit removes it when the
// service stops (ExecStopPost), so that a restart keeps the bans in force
// meanwhile.
func Run(ctx context.Context, o Options) error {
	if o.ConfigPath == "" {
		o.ConfigPath = ConfigPath
	}
	if o.StateDir == "" {
		o.StateDir = StateDir
	}
	if o.SocketPath == "" {
		o.SocketPath = SocketPath
	}
	if o.Passwd == "" {
		o.Passwd = "/etc/passwd"
	}
	log := o.Log

	eng := NewEngine(NFT{}, Rules{SSHUIDs: sshdUIDs(o.Passwd)}, filepath.Join(o.StateDir, stateFile), log)
	reload := func(ctx context.Context) error {
		cfg, err := LoadConfig(o.ConfigPath)
		if err != nil {
			return err
		}
		if err := eng.SetConfig(ctx, cfg); err != nil {
			return err
		}
		log.Info("configuration loaded", "enabled", cfg.Enabled, "ssh_ports", len(cfg.SSHPorts), "panel_ports", len(cfg.PanelPorts), "allow", len(cfg.Allow))
		return nil
	}
	if err := reload(ctx); err != nil {
		// Not fatal: the control socket must be there for the helper to
		// send a configuration that works, and Tick tries the table again.
		log.Error("configuration not loaded", "path", o.ConfigPath, "err", err)
	}

	srv := &Server{Engine: eng, Reload: reload, Log: log}
	if err := srv.Listen(o.SocketPath); err != nil {
		return err
	}
	go srv.Serve(ctx)
	defer func() { _ = srv.Close() }()

	go Follow(ctx, log, eng.Since, func(e Entry) { eng.Handle(ctx, e) })

	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	tick := time.NewTicker(tickInterval)
	defer tick.Stop()
	check := time.NewTicker(checkInterval)
	defer check.Stop()
	for {
		select {
		case <-ctx.Done():
			eng.Flush()
			return nil
		case <-hup:
			if err := reload(ctx); err != nil {
				log.Error("configuration not loaded, keeping the old one", "path", o.ConfigPath, "err", err)
			}
		case <-tick.C:
			eng.Tick(ctx)
		case <-check.C:
			eng.Check(ctx)
		}
	}
}
