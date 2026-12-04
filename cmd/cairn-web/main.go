// SPDX-License-Identifier: AGPL-3.0-only

// Command cairn-web is the panel's unprivileged HTTPS server. It holds no
// root privileges; privileged operations go through cairn-helper.
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"github.com/Kobayashi-classmate/Cairn/catalog"
	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/auth"
	"github.com/Kobayashi-classmate/Cairn/internal/authz"
	"github.com/Kobayashi-classmate/Cairn/internal/buildinfo"
	"github.com/Kobayashi-classmate/Cairn/internal/config"
	"github.com/Kobayashi-classmate/Cairn/internal/entry"
	"github.com/Kobayashi-classmate/Cairn/internal/events"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/i18n"
	"github.com/Kobayashi-classmate/Cairn/internal/jobs"
	"github.com/Kobayashi-classmate/Cairn/internal/metrics"
	"github.com/Kobayashi-classmate/Cairn/internal/module"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/auditlog"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/backups"
	certsmod "github.com/Kobayashi-classmate/Cairn/internal/modules/certs"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/cloudsvc"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/core"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/cron"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/databases"
	dockermod "github.com/Kobayashi-classmate/Cairn/internal/modules/docker"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/files"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/firewall"
	guardmod "github.com/Kobayashi-classmate/Cairn/internal/modules/guard"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/host"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/jobcenter"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/logs"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/notifications"
	sitesmod "github.com/Kobayashi-classmate/Cairn/internal/modules/sites"
	softwaremod "github.com/Kobayashi-classmate/Cairn/internal/modules/software"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/sshmod"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/system"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/terminal"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/users"
	"github.com/Kobayashi-classmate/Cairn/internal/notify"
	"github.com/Kobayashi-classmate/Cairn/internal/platform"
	"github.com/Kobayashi-classmate/Cairn/internal/secrets"
	"github.com/Kobayashi-classmate/Cairn/internal/secset"
	"github.com/Kobayashi-classmate/Cairn/internal/store"
	"github.com/Kobayashi-classmate/Cairn/internal/tlsutil"
	"github.com/Kobayashi-classmate/Cairn/internal/ui"
)

func main() {
	cfgPath := flag.String("config", envOr("CAIRN_CONFIG", config.DefaultPath), "configuration file")
	flag.Parse()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(*cfgPath, log); err != nil {
		log.Error("cairn-web stopped", "err", err)
		os.Exit(1)
	}
}

