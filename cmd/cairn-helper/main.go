// SPDX-License-Identifier: AGPL-3.0-only

// Command cairn-helper is the root helper. It is started by systemd socket
// activation on /run/cairn/helper.sock and executes a fixed table of typed
// actions for cairn-web (and for root). It never listens on the network.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/Kobayashi-classmate/Cairn/catalog"
	"github.com/Kobayashi-classmate/Cairn/internal/buildinfo"
	"github.com/Kobayashi-classmate/Cairn/internal/config"
	"github.com/Kobayashi-classmate/Cairn/internal/guard"
	"github.com/Kobayashi-classmate/Cairn/internal/helper"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/platform"
	"github.com/Kobayashi-classmate/Cairn/internal/sources"
)

// stateDir holds the helper's own state (update packages and status).
const stateDir = "/var/lib/cairn-helper"

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if len(os.Args) > 1 && os.Args[1] == "run-update" {
		if err := runUpdate(os.Args[2:], log); err != nil {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "run-pkg" {
		if err := runPkg(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "cairn pkg:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "firewall" {
		if err := runFirewall(os.Args[2:], log); err != nil {
			fmt.Fprintln(os.Stderr, "cairn firewall:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "panel" {
		if err := runPanel(os.Args[2:], log); err != nil {
			fmt.Fprintln(os.Stderr, "cairn panel:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "ssh" {
		if err := runSSH(os.Args[2:], log); err != nil {
			fmt.Fprintln(os.Stderr, "cairn ssh:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "guard" {
		if err := runGuard(os.Args[2:], log); err != nil {
			fmt.Fprintln(os.Stderr, "cairn guard:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "task" {
		if err := runTask(os.Args[2:], log); err != nil {
			fmt.Fprintln(os.Stderr, "cairn task:", err)
			os.Exit(1)
		}
		return
	}
	cfgPath := flag.String("config", config.DefaultPath, "configuration file")
	account := flag.String("user", "cairn", "account of the unprivileged web process")
	flag.Parse()
	if err := run(*cfgPath, *account, log); err != nil {
		log.Error("cairn-helper stopped", "err", err)
		os.Exit(1)
	}
}

// runUpdate is the body of the transient systemd unit started for an update.
// It runs outside cairn-helper.service so restarting the service during the
// package upgrade does not interrupt it.
func runUpdate(args []string, log *slog.Logger) error {
	set := flag.NewFlagSet("run-update", flag.ExitOnError)
	dir := set.String("state-dir", stateDir, "helper state directory")
	cfgPath := set.String("config", config.DefaultPath, "configuration file")
	file := set.String("file", "", "verified package file to install")
	version := set.String("version", "", "version being installed")
	previous := set.String("previous", "", "package file of the running version, for rollback")
	from := set.String("from", buildinfo.Version, "running version, which a rollback must bring back")
	_ = set.Parse(args)
	if os.Geteuid() != 0 || *file == "" {
		return errors.New("run-update must run as root with --file")
	}
	return helper.RunUpdate(helper.UpdateRun{StateDir: *dir, ConfigPath: *cfgPath, File: *file, Version: *version,
		Previous: *previous, From: *from, Log: log})
}

// runPkg is the body of cairn-pkg.service, the transient unit the package
// manager runs in:
//
//	cairn-helper run-pkg <job>   (the command the helper left as that job)
//
// It runs outside cairn-helper.service because that unit's sandbox, which
// the package manager and every maintainer script would inherit, hides the
// kernel modules; and so that a restart of the helper does not end a
// transaction half-way.
func runPkg(args []string) error {
	if os.Geteuid() != 0 || len(args) != 1 {
		return errors.New("usage (as root): cairn-helper run-pkg <job>")
	}
	return helper.RunPkgUnit(args[0])
}

func run(cfgPath, account string, log *slog.Logger) error {
	if os.Geteuid() != 0 {
		return errors.New("cairn-helper must run as root")
	}
	cfg, err := config.Load(cfgPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	u, err := user.Lookup(account)
	if err != nil {
		return fmt.Errorf("look up account %s: %w", account, err)
	}
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return err
	}
	gid, err := strconv.Atoi(u.Gid)
	if err != nil {
		return err
	}
	webUID := uint32(uid)

	reg := helper.NewRegistry()
	helper.RegisterCore(reg, helper.Deps{ConfigPath: cfgPath, ConfigGID: gid, Log: log})

	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return err
	}
	ops, err := helper.NewOps(filepath.Join(stateDir, "ops"), log)
	if err != nil {
		return err
	}
	helper.RegisterOpActions(reg, ops)
	format, manager := packageTools(log)
	helper.RegisterPkg(reg, ops, manager)
	e, err := newEngines(cfgPath, cfg, manager, log)
	if err != nil {
		return err
	}
	helper.RegisterSoftware(reg, ops, e.software)
	helper.RegisterSites(reg, ops, e.sites)
	helper.RegisterCerts(reg, ops, &helper.Certs{Sites: e.sites, PanelUser: "cairn", DataDir: cfg.Paths.DataDir, Resolvers: cfg.ACME.Resolvers})
	helper.RegisterDBs(reg, ops, e.dbs)
	helper.RegisterFiles(reg, ops, e.files)
	helper.RegisterBackups(reg, ops, e.backups)
	helper.RegisterCron(reg, ops, e.cron)
	helper.RegisterLogs(reg, &helper.Logs{Software: e.software, Sites: e.sites, Cron: e.cron})
	helper.RegisterFirewall(reg, ops, e.firewall)
	helper.RegisterSSH(reg, ops, e.ssh)
	helper.RegisterPanelPort(reg, e.panel)
	helper.RegisterPanelListen(reg, e.panel)
	helper.RegisterHost(reg, ops, e.host)
	helper.RegisterDocker(reg, ops, e.docker)
	helper.RegisterDockerFirewall(reg, e.dockerFirewall)
	helper.RegisterGuard(reg, e.guard)
	updater := &helper.Updater{
		ConfigPath: cfgPath, StateDir: stateDir, Version: buildinfo.Version,
		Format: format, Arch: runtime.GOARCH, Executable: exe, Log: log, Ops: ops,
	}
	// Both hold the package manager outside this process: the panel's own
	// update, and a transaction an earlier helper process left running.
	ops.Busy = map[string]func() string{helper.LockPkg: helper.PkgHolder(updater)}
	// An update a restart ended half-way would otherwise stay "running"
	// and hold back every update and package operation.
	updater.Recover()
	helper.RegisterUpdate(reg, updater)

	l, err := helper.Listen(cfg.Paths.HelperSocket, gid)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	// Existing sites get what this version writes into their configuration
	// (after an upgrade), before any request can change them.
	e.sites.StartRefresh(ctx, ops, log)
	// A firewall change left pending by a restart of the machine or of the
	// helper has lost its rollback timer, and rules an earlier version wrote
	// give way to this version's; a pending SSH port change waits for a
	// connection from outside. Neither holds up the first request.
	go e.firewall.Startup(ctx)
	// A move of the panel's port left pending the same way.
	go func() {
		if err := e.panel.Recover(ctx); err != nil {
			log.Error("taking over the pending move of the panel's port failed", "err", err)
		}
	}()
	e.ssh.Resume()
	// The MySQL snippet of earlier releases gets the name the server reads
	// last (it takes effect when the server restarts next).
	e.dbs.MigrateConfig(log)

	srv := &helper.Server{
		Registry: reg,
		// Only the web process account and root may call actions.
		Allowed: func(uid uint32) bool { return uid == webUID || uid == 0 },
		Log:     log,
	}
	log.Info("cairn-helper ready", "version", buildinfo.Version, "actions", len(reg.Actions()), "web_uid", webUID)
	return srv.Serve(ctx, l)
}

// engines are the helper's subsystems, shared by the daemon and by the
// task runner.
type engines struct {
	software *helper.Software
	sites    *helper.Sites
	dbs      *helper.DBs
	files    *helper.Files
	backups  *helper.Backups
	cron     *helper.Cron
	firewall *helper.Firewall
	// dockerFirewall is the firewall's side of the containers' ports.
	dockerFirewall *helper.DockerFirewall
	ssh            *helper.SSH
	host           *helper.Host
	panel          *helper.PanelPort
	docker         *helper.Docker
	// guard is intrusion prevention's settings and configuration.
	guard *helper.Guard
}

func newEngines(cfgPath string, cfg config.Config, manager string, log *slog.Logger) (*engines, error) {
	software, err := softwareEngine(manager, log)
	if err != nil {
		return nil, err
	}
	software.RootAccess = cfg.Security.RootAccess
	e := &engines{software: software, sites: siteEngine(software), dbs: dbEngine(software, cfg.Paths.DataDir)}
	e.sites.Log = log
	// A web server installed from another source may run as another user
	// and read its top-level files from elsewhere: the sites and proxies
	// follow at once.
	software.WebServerChanged = func(ctx context.Context) { e.sites.Refresh(ctx, log) }
	// The anonymous accounts of a MariaDB or MySQL server the panel has
	// just installed would refuse the users it makes for any host when they
	// connect from this machine.
	software.MySQLInstalled = e.dbs.DropAnonymous
	// An engine the panel installs rotates its containers' logs from the
	// start, and gets the firewall backend its kernel can run (daemon.json).
	e.docker = &helper.Docker{Software: software, RootAccess: cfg.Security.RootAccess, Log: log}
	if _, port, err := net.SplitHostPort(cfg.Server.Listen); err == nil {
		e.sites.PanelPort, _ = strconv.Atoi(port)
	}
	e.files = &helper.Files{DataDir: cfg.Paths.DataDir, PanelUser: "cairn", StateDir: stateDir, RootAccess: cfg.Security.RootAccess,
		Sites: e.sites, Log: log}
	e.backups = &helper.Backups{Files: e.files, DBs: e.dbs, Log: log}
	e.cron = &helper.Cron{Sites: e.sites, Files: e.files, Backups: e.backups}
	e.firewall = &helper.Firewall{StateDir: stateDir, Software: software, Default: "none", PanelPort: e.sites.PanelPort,
		Executable: helperExecutable(), Log: log}
	e.host = &helper.Host{StateDir: stateDir, Software: software, Log: log}
	e.ssh = &helper.SSH{StateDir: stateDir, Files: e.files, Firewall: e.firewall, Software: software, Sites: e.sites, Service: "ssh",
		Executable: e.firewall.Executable, Log: log}
	// The panel's ports as they are at each moment: a move of the panel
	// changes them, also from a process of its own (its rollback timer).
	e.panel = &helper.PanelPort{ConfigPath: cfgPath, StateDir: stateDir, Firewall: e.firewall, Sites: e.sites,
		Executable: e.firewall.Executable, Log: log}
	e.firewall.PanelPorts, e.sites.PanelPorts = e.panel.Ports, e.panel.Ports
	e.firewall.PanelLocal, e.firewall.PanelTunnels = e.panel.LocalOnly, e.panel.TunnelClients
	// Intrusion prevention follows the firewall's trusted addresses, the
	// SSH ports and the panel's, also from the processes of the timers.
	e.guard = &helper.Guard{StateDir: stateDir, Firewall: e.firewall, Log: log}
	e.firewall.Guard = e.guard
	if p, _, err := platform.Detect(); err == nil {
		e.firewall.Default = p.Firewall
		if unit := p.Services["ssh"]; unit != "" {
			e.ssh.Service = unit
		}
	}
	e.sites.Firewall, e.dbs.Firewall = e.firewall, e.firewall
	// Published ports may not take the panel's, SSH's or the apps' ports,
	// and the firewall's rules open them; an engine just installed gets
	// the guard of its published ports at once.
	e.dockerFirewall = &helper.DockerFirewall{Firewall: e.firewall, Sites: e.sites, Docker: e.docker}
	e.docker.Ports = e.dockerFirewall
	software.ContainerEngineInstalled = func(ctx context.Context, log io.Writer) {
		e.docker.Installed(ctx, log)
		e.firewall.DockerInstalled(ctx, log)
	}
	software.ContainerEngineRemoved = e.docker.Removed
	return e, nil
}

// helperExecutable is the path timers run the helper from.
func helperExecutable() string {
	if exe, err := os.Executable(); err == nil {
		return exe
	}
	return "/usr/lib/cairn/cairn-helper"
}

// runSSH is what the SSH port timer runs:
//
//	cairn-helper ssh finish-port   (close the old ports of a port change)
func runSSH(args []string, log *slog.Logger) error {
	if os.Geteuid() != 0 || len(args) != 1 || args[0] != "finish-port" {
		return errors.New("usage (as root): cairn-helper ssh finish-port")
	}
	cfg, err := config.Load(config.DefaultPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	_, manager := packageTools(slog.New(slog.DiscardHandler))
	e, err := newEngines(config.DefaultPath, cfg, manager, log)
	if err != nil {
		return err
	}
	return e.ssh.FinishPort(context.Background(), os.Stdout, true)
}

// runPanel is what the timer of a move of the panel's port, or of a switch
// of where it listens, runs:
//
//	cairn-helper panel port-rollback <tx>     (put the panel back on its old
//	                                          port unless the move was confirmed)
//	cairn-helper panel listen-rollback <tx>   (put back where the panel listens
//	                                          unless the switch was confirmed)
func runPanel(args []string, log *slog.Logger) error {
	port := len(args) == 2 && args[0] == "port-rollback" && helperapi.ValidPanelPortTxID(args[1])
	listen := len(args) == 2 && args[0] == "listen-rollback" && helperapi.ValidPanelListenTxID(args[1])
	if os.Geteuid() != 0 || !port && !listen {
		return errors.New("usage (as root): cairn-helper panel port-rollback|listen-rollback <tx>")
	}
	cfg, err := config.Load(config.DefaultPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	_, manager := packageTools(slog.New(slog.DiscardHandler))
	e, err := newEngines(config.DefaultPath, cfg, manager, log)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return e.panel.Rollback(ctx, args[1])
}

// runFirewall is the firewall's command line, for the installer, the
// rollback timer and the boot-time unit:
//
//	cairn-helper firewall plan [--ssh-port N]    (what setup would do, key=value lines)
//	cairn-helper firewall setup [--ssh-port N] [--confirm]
//	                                             (enable it at install time; with --confirm
//	                                             only until "confirm", else it is undone)
//	cairn-helper firewall confirm <tx>           (keep a change made with --confirm)
//	cairn-helper firewall undo <tx>              (undo a pending change now)
//	cairn-helper firewall rollback <tx>          (undo a change nobody confirmed in time)
//	cairn-helper firewall recover                (take over a change left pending by a reboot,
//	                                             and a move of the panel's port)
//	cairn-helper firewall ssh-open               (let every host reach SSH again, at once;
//	                                             from the console when SSH access was
//	                                             limited and the panel cannot be reached)
//	cairn-helper firewall panel-open             (let every host reach the panel again, at
//	                                             once; from the console when access to the
//	                                             panel was limited and it cannot be reached)
//	cairn-helper firewall docker-forward         (the port forwards' rules in Docker's
//	                                             DOCKER-USER chain, once Docker has started)
//
// --ssh-port is the server port of the SSH connection the installer runs
// in (the fourth field of SSH_CONNECTION): it stays open whatever the
// detection of the SSH ports finds.
func runFirewall(args []string, log *slog.Logger) error {
	const usage = "usage: cairn-helper firewall plan|setup [--ssh-port N] [--confirm] | confirm|undo|rollback <tx> | recover | ssh-open | panel-open | docker-forward"
	if os.Geteuid() != 0 {
		return errors.New("the firewall commands run as root")
	}
	if len(args) == 0 {
		return errors.New(usage)
	}
	cfg, err := config.Load(config.DefaultPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	_, manager := packageTools(slog.New(slog.DiscardHandler))
	e, err := newEngines(config.DefaultPath, cfg, manager, log)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	switch args[0] {
	case "plan", "setup":
		set := flag.NewFlagSet("firewall "+args[0], flag.ContinueOnError)
		sshPort := set.Int("ssh-port", 0, "server port of the SSH connection in use")
		confirm := set.Bool("confirm", false, "roll the firewall back unless it is confirmed")
		if err := set.Parse(args[1:]); err != nil || set.NArg() != 0 || *sshPort < 0 || *sshPort > 65535 {
			return errors.New(usage)
		}
		var keep []int
		if *sshPort > 0 {
			keep = []int{*sshPort}
		}
		if args[0] == "plan" {
			plan, err := e.firewall.Plan(ctx, keep)
			if err != nil {
				return err
			}
			printPlan(plan)
			return nil
		}
		pending, err := e.firewall.Setup(ctx, os.Stdout, helper.FirewallSetup{SSHPorts: keep, Confirm: *confirm})
		if err != nil {
			return err
		}
		if pending != nil {
			fmt.Printf("pending=%s\nexpires=%d\n", pending.ID, pending.Expires)
		}
		return nil
	case "recover":
		if len(args) != 1 {
			return errors.New(usage)
		}
		// The panel's first: rolled back, it brings the firewall along.
		return errors.Join(e.panel.Recover(ctx), e.firewall.Recover(ctx))
	case "ssh-open":
		if len(args) != 1 {
			return errors.New(usage)
		}
		return e.firewall.OpenSSH(ctx, os.Stdout)
	case "panel-open":
		if len(args) != 1 {
			return errors.New(usage)
		}
		return e.firewall.OpenPanel(ctx, os.Stdout)
	case "docker-forward":
		if len(args) != 1 {
			return errors.New(usage)
		}
		return e.firewall.DockerForwards(ctx, os.Stdout)
	case "confirm", "undo", "rollback":
		if len(args) != 2 || !helperapi.ValidFirewallTxID(args[1]) {
			return errors.New(usage)
		}
		switch args[0] {
		case "confirm":
			return e.firewall.Confirm(ctx, args[1])
		case "undo":
			return e.firewall.RollbackNow(ctx, args[1])
		}
		return e.firewall.Rollback(ctx, args[1])
	}
	return errors.New(usage)
}

// printPlan writes the plan as key=value lines for install.sh.
func printPlan(plan helper.FirewallPlan) {
	yes := func(b bool) string {
		if b {
			return "yes"
		}
		return "no"
	}
	ports := func(list []int) string {
		out := make([]string, len(list))
		for i, p := range list {
			out[i] = strconv.Itoa(p)
		}
		return strings.Join(out, " ")
	}
	sshConfig := "ok"
	if plan.SSHUnread {
		sshConfig = "unread"
	}
	fmt.Printf("backend=%s\nactive=%s\ninstall=%s\nports=%s\n", plan.Backend, yes(plan.Active),
		strings.Join(plan.Install, " "), strings.Join(plan.Ports, " "))
	fmt.Printf("ssh=%s\nssh_config=%s\nsession=%s\nclosing=%s\n", ports(plan.SSH), sshConfig, ports(plan.Session),
		strings.Join(plan.Closing, " "))
	fmt.Printf("unattended=%s\nreason=%s\nconfirm_minutes=%d\n", yes(plan.Unattended), plan.Reason, helper.FirewallSetupConfirmMinutes)
}

// runGuard is intrusion prevention's command line:
//
//	cairn-helper guard                  (the daemon: cairn-guard.service)
//	cairn-helper guard reload           (have the daemon read its
//	                                    configuration and load its table
//	                                    again: the unit's ExecReload)
//	cairn-helper guard cleanup          (delete the daemon's nftables
//	                                    table: the unit's ExecStopPost)
//	cairn-helper guard setup [--allow A] (switch it on with its defaults on
//	                                    a new install, A on the list of
//	                                    addresses never banned; for
//	                                    install.sh, which runs it on a new
//	                                    install only. Settings made before
//	                                    are left as they are. Prints
//	                                    key=value lines: guard=on|kept,
//	                                    allowed=<the address added>.)
//
// The daemon gets nothing but its logger: it builds none of the helper's
// engines, and its unit gives it nothing else.
func runGuard(args []string, log *slog.Logger) error {
	const usage = "usage (as root): cairn-helper guard | guard reload | guard cleanup | guard setup [--allow ADDRESS]"
	if os.Geteuid() != 0 {
		return errors.New(usage)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if len(args) == 0 {
		return guard.Run(ctx, guard.Options{Log: log})
	}
	if args[0] == "reload" && len(args) == 1 {
		_, err := guard.Call(ctx, guard.SocketPath, guard.Request{Op: guard.OpReload})
		return err
	}
	if args[0] == "cleanup" && len(args) == 1 {
		// The unit's ExecStopPost: the daemon is gone, its table goes
		// too. Done here and not by a bare nft in the unit: under
		// SELinux, systemd may not start nft itself for a unit with
		// NoNewPrivileges (the change of domain is refused, status
		// 203/EXEC), while nft started by this program runs as it does
		// for the daemon.
		return guard.NFT{}.Delete(ctx)
	}
	if args[0] != "setup" {
		return errors.New(usage)
	}
	set := flag.NewFlagSet("guard setup", flag.ContinueOnError)
	allow := set.String("allow", "", "address of the SSH client the installer runs from")
	if err := set.Parse(args[1:]); err != nil || set.NArg() != 0 {
		return errors.New(usage)
	}
	cfg, err := config.Load(config.DefaultPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	_, manager := packageTools(slog.New(slog.DiscardHandler))
	e, err := newEngines(config.DefaultPath, cfg, manager, log)
	if err != nil {
		return err
	}
	// Run through sudo the installer has no SSH_CONNECTION to read the
	// client from: the process tree still tells (as it does for the SSH
	// port the firewall keeps open). Without it the address most installs
	// are made from would not be on the list.
	if *allow == "" {
		*allow = helper.SSHSessionClient()
	}
	done, added, err := e.guard.Setup(ctx, *allow)
	if err != nil {
		return err
	}
	if !done {
		fmt.Println("guard=kept")
		return nil
	}
	fmt.Printf("guard=on\nallowed=%s\n", added)
	return nil
}

// runTask is what a scheduled task's service runs:
//
//	cairn-helper task start|done <id>   (records the run, as root)
//	cairn-helper task url               (fetches $CAIRN_URL)
//	cairn-helper task backup <id>       (runs the task's backup plan)
func runTask(args []string, log *slog.Logger) error {
	if len(args) == 1 && args[0] == "url" {
		return helper.TaskURL(context.Background(), os.Stdout)
	}
	if len(args) != 2 {
		return errors.New("usage: cairn-helper task start|done|backup <id>")
	}
	if os.Geteuid() != 0 {
		return errors.New("tasks run as root")
	}
	cfg, err := config.Load(config.DefaultPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	_, manager := packageTools(slog.New(slog.DiscardHandler))
	e, err := newEngines(config.DefaultPath, cfg, manager, log)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	switch args[0] {
	case "start":
		return e.cron.TaskStart(args[1])
	case "done":
		return e.cron.TaskDone(args[1])
	case "backup":
		return e.cron.TaskBackup(ctx, args[1], os.Stdout)
	}
	return fmt.Errorf("unknown task step %q", args[0])
}

// softwareEngine prepares catalog installs for the running platform; on an
// unsupported platform every request answers pkg.not_available.
func softwareEngine(manager string, log *slog.Logger) (*helper.Software, error) {
	cat, err := catalog.Load()
	if err != nil {
		return nil, err
	}
	prober := &sources.Prober{}
	s := &helper.Software{Catalog: cat, Manager: manager, Arch: runtime.GOARCH, Log: log, Sources: prober,
		Runtimes: &helper.Runtimes{Dir: "/opt/cairn/runtimes", Arch: runtime.GOARCH, Mirrors: &cat.Mirrors, Prober: prober}}
	p, osr, err := platform.Detect()
	if err != nil {
		return s, nil //nolint:nilerr // unsupported platforms install nothing; already logged by packageTools
	}
	s.OS = osr
	if s.Chain, err = platform.Chain(p.Name); err != nil {
		log.Warn("platform profile chain unavailable; software installation disabled", "err", err)
		s.Manager = ""
	}
	return s, nil
}

// dbEngine prepares database management: every engine on Debian and
// Ubuntu; on EL MariaDB and Redis/Valkey for now, PostgreSQL and MySQL
// after the P1 acceptance (P1 batch 10).
func dbEngine(software *helper.Software, dataDir string) *helper.DBs {
	d := &helper.DBs{Software: software, DataDir: dataDir, PanelUser: "cairn", Unsupported: "platform"}
	if p, _, err := platform.Detect(); err == nil {
		switch p.Family {
		case "debian":
			d.Unsupported = ""
		case "el":
			d.Unsupported, d.OnlySoftware = "", []string{"mariadb", "redis", "valkey"}
		}
	}
	return d
}

// siteEngine prepares site management for the platform's layout (on EL
// with SELinux labels, P1 batch 10).
func siteEngine(software *helper.Software) *helper.Sites {
	st := &helper.Sites{Software: software, Unsupported: "platform"}
	p, _, err := platform.Detect()
	if err != nil {
		return st
	}
	switch p.Family {
	case "debian", "el":
		st.Unsupported, st.NginxUser, st.Family = "", p.WebUser, p.Family
	}
	return st
}

// packageTools returns the package format (for updates) and the package
// manager (for package operations) of the platform; both are empty when the
// platform is not supported, which disables those features.
func packageTools(log *slog.Logger) (format, manager string) {
	p, _, err := platform.Detect()
	if err != nil {
		log.Warn("platform detection failed; online update and package operations disabled", "err", err)
		return "", ""
	}
	switch p.Family {
	case "debian":
		format = "deb"
	case "el":
		format = "rpm"
	}
	return format, p.PackageManager
}
