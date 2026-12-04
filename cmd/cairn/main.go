// SPDX-License-Identifier: AGPL-3.0-only

// Command cairn is the local administration tool. It must run on the server
// itself; when started as root it drops to the cairn account before touching
// the panel database, so files keep the right owner.
package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/audit"
	"github.com/Kobayashi-classmate/Cairn/internal/auth"
	"github.com/Kobayashi-classmate/Cairn/internal/buildinfo"
	"github.com/Kobayashi-classmate/Cairn/internal/config"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/i18n"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/core"
	"github.com/Kobayashi-classmate/Cairn/internal/secset"
	"github.com/Kobayashi-classmate/Cairn/internal/store"
	"github.com/Kobayashi-classmate/Cairn/internal/tlsutil"
)

const usage = `Usage: cairn <command> [flags]

Commands:
  version           print the version
  setup-link        print a one-time link for creating the administrator
  reset-password    reset a user's password and end their sessions (API tokens stay valid)
  reset-2fa         turn off a user's two-step sign-in (lost phone and codes)
  reset-panel-cert  serve the panel's self-signed certificate again (browsers refuse the one set;
                    --name NAME also makes a new one with that name)
  panel-url         print the panel's address, with its secret entry path
  reset-entry       give the panel a new random entry path (--off: remove it)
  entry-hours       set how many hours a browser keeps access through the entry path
  basic-auth        show whether browsers are asked for a Basic Auth user name and password
                    behind the entry path (status, the default), or stop asking them (off)
  guard             intrusion prevention: show whether it is on and the addresses it bans (status,
                    the default), lift bans (unban ADDRESS, unban --all) or switch it off (off)
  panel-listen      show where the panel listens (no argument), or switch it at once, without the
                    panel's confirmation: all (every address, as installed) or local (this machine
                    only, reached through an SSH tunnel)
  security          list the security settings (list, the default), or put them back to their
                    defaults (defaults [NAME...]: all, or the settings named) when a value keeps you out

Run "cairn <command> -h" for the flags of a command.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	var err error
	var app *cli
	switch cmd {
	case "version", "--version", "-v":
		fmt.Println(buildinfo.Version)
		return
	case "setup-link":
		var hint bool
		app, err = newCLI("setup-link", args, func(f *flag.FlagSet) {
			f.BoolVar(&hint, "hint", false, "only say how to get the link (no link is made); prints nothing once setup is done")
		})
		if err == nil {
			if hint {
				err = app.setupHint()
			} else {
				err = app.setupLink()
			}
		}
	case "reset-password":
		var username string
		app, err = newCLI("reset-password", args, func(f *flag.FlagSet) {
			f.StringVar(&username, "username", "", "user whose password is reset (optional if only one user exists)")
		})
		if err == nil {
			err = app.resetPassword(username)
		}
	case "reset-2fa":
		var username string
		app, err = newCLI("reset-2fa", args, func(f *flag.FlagSet) {
			f.StringVar(&username, "username", "", "user whose two-step sign-in is turned off (optional if only one user exists)")
		})
		if err == nil {
			err = app.reset2FA(username)
		}
	case "reset-panel-cert":
		var name string
		var renew bool
		app, err = newCLI("reset-panel-cert", args, func(f *flag.FlagSet) { nameFlag(f, &name, &renew) })
		if err == nil {
			err = app.resetPanelCert(name, renew)
		}
	case "panel-url":
		app, err = newCLI("panel-url", args, nil)
		if err == nil {
			err = app.panelURL()
		}
	case "reset-entry":
		var off bool
		app, err = newCLI("reset-entry", args, func(f *flag.FlagSet) {
			f.BoolVar(&off, "off", false, "remove the entry path: the panel answers at any address again")
		})
		if err == nil {
			err = app.resetEntry(off)
		}
	case "entry-hours":
		var hours int
		app, err = newCLI("entry-hours", args, func(f *flag.FlagSet) {
			f.IntVar(&hours, "hours", 0, fmt.Sprintf("hours (%d to %d) a browser keeps access after opening the entry path or signing in", config.EntryHoursMin, config.EntryHoursMax))
		})
		if err == nil {
			err = app.setEntryHours(hours)
		}
	case "basic-auth":
		// The action comes first: cairn basic-auth off [flags].
		action := "status"
		if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			action, args = args[0], args[1:]
		}
		if action != "status" && action != "off" {
			fmt.Fprint(os.Stderr, usage)
			os.Exit(2)
		}
		app, err = newCLI("basic-auth "+action, args, nil)
		if err == nil {
			if action == "off" {
				err = app.basicAuthOff()
			} else {
				app.basicAuthStatus()
			}
		}
	case "guard":
		// The action comes first, then for unban the address:
		// cairn guard unban ADDRESS [flags], cairn guard unban --all.
		var cmd guardCommand
		var rest []string
		cmd.action, cmd.address, rest = splitGuardArgs(args)
		if cmd.action != "status" && cmd.action != "unban" && cmd.action != "off" {
			fmt.Fprint(os.Stderr, usage)
			os.Exit(2)
		}
		var fset *flag.FlagSet
		app, err = newCLI("guard "+cmd.action, rest, func(f *flag.FlagSet) {
			fset = f
			if cmd.action == "unban" {
				f.BoolVar(&cmd.all, "all", false, "lift every ban")
			}
		})
		if err == nil {
			var ok bool
			if cmd, ok = checkGuardCommand(cmd, fset.Args()); !ok {
				fmt.Fprint(os.Stderr, usage)
				os.Exit(2)
			}
			err = app.guard(cmd)
		}
	case "panel-listen":
		// The scope comes first: cairn panel-listen [all|local] [flags].
		scope := ""
		if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			scope, args = args[0], args[1:]
		}
		if scope != "" && !helperapi.ValidPanelListenScope(scope) {
			fmt.Fprint(os.Stderr, usage)
			os.Exit(2)
		}
		var fset *flag.FlagSet
		app, err = newCLI("panel-listen", args, func(f *flag.FlagSet) { fset = f })
		if err == nil {
			if fset.NArg() > 0 {
				fmt.Fprint(os.Stderr, usage)
				os.Exit(2)
			}
			err = app.panelListen(scope)
		}
	case "security":
		// The action comes first, then for defaults the settings:
		// cairn security defaults [NAME...] [flags].
		action, names, rest := splitSecurityArgs(args)
		if (action != "list" && action != "defaults") || (action == "list" && len(names) > 0) {
			fmt.Fprint(os.Stderr, usage)
			os.Exit(2)
		}
		var fset *flag.FlagSet
		app, err = newCLI("security "+action, rest, func(f *flag.FlagSet) { fset = f })
		if err == nil {
			names = append(names, fset.Args()...)
			if action == "defaults" {
				err = app.securityDefaults(names)
			} else if len(names) > 0 {
				fmt.Fprint(os.Stderr, usage)
				os.Exit(2)
			} else {
				err = app.securityList()
			}
		}
	case "help", "-h", "--help":
		fmt.Print(usage)
		return
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		msg := err.Error()
		if app != nil {
			msg = app.t("cli.error", map[string]any{"Message": msg})
		}
		fmt.Fprintln(os.Stderr, msg)
		os.Exit(1)
	}
}

type cli struct {
	cfg     config.Config
	locale  string
	catalog *i18n.Catalog
	db      *sql.DB
}

func newCLI(name string, args []string, extra func(*flag.FlagSet)) (*cli, error) {
	fset := flag.NewFlagSet("cairn "+name, flag.ExitOnError)
	cfgPath := fset.String("config", config.DefaultPath, "configuration file")
	lang := fset.String("lang", "", "output language (en, zh-CN); default: $LANG, then the panel default")
	if extra != nil {
		extra(fset)
	}
	_ = fset.Parse(args)

	cfg, err := config.Load(*cfgPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	catalog, err := i18n.NewCatalog()
	if err != nil {
		return nil, err
	}
	c := &cli{cfg: cfg, catalog: catalog, locale: pickLocale(*lang, cfg.UI.DefaultLocale)}

	if err := dropPrivileges(); err != nil {
		return nil, err
	}
	c.db, err = store.Open(filepath.Join(cfg.Paths.DataDir, "cairn.db"))
	if err != nil {
		return nil, err
	}
	if err := store.Migrate(context.Background(), c.db); err != nil {
		return nil, err
	}
	return c, nil
}

// pickLocale applies the CLI precedence: --lang, then LC_ALL/LC_MESSAGES/LANG,
// then the panel default.
func pickLocale(flagLang, panelDefault string) string {
	for _, v := range []string{flagLang, os.Getenv("LC_ALL"), os.Getenv("LC_MESSAGES"), os.Getenv("LANG")} {
		if l, ok := i18n.Normalize(v); ok {
			return l
		}
	}
	if i18n.IsSupported(panelDefault) {
		return panelDefault
	}
	return i18n.Default
}

// dropPrivileges switches from root to the cairn account. Without root the
// command runs as the invoking user, who then needs access to the data dir.
func dropPrivileges() error {
	if os.Geteuid() != 0 {
		return nil
	}
	u, err := user.Lookup("cairn")
	if err != nil {
		return fmt.Errorf("the cairn system account does not exist: %w", err)
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return err
	}
	gid, err := strconv.Atoi(u.Gid)
	if err != nil {
		return err
	}
	if err := syscall.Setgroups([]int{gid}); err != nil {
		return err
	}
	if err := syscall.Setgid(gid); err != nil {
		return err
	}
	return syscall.Setuid(uid)
}

func (c *cli) t(id string, data map[string]any) string { return c.catalog.T(c.locale, id, data) }

// setupHint tells how to get the setup link, for the package's post-install
// script: the link itself would end up in the package manager's logs
// (/var/log/apt/term.log is readable by the adm group) while it is valid.
func (c *cli) setupHint() error {
	n, err := auth.CountUsers(context.Background(), c.db)
	if err != nil || n > 0 {
		return err
	}
	fmt.Println(c.t("cli.setup_link.hint", nil))
	return nil
}

func (c *cli) setupLink() error {
	ctx := context.Background()
	token, err := auth.CreateSetupToken(ctx, c.db, auth.SetupTokenTTL)
	if errors.Is(err, auth.ErrSetupDone) {
		fmt.Println(c.t("cli.setup_link.already_done", nil))
		return nil
	}
	if err != nil {
		return err
	}
	bases, err := c.panelBases()
	if err != nil {
		return err
	}
	fmt.Println(c.t("cli.setup_link.intro", map[string]any{"Minutes": int(auth.SetupTokenTTL.Minutes())}))
	fmt.Println()
	for _, b := range bases {
		// Through the entry path, when there is one: it lets the browser
		// in and keeps the token on the way to the setup page.
		if e := c.cfg.Security.Entry; e != "" {
			fmt.Printf("  %s/%s?token=%s\n", b, e, token)
		} else {
			fmt.Printf("  %s/setup?token=%s\n", b, token)
		}
	}
	fmt.Println()
	if c.cfg.Security.Entry != "" {
		fmt.Println(c.t("cli.setup_link.entry_note", nil))
	}
	fmt.Println(c.t("cli.setup_link.cert_note", nil))
	return nil
}

// panelBases are the panel's addresses on this machine, "https://host:port":
// each local address when it listens on all of them; localhost when it
// listens on this machine only (reached through an SSH tunnel).
func (c *cli) panelBases() ([]string, error) {
	host, port, err := net.SplitHostPort(c.cfg.Server.Listen)
	if err != nil {
		return nil, err
	}
	if c.cfg.Server.LocalOnly() {
		return []string{"https://" + net.JoinHostPort(tlsutil.LocalName, port)}, nil
	}
	var hosts []string
	if ip := net.ParseIP(host); ip == nil || ip.IsUnspecified() {
		for _, ip := range tlsutil.LocalIPs(false) {
			hosts = append(hosts, ip.String())
		}
	} else {
		hosts = append(hosts, host)
	}
	if len(hosts) == 0 {
		hosts = []string{"127.0.0.1"}
	}
	bases := make([]string, len(hosts))
	for i, h := range hosts {
		bases[i] = "https://" + net.JoinHostPort(h, port)
	}
	return bases, nil
}

// printPanelURLs prints the panel's addresses with the entry path; for a
// panel that listens on this machine only, the tunnel to open and the
// address to open through it.
func (c *cli) printPanelURLs() error {
	if c.cfg.Server.LocalOnly() {
		return c.printTunnel()
	}
	bases, err := c.panelBases()
	if err != nil {
		return err
	}
	fmt.Println()
	for _, b := range bases {
		fmt.Printf("  %s/%s\n", b, c.cfg.Security.Entry)
	}
	fmt.Println()
	return nil
}

// panelURL prints where the panel answers: the way back in for whoever
// lost the entry path, as root on the server.
func (c *cli) panelURL() error {
	fmt.Println(c.t("cli.panel_url.intro", nil))
	if err := c.printPanelURLs(); err != nil {
		return err
	}
	if c.cfg.Security.Entry == "" {
		fmt.Println(c.t("cli.panel_url.no_entry", nil))
	} else {
		fmt.Println(c.t("cli.panel_url.hours", map[string]any{"Hours": c.cfg.Security.EntryHours}))
	}
	if c.cfg.Security.BasicAuthOn() {
		fmt.Println(c.t("cli.panel_url.basic_auth", map[string]any{"User": c.cfg.Security.BasicAuthUser}))
	}
	return nil
}

// basicAuthStatus tells whether browsers are asked for Basic Auth's
// credentials, and for which user name: root on the server may know it.
func (c *cli) basicAuthStatus() {
	if c.cfg.Security.BasicAuthOn() {
		fmt.Println(c.t("cli.basic_auth.on", map[string]any{"User": c.cfg.Security.BasicAuthUser}))
		return
	}
	fmt.Println(c.t("cli.basic_auth.off_status", nil))
}

// basicAuthOff turns Basic Auth off through the helper, as the panel's
// settings do: the way back in for whoever lost its password, as root on
// the server. cairn-web follows the config file within seconds. The audit
// log records that it changed, never the user name.
func (c *cli) basicAuthOff() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	h := helperapi.NewClient(c.cfg.Paths.HelperSocket)
	if err := h.Call(ctx, helperapi.ActionSetBasicAuth, helperapi.Caller{Source: "cli"}, helperapi.SetBasicAuthRequest{}, nil); err != nil {
		return err
	}
	c.cfg.Security.BasicAuthUser, c.cfg.Security.BasicAuthHash = "", ""
	if err := audit.Record(ctx, c.db, audit.Entry{Action: "settings.basic_auth", Params: map[string]any{"enabled": false}, Result: "ok", Source: "cli"}); err != nil {
		return err
	}
	fmt.Println(c.t("cli.basic_auth.off", nil))
	return nil
}

// setEntryHours sets how long a browser keeps access once it opened the
// entry path, through the helper as the panel's settings do; cairn-web
// follows the config file within seconds.
func (c *cli) setEntryHours(hours int) error {
	if !config.ValidEntryHours(hours) {
		return errors.New(c.t("cli.entry_hours.invalid", map[string]any{"Min": config.EntryHoursMin, "Max": config.EntryHoursMax}))
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	h := helperapi.NewClient(c.cfg.Paths.HelperSocket)
	if err := h.Call(ctx, helperapi.ActionSetEntryHours, helperapi.Caller{Source: "cli"}, helperapi.SetEntryHoursRequest{Hours: hours}, nil); err != nil {
		return err
	}
	if err := audit.Record(ctx, c.db, audit.Entry{Action: "settings.entry_hours", Params: map[string]any{"hours": hours}, Result: "ok", Source: "cli"}); err != nil {
		return err
	}
	fmt.Println(c.t("cli.entry_hours.done", map[string]any{"Hours": hours}))
	return nil
}

// resetEntry gives the panel a new random entry path, or removes it, through
// the helper as the panel's settings do. cairn-web follows the config file
// within seconds: the old path and every browser's entry cookie stop
// working. The audit log records that it changed, never the path.
func (c *cli) resetEntry(off bool) error {
	next := ""
	if !off {
		var err error
		if next, err = config.RandomEntry(); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	h := helperapi.NewClient(c.cfg.Paths.HelperSocket)
	if err := h.Call(ctx, helperapi.ActionSetEntry, helperapi.Caller{Source: "cli"}, helperapi.SetEntryRequest{Entry: next}, nil); err != nil {
		return err
	}
	c.cfg.Security.Entry = next
	if err := audit.Record(ctx, c.db, audit.Entry{Action: "settings.entry", Params: map[string]any{"enabled": !off}, Result: "ok", Source: "cli"}); err != nil {
		return err
	}
	if off {
		fmt.Println(c.t("cli.reset_entry.off", nil))
	} else {
		fmt.Println(c.t("cli.reset_entry.done", nil))
	}
	if err := c.printPanelURLs(); err != nil {
		return err
	}
	fmt.Println(c.t("cli.reset_entry.note", nil))
	return nil
}

// pickUser resolves --username, defaulting to the only user if there is one.
func (c *cli) pickUser(ctx context.Context, username string) (*auth.User, error) {
	if username == "" {
		n, err := auth.CountUsers(ctx, c.db)
		if err != nil {
			return nil, err
		}
		if n != 1 {
			return nil, errors.New(c.t("cli.reset_password.need_username", nil))
		}
		if err := c.db.QueryRowContext(ctx, `SELECT username FROM users LIMIT 1`).Scan(&username); err != nil {
			return nil, err
		}
	}
	u, err := auth.UserByName(ctx, c.db, username)
	if errors.Is(err, auth.ErrNotFound) {
		return nil, errors.New(c.t("cli.reset_password.no_user", map[string]any{"Username": username}))
	}
	return u, err
}

func (c *cli) reset2FA(username string) error {
	ctx := context.Background()
	u, err := c.pickUser(ctx, username)
	if err != nil {
		return err
	}
	policy, err := c.accountPolicy(ctx)
	if err != nil {
		return err
	}
	if err := auth.DisableTOTP(ctx, c.db, u.ID); err != nil {
		return err
	}
	// Under a two-step sign-in requirement the account gets a new grace
	// period, so that an administrator who lost the device can sign in
	// and set up a new one.
	if err := auth.RestartSecondFactorGrace(ctx, c.db, policy.SecondFactor, u.ID, time.Now()); err != nil {
		return err
	}
	if err := auth.DeleteUserSessions(ctx, c.db, u.ID); err != nil {
		return err
	}
	if err := audit.Record(ctx, c.db, audit.Entry{UserID: u.ID, Username: u.Username, Action: "auth.reset_2fa", Result: "ok", Source: "cli"}); err != nil {
		return err
	}
	fmt.Println(c.t("cli.reset_2fa.done", map[string]any{"Username": u.Username}))
	fmt.Println(c.t("cli.reset_password.sessions_revoked", nil))
	return nil
}

// accountPolicy reads the account policy from the security settings as
// stored (a stored value that does not fit is ignored, as the panel does).
func (c *cli) accountPolicy(ctx context.Context) (auth.AccountPolicy, error) {
	reg := secset.Panel()
	if _, err := reg.Load(ctx, c.db); err != nil {
		return auth.AccountPolicy{}, err
	}
	return core.AccountPolicyOf(reg), nil
}

// resetPasswordLength is the length of a password reset-password makes:
// 20 characters, or the shortest the security settings allow if longer.
func resetPasswordLength(p auth.AccountPolicy) int { return max(20, p.MinPassword) }

// nameFlag registers reset-panel-cert's --name: given at all, even empty,
// it sets renew.
func nameFlag(f *flag.FlagSet, name *string, renew *bool) {
	f.Func("name", "also make a new self-signed certificate with this name, which later ones keep (empty: the host name); "+
		"browsers warn about it until it is trusted", func(s string) error {
		*name, *renew = s, true
		return nil
	})
}

// nameError words a refused certificate name for the console.
func (c *cli) nameError(err error) error {
	var ne *tlsutil.NameError
	if !errors.As(err, &ne) {
		return err
	}
	if ne.Rule == "max_length" {
		return errors.New(c.t("cli.reset_panel_cert.name_too_long", map[string]any{"Max": tlsutil.MaxNameLength}))
	}
	if ne.Rule == "cert_name" {
		return errors.New(c.t("cli.reset_panel_cert.name_host", nil))
	}
	return errors.New(c.t("cli.reset_panel_cert.name_printable", nil))
}

// colonHex writes a fingerprint the way browsers and openssl show it.
func colonHex(sum []byte) string {
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(parts, ":")
}

// resetPanelCert has the helper serve the panel's self-signed certificate
// again, as choosing it on the certificates page does: the way back for a
// panel whose certificate no browser takes. The panel picks it up within
// seconds, without a restart. With renew, the self-signed certificate is
// then made anew, named name (empty: the host name), in the panel's data
// directory as the panel's settings do; this command runs as the panel's
// account there, so the helper is not needed for it.
func (c *cli) resetPanelCert(name string, renew bool) error {
	if renew {
		var err error
		if name, err = tlsutil.CheckName(name); err != nil {
			return c.nameError(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	h := helperapi.NewClient(c.cfg.Paths.HelperSocket)
	caller := helperapi.Caller{Source: "cli"}
	var ref helperapi.OpRef
	if err := h.Call(ctx, helperapi.ActionPanelCert, caller, helperapi.PanelCertRequest{}, &ref); err != nil {
		return err
	}
	for {
		var res helperapi.OpGetResponse
		if err := h.Call(ctx, helperapi.ActionOpGet, caller, helperapi.OpGetRequest{ID: ref.ID}, &res); err != nil {
			return err
		}
		if helperapi.OpDone(res.Op.State) {
			if res.Op.State == helperapi.OpSucceeded {
				break
			}
			if res.Op.Error != nil {
				return res.Op.Error
			}
			return errors.New(string(res.Op.State))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	if err := audit.Record(ctx, c.db, audit.Entry{Action: "cert.panel", Params: map[string]any{"cert": ""}, Result: "ok", Source: "cli"}); err != nil {
		return err
	}
	if !renew {
		fmt.Println(c.t("cli.reset_panel_cert.done", nil))
		return nil
	}
	cert, err := tlsutil.RegenerateSelfSigned(tlsutil.Dir(c.cfg.Paths.DataDir), name, tlsutil.AccessAddress(c.cfg.Server.Listen), nil)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(cert.Raw)
	if err := audit.Record(ctx, c.db, audit.Entry{Action: "cert.panel_self_signed", Result: "ok", Source: "cli",
		Params: map[string]any{"name": cert.Subject.CommonName, "custom": name != "", "fingerprint": fmt.Sprintf("%x", sum)}}); err != nil {
		return err
	}
	fmt.Println(c.t("cli.reset_panel_cert.renewed", map[string]any{"Name": cert.Subject.CommonName, "Fingerprint": colonHex(sum[:])}))
	return nil
}

func (c *cli) resetPassword(username string) error {
	ctx := context.Background()
	u, err := c.pickUser(ctx, username)
	if err != nil {
		return err
	}
	policy, err := c.accountPolicy(ctx)
	if err != nil {
		return err
	}
	password, err := auth.RandomPassword(resetPasswordLength(policy))
	if err != nil {
		return err
	}
	if err := auth.SetPassword(ctx, c.db, u.ID, password); err != nil {
		return err
	}
	if err := auth.DeleteUserSessions(ctx, c.db, u.ID); err != nil {
		return err
	}
	if err := auth.ResetFailures(ctx, c.db, auth.UserKey(u.Username)); err != nil {
		return err
	}
	if err := audit.Record(ctx, c.db, audit.Entry{UserID: u.ID, Username: u.Username, Action: "auth.reset_password", Result: "ok", Source: "cli"}); err != nil {
		return err
	}
	fmt.Println(c.t("cli.reset_password.done", map[string]any{"Username": u.Username, "Password": password}))
	fmt.Println(c.t("cli.reset_password.sessions_revoked", nil))
	fmt.Println(c.t("cli.reset_password.tokens_kept", nil))
	return nil
}