func run(cfgPath string, log *slog.Logger) error {
	if os.Geteuid() == 0 && os.Getenv("CAIRN_ALLOW_ROOT") != "1" {
		return errors.New("refusing to run as root: cairn-web must run as the unprivileged cairn user")
	}
	cfg, err := config.Load(cfgPath)
	if errors.Is(err, fs.ErrNotExist) {
		log.Warn("configuration file not found, using defaults", "path", cfgPath)
	} else if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := os.MkdirAll(cfg.Paths.DataDir, 0o700); err != nil {
		return err
	}
	db, err := store.Open(filepath.Join(cfg.Paths.DataDir, "cairn.db"))
	if err != nil {
		return err
	}
	defer db.Close()
	if err := store.Migrate(ctx, db); err != nil {
		return err
	}
	tlsHolder, err := tlsutil.NewHolder(tlsutil.Dir(cfg.Paths.DataDir), tlsutil.AccessAddress(cfg.Server.Listen), log)
	if err != nil {
		return err
	}
	// Reached through an SSH tunnel, the panel's address is localhost: its
	// self-signed certificate follows the scope in force (a switch only
	// counts once confirmed, which restarts this process).
	if changed, err := tlsHolder.FollowListenScope(cfg.Server.Scope() == config.ListenScopeLocal); err != nil {
		log.Warn("the self-signed certificate was not made for where the panel listens", "scope", cfg.Server.Scope(), "err", err)
	} else if changed {
		log.Info("made a new self-signed certificate for where the panel listens", "scope", cfg.Server.Scope())
	}
	box, err := secrets.LoadOrCreate(cfg.Paths.DataDir)
	if err != nil {
		return err
	}

	collector := metrics.NewCollector(5*time.Second, 720, log)
	go collector.Run(ctx)

	helper := helperapi.NewClient(cfg.Paths.HelperSocket)
	pingHelper(ctx, helper, log)
	go guardPanel(ctx, helper, log)

	messages, err := i18n.NewCatalog()
	if err != nil {
		return err
	}
	software, err := catalog.Load()
	if err != nil {
		return err
	}
	bus := &events.Bus{}
	notifyStore := &notify.Store{DB: db, Box: box}
	notifier := notify.New(notifyStore, messages, log)
	bus.Subscribe(notifier.Handle)

	jobManager := &jobs.Manager{DB: db, Dir: filepath.Join(cfg.Paths.DataDir, "jobs"), Helper: helper, Events: bus, Log: log}
	if err := jobManager.Init(ctx); err != nil {
		return err
	}
	go jobManager.RunPruner(ctx)

	// The panel's settings come first: the security settings among them
	// give the session lifetimes every module that checks sessions uses.
	settings := core.NewSettings(cfg.UI.DefaultLocale)
	if err := settings.LoadBranding(ctx, db, filepath.Join(cfg.Paths.DataDir, "branding"), log); err != nil {
		return err
	}
	if err := settings.LoadSecurity(ctx, db, log); err != nil {
		return err
	}
	// The accounts follow the two-step sign-in requirement as it is now,
	// and whenever it changes.
	if err := settings.FollowSecondFactor(ctx, db, log); err != nil {
		return err
	}
	// What cairn security defaults changed in the database reaches the
	// running panel with the next read.
	go settings.WatchSecurity(ctx, db, secset.Reload, bus, log)

	plat := detectPlatform(log)
	cloudMod := &cloudsvc.Module{
		DB: db, Helper: helper, Events: bus, Settings: cloudsvc.NewSettings(cfg.Cloud), Log: log,
		Version: buildinfo.Version, Family: plat.family, Format: plat.format, Arch: runtime.GOARCH,
	}
	go cloudMod.Run(ctx)

	certsMod := &certsmod.Module{Jobs: jobManager, Helper: helper, DB: db, Box: box, Events: bus, TLS: tlsHolder, Log: log}
	go certsMod.Run(ctx)
	filesMod := &files.Module{Jobs: jobManager, Helper: helper, DB: db, Log: log, DataDir: cfg.Paths.DataDir}
	go filesMod.Run(ctx)
	termMod := &terminal.Module{Helper: helper, DB: db, Log: log, Lifetimes: settings.Lifetimes, Blocked: settings.SecondFactorBlocked(db)}
	go termMod.Run(ctx)
	dockerMod := &dockermod.Module{Jobs: jobManager, Helper: helper, DB: db, Log: log, Lifetimes: settings.Lifetimes, Blocked: settings.SecondFactorBlocked(db)}
	go dockerMod.Run(ctx)
	cronMod := &cron.Module{Jobs: jobManager, Helper: helper, DB: db, Events: bus, Log: log}
	if err := cronMod.Recover(ctx); err != nil {
		log.Warn("recovering interrupted task changes failed", "err", err)
	}
	go cronMod.Run(ctx)
	backupsMod := &backups.Module{Jobs: jobManager, Helper: helper, DB: db, Box: box, Events: bus, Log: log, DataDir: cfg.Paths.DataDir}
	go backupsMod.Run(ctx)
	registry := module.NewRegistry(db)
	sitesMod := &sitesmod.Module{Catalog: software, Jobs: jobManager, Helper: helper, DB: db, Events: bus, Log: log, PanelPort: panelPort(cfg.Server.Listen),
		Certs: certsMod, Backups: backupsMod, Modules: registry}
	if err := sitesMod.Recover(ctx); err != nil {
		log.Warn("recovering interrupted site changes failed", "err", err)
	}
	go sitesMod.Run(ctx)
	firewallMod := &firewall.Module{Jobs: jobManager, Helper: helper, DB: db, Events: bus, Log: log}
	go firewallMod.Run(ctx)
	sshMod := &sshmod.Module{Jobs: jobManager, Helper: helper, DB: db, Events: bus, Log: log}
	go sshMod.Run(ctx)
	// Intrusion prevention: watches the guard, and keeps the address of an
	// administrator at work out of its bans (through the authenticator and
	// after a sign-in, below).
	// Reached through SSH tunnels (scope local, or a switch to it waiting;
	// a switch restarts this process), every administrator is 127.0.0.1:
	// the address throttle leaves loopback alone, and intrusion prevention
	// exempts the tunnels' clients from the SSH bans instead of the
	// administrator's address from the panel's.
	core.SetTunnelScope(cfg.Server.Scope() == config.ListenScopeLocal || cfg.Server.ListenPending == config.ListenScopeLocal)
	guardMod := &guardmod.Module{Helper: helper, DB: db, Events: bus, Log: log, Modules: registry, TunnelScope: core.TunnelScope}
	// The trusted proxies are never banned: the helper hears of them at
	// the first check and of every change at once.
	guardMod.Proxies = func() []string { return settings.Security().List(secset.TrustedProxies) }
	settings.Security().OnChange(func(changes []secset.Change) {
		for _, c := range changes {
			if c.Key == secset.TrustedProxies {
				guardMod.ProxiesChanged()
				return
			}
		}
	})

	// Messages start with the panel's title; the notifier sends nothing
	// before it runs, and queued events wait in the outbox.
	notifier.Panel = func() string { return settings.Branding().Title }
	go notifier.Run(ctx)
	authenticate := core.Authenticator(db, settings)
	// The secret entry path: without it, only API tokens get past the
	// gate; behind it, Basic Auth when it is on. The gate follows the
	// config file, so that cairn reset-entry, cairn entry-hours and cairn
	// basic-auth off take effect without a restart.
	gate := entry.New(box.MACKey(entry.MACPurpose), cfg.Security.Entry, func(r *http.Request) bool {
		p, err := authenticate(r)
		return err == nil && p.IsToken()
	})
	gate.SetHours(cfg.Security.EntryHours)
	// Only what passes the gate, or knows the entry, carries the panel's
	// headers; the rest gets the answer the security settings choose,
	// read anew for every request.
	gate.SetHeaders(api.SetSecurityHeaders)
	gate.SetLogger(log)
	gate.SetUnentered(func() string { return settings.Security().String(secset.UnenteredResponse) })
	gate.SetBasic(entry.Basic{User: cfg.Security.BasicAuthUser, Hash: cfg.Security.BasicAuthHash})
	// Intrusion prevention's bans of the panel, for clients behind a
	// trusted proxy: their packets come from the proxy, never banned.
	gate.SetRefuse(guardMod.Refuses)
	go gate.Watch(ctx, cfgPath, 2*time.Second, log)
	router := api.NewRouter(guardMod.Authenticator(authenticate), log)
	// Administrators can turn re-authentication for sensitive operations
	// off; the router asks the cached switch on every step-up route.
	router.SetStepUpRequired(settings.StepUpRequired)
	coreMod := &core.Module{DB: db, Settings: settings, Helper: helper, Box: box, Events: bus, Log: log, Modules: registry, Entry: gate,
		SignedIn: guardMod.SignedIn, TLS: tlsHolder}
	// Basic Auth's credentials are checked like a sign-in: throttled,
	// logged for fail2ban, counted toward lockout notices.
	gate.SetBasicCheck(coreMod.CheckBasic)
	// A move of the panel's port that was not confirmed in time restarts
	// this process on the old port: it is reported from here.
	go coreMod.RunPanelPort(ctx)
	registry.Add(
		coreMod,
		&system.Module{Metrics: collector},
		&softwaremod.Module{Catalog: software, Jobs: jobManager, Helper: helper, DB: db, Log: log, Release: plat.release, Chain: plat.chain, Arch: runtime.GOARCH},
		sitesMod,
		certsMod,
		&databases.Module{Jobs: jobManager, Helper: helper, DB: db, Box: box, Log: log, DataDir: cfg.Paths.DataDir,
			Backups: backupsMod, Modules: registry},
		dockerMod,
		filesMod,
		termMod,
		cronMod,
		backupsMod,
		&logs.Module{Helper: helper, Log: log},
		firewallMod,
		guardMod,
		sshMod,
		&host.Module{Jobs: jobManager, Helper: helper, DB: db, Log: log},
		&jobcenter.Module{Jobs: jobManager, DB: db, Log: log},
		&users.Module{DB: db, Events: bus, Log: log, Revokers: []users.Revoker{termMod, dockerMod}, Accounts: settings.Accounts},
		&auditlog.Module{DB: db},
		&notifications.Module{DB: db, Store: notifyStore, Notifier: notifier, Log: log},
		cloudMod,
	)
	if err := registry.Load(ctx); err != nil {
		return err
	}
	// It asks the registry whether it is on.
	go guardMod.Run(ctx)
	registry.Mount(router)
	router.Handle("GET /api/v1/openapi.json", router.ServeOpenAPI("Cairn API", buildinfo.Version),
		api.Require(authz.Self), api.Doc("meta", "This OpenAPI document"))

	mux := http.NewServeMux()
	mux.Handle("/api/", router)
	// The page carries the panel's tab title and icon from the start.
	mux.Handle("/", ui.Handler(func() ui.Brand {
		b := settings.Branding()
		return ui.Brand{Title: b.TabTitle, Icon: b.Logo}
	}))

	srv := &http.Server{
		Addr: cfg.Server.Listen,
		// The client resolver, Recover and the gate, in the order the
		// tests use too (core.Chain): an answer to a request that has not
		// come through the entry has nothing of the panel's.
		// No probe lines for the addresses administrators work from.
		Handler:           core.Chain(settings.Clients(), gate, log, mux, core.QuietProbes(guardMod.QuietProbe)),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		ConnContext:       api.ConnContext,
		// The lowest TLS version is a security setting, read at every
		// handshake.
		TLSConfig: panelTLS(tlsHolder.GetCertificate, func() string { return settings.Security().String(secset.TLSMinVersion) }),
		ErrorLog:  slog.NewLogLogger(log.Handler(), slog.LevelWarn),
		// "OPTIONS *" goes to the gate like every other request, not to
		// net/http's own answer (200, no body), which a Go server alone
		// gives.
		DisableGeneralOptionsHandler: true,
	}

	go purgeSessions(ctx, db, settings.Lifetimes, log)
	// The database stays open until the requests in flight have ended:
	// ListenAndServeTLS returns as soon as Shutdown begins, and the deferred
	// Close would cut off what they still write (an update request records
	// who asked for it right before the update stops this service).
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()

	// As ListenAndServeTLS, on every address the listen scope gives.
	listeners, err := listenPanel(cfg.Server, log)
	if err != nil {
		return err
	}
	addrs := make([]string, len(listeners))
	netAddrs := make([]net.Addr, len(listeners))
	for i, ln := range listeners {
		addrs[i], netAddrs[i] = ln.Addr().String(), ln.Addr()
	}
	// What the status and the check-up report: these listeners, not the
	// configuration.
	coreMod.SetListening(netAddrs)
	log.Info("cairn-web listening", "addr", addrs, "scope", cfg.Server.Scope(), "pending", cfg.Server.ListenPending, "version", buildinfo.Version)
	err = serveTLS(srv, listeners)
	if errors.Is(err, http.ErrServerClosed) {
		<-stopped
		return nil
	}
	return err
}

func pingHelper(ctx context.Context, h *helperapi.Client, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var pong helperapi.PingResponse
	if err := h.Call(ctx, helperapi.ActionPing, helperapi.Caller{Source: "web"}, nil, &pong); err != nil {
		log.Warn("root helper is not reachable; privileged features will fail until it is", "err", err)
		return
	}
	log.Info("root helper reachable", "version", pong.Version)
}

// guardPanel has the helper bring the port guard up to date now that this
// process runs: the guard's rule for the panel's port follows where systemd
// runs cairn-web (its slice made anew, or the unit put elsewhere), so that
// it never keeps the panel itself out for longer than this takes. The
// helper does it as an operation; nothing waits for it.
func guardPanel(ctx context.Context, h *helperapi.Client, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var ref helperapi.OpRef
	if err := h.Call(ctx, helperapi.ActionPanelGuard, helperapi.Caller{Source: "web"}, nil, &ref); err != nil {
		log.Warn("the port guard was not brought up to date for the panel", "err", err)
	}
}

type platformInfo struct {
	release string   // profile name, such as "debian-13"
	chain   []string // profile chain for the software catalog
	family  string   // debian | el
	format  string   // package format for updates: deb | rpm
}

// detectPlatform describes the running system; everything is empty on
// unsupported platforms, which disables updates and software installation.
func detectPlatform(log *slog.Logger) platformInfo {
	p, _, err := platform.Detect()
	if err != nil {
		log.Warn("platform detection failed; online update and software installation disabled", "err", err)
		return platformInfo{}
	}
	info := platformInfo{release: p.Name, family: p.Family}
	switch p.Family {
	case "debian":
		info.format = "deb"
	case "el":
		info.format = "rpm"
	}
	if info.chain, err = platform.Chain(p.Name); err != nil {
		log.Warn("platform profile chain unavailable", "err", err)
		info.release = ""
	}
	return info
}

// purgeSessions deletes expired sessions once an hour, by the lifetimes
// in force then.
func purgeSessions(ctx context.Context, db *sql.DB, lifetimes func() auth.Lifetimes, log *slog.Logger) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := auth.PurgeExpired(ctx, db, lifetimes()); err != nil {
				log.Warn("purging expired sessions failed", "err", err)
			}
		}
	}
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// panelPort returns the port of the panel's listen address, or 0.
func panelPort(listen string) int {
	_, p, err := net.SplitHostPort(listen)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(p)
	return n
}
