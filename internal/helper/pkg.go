// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/execx"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// CodePkgUnsupported means the system has no supported package manager.
const CodePkgUnsupported = "pkg.unsupported"

// pkgTimeout is the time limit of a command of an operation, and of a
// package manager command that only refreshes the indexes: either can stop
// at any point without harm.
const pkgTimeout = 30 * time.Minute

// pkgTransactionTimeout is the time limit of a package manager transaction
// (installing, upgrading or removing packages), long enough that only one
// that hangs reaches it: dpkg or rpm killed half-way leaves packages
// unpacked but not configured, and every later package operation fails
// until that is repaired (repairInterrupted). A slow download only takes
// long; a stalled one ends on apt's and dnf's own time limits.
const pkgTransactionTimeout = 24 * time.Hour

// pkgEnv is what the package manager gets on top of the fixed base
// environment, wherever it runs.
var pkgEnv = []string{"DEBIAN_FRONTEND=noninteractive"}

// pkgManagers are the commands runPackageManager runs: dpkg only to finish
// a transaction that was interrupted (repairInterrupted).
var pkgManagers = map[string]bool{"apt-get": true, "dnf": true, "dpkg": true}

// pkgSubcommand is the command a package manager command line runs
// ("install"), past the options before it ("-o Dir::Etc::SourceList=...").
func pkgSubcommand(args []string) string {
	if i := pkgSubcommandAt(args); i < len(args) {
		return args[i]
	}
	return ""
}

// pkgSubcommandAt is where pkgSubcommand is in args, len(args) when there
// is none.
func pkgSubcommandAt(args []string) int {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-o" || a == "-c": // apt's option and its value
			i++
		case strings.HasPrefix(a, "-"):
		default:
			return i
		}
	}
	return len(args)
}

// withPkgOptions returns a package manager command line with opts added
// right after its command ("install -y ..."), the options before the
// command (a private source configuration) kept in front.
func withPkgOptions(args []string, opts ...string) []string {
	i := pkgSubcommandAt(args)
	if i < len(args) {
		i++
	}
	return slices.Concat(args[:i], opts, args[i:])
}

// pkgRefresh reports a package manager command that only refreshes the
// indexes.
func pkgRefresh(name string, args []string) bool {
	sub := pkgSubcommand(args)
	return name == "apt-get" && sub == "update" || name == "dnf" && sub == "makecache"
}

// commandTimeout is the time limit of a command of an operation.
func commandTimeout(name string, args []string) time.Duration {
	if pkgManagers[name] && !pkgRefresh(name, args) {
		return pkgTransactionTimeout
	}
	return pkgTimeout
}

// runCommand runs a command for an operation, streaming its output into the
// operation log. Tests replace it; they must never run a package manager.
// The command runs in the helper's own unit and inherits its sandbox: the
// package manager goes through runPackageManager instead.
var runCommand = func(ctx context.Context, log io.Writer, name string, args ...string) error {
	_, _ = fmt.Fprintf(log, "$ %s %s\n", name, strings.Join(args, " "))
	_, err := execx.Run(ctx, execx.Cmd{
		Name: name, Args: args, Timeout: commandTimeout(name, args), Output: log, MaxOutput: 64 << 10,
		Env: pkgEnv,
	})
	return err
}

// runPackageManager runs apt-get or dnf for an operation, whenever it changes
// something: a transaction (install, upgrade, remove) or a refresh of the
// indexes. Under systemd that happens in a unit of its own (pkgunit.go) and
// never in the helper's, whose sandbox the package manager and every
// maintainer script would inherit: with /usr/lib/modules hidden, a kernel
// package cannot be unpacked and a rebuilt initramfs has no modules in it.
// Without systemd (containers) the helper has no sandbox and runs the
// command itself. Tests replace it; they must never run a package manager.
//
// A transaction first finishes one an earlier run left interrupted.
var runPackageManager = func(ctx context.Context, log io.Writer, name string, args ...string) error {
	if !pkgManagers[name] {
		return fmt.Errorf("%s is not a package manager", name)
	}
	if !pkgRefresh(name, args) {
		if err := repairInterrupted(ctx, log, name); err != nil {
			return err
		}
	}
	return runPkgCommand(ctx, log, name, args)
}

// runPkgCommand runs a package manager command where runPackageManager
// says, as it is.
func runPkgCommand(ctx context.Context, log io.Writer, name string, args []string) error {
	if !systemdRunning() {
		return runCommand(ctx, log, name, args...)
	}
	return runInPkgUnit(ctx, log, name, args)
}

// No transaction the panel runs to install or upgrade packages removes
// installed packages (the project owner's decision, 2026-12-02). Left to
// themselves, apt removes without asking an installed package that
// conflicts with one it installs (systemd-timesyncd removes chrony;
// MariaDB on Ubuntu 24.04 removes a MySQL client installed by hand), and
// dnf replaces an installed package that one it installs obsoletes
// (MariaDB 11.4 from MariaDB's repository replaces EL 9's mariadb client,
// mariadb-common and mariadb-connector-c). Every such transaction goes
// through runInstall, which refuses it before anything changes.

// pkgSimulate are the options that turn an install or upgrade into a
// simulation, which changes nothing; pkgConfirm those it runs with. apt's
// --no-remove makes it stop rather than remove anything should the
// simulation have missed it (the simulation failed, or the system
// changed in between). dnf has no such option: it removes nothing else
// without --allowerasing, which the panel never passes, but it replaces
// what a package it installs obsoletes.
var (
	pkgSimulate = map[string][]string{"apt-get": {"-s"}, "dnf": {"--assumeno"}}
	pkgConfirm  = map[string][]string{"apt-get": {"-y", "--no-remove"}, "dnf": {"-y"}}
)

// rpmArches are the architectures dnf writes after a package's name
// ("mariadb.x86_64").
var rpmArches = map[string]bool{"x86_64": true, "aarch64": true, "noarch": true, "i686": true, "ppc64le": true, "s390x": true}

// parseRemovals lists the installed packages a simulated transaction
// (name: apt-get or dnf) would remove: apt's "Remv chrony [4.3-2+deb12u3]"
// ("Purg" where removals purge), dnf's "     replacing  mariadb.x86_64
// 3:10.5.29-5.el9" under the package that obsoletes it (dnf 5 writes the
// architecture apart). dnf's "Removing:" section is not read: an upgrade
// removes the oldest kernel there once installonly_limit kernels are
// installed, which is how kernels are kept.
func parseRemovals(name, out string) []string {
	var gone []string
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		p := ""
		switch {
		case name == "apt-get" && (f[0] == "Remv" || f[0] == "Purg"):
			p = f[1]
		case name == "dnf" && f[0] == "replacing" && strings.HasPrefix(l, " "):
			p = f[1]
			if i := strings.LastIndex(p, "."); i > 0 && rpmArches[p[i+1:]] {
				p = p[:i]
			}
		}
		if p != "" && !slices.Contains(gone, p) {
			gone = append(gone, p)
		}
	}
	return gone
}

// pkgRemovals simulates an install or upgrade (name and args as it would
// run, without the option that confirms it) and lists the installed
// packages it would remove. Nothing is listed when the simulation fails:
// the transaction then fails the same way (and apt's --no-remove keeps
// it from removing anything all the same). dnf ends a simulation with
// "Operation aborted." and exit status 1, its transaction printed before.
func pkgRemovals(ctx context.Context, name string, args []string) []string {
	out, _ := queryCommand(ctx, name, withPkgOptions(args, pkgSimulate[name]...)...)
	return parseRemovals(name, out)
}

// runInstall runs a package manager transaction that installs or upgrades
// packages (name: apt-get or dnf; args: its command line without the
// option that confirms it, a private source configuration first) unless
// it would remove installed packages. what says in the log what is being
// installed ("Installing nginx 1.30"). A refused transaction is
// pkg.install_removes (param packages) and changed nothing; the log says
// which packages would have gone and that the administrator may remove
// them and try again. It also returns what the package manager printed
// (up to 1 MiB).
func runInstall(ctx context.Context, log io.Writer, name string, args []string, what string) (string, error) {
	return runTransaction(ctx, log, name, args, what, false)
}

// runSystemUpdate installs the system's updates the way runInstall does,
// except that on dnf it lets them replace packages: an upgrade removes
// nothing on dnf but what a new package obsoletes, which is how the
// distribution renames or splits its packages in a minor release. The
// administrator cannot remove such a package first, and refusing would
// hold back the security updates with it, so the log names the replaced
// packages and the update goes on. apt's updates are refused as by
// runInstall: apt upgrades nothing by removing a package it does not have
// to.
func runSystemUpdate(ctx context.Context, log io.Writer, name string, args []string, what string) (string, error) {
	return runTransaction(ctx, log, name, args, what, name == "dnf")
}

// runTransaction is runInstall, or runSystemUpdate with replace set.
func runTransaction(ctx context.Context, log io.Writer, name string, args []string, what string, replace bool) (string, error) {
	if gone := pkgRemovals(ctx, name, args); len(gone) > 0 {
		if !replace {
			return "", removalsRefused(log, what, gone)
		}
		_, _ = fmt.Fprintf(log, "The updates replace these installed packages, which new packages obsolete: %s.\n", strings.Join(gone, ", "))
	}
	var out strings.Builder
	err := runPackageManager(ctx, io.MultiWriter(log, &limitedBuilder{b: &out, max: 1 << 20}), name, withPkgOptions(args, pkgConfirm[name]...)...)
	if err != nil && name == "apt-get" {
		if gone, ok := aptRemoveStopped(out.String()); ok {
			return out.String(), removalsRefused(log, what, gone)
		}
	}
	return out.String(), err
}

// removalsRefused says in the log why a transaction did not run and
// returns its error.
func removalsRefused(log io.Writer, what string, gone []string) error {
	list := strings.Join(gone, ", ")
	if list == "" {
		list = "(listed above)"
	}
	_, _ = fmt.Fprintf(log, "%s would remove these installed packages: %s. Nothing was installed: the panel does not remove packages to install others. "+
		"If they are no longer needed, remove them yourself, then try again.\n", what, list)
	if len(gone) == 0 {
		return &helperapi.Error{Code: helperapi.CodePkgInstallRemoves}
	}
	return &helperapi.Error{Code: helperapi.CodePkgInstallRemoves, Params: map[string]any{"packages": strings.Join(gone, ", ")}}
}

// refusedRemovals reports an error of runInstall that refused a
// transaction because it would remove installed packages.
func refusedRemovals(err error) bool {
	var he *helperapi.Error
	return errors.As(err, &he) && he.Code == helperapi.CodePkgInstallRemoves
}

// How apt stops when --no-remove keeps it from removing packages, after
// listing them under aptRemovedHeader (checked on Debian 12 and 13; with
// -qq it prints the error only).
const (
	aptRemoveDisabled = "E: Packages need to be removed but remove is disabled."
	aptRemovedHeader  = "The following packages will be REMOVED:"
)

// aptRemoveStopped recognizes, in the output of an apt-get install that
// failed, that it stopped because it would have removed packages, and
// returns those it listed ("chrony*" when they would be purged).
func aptRemoveStopped(out string) ([]string, bool) {
	if !strings.Contains(out, aptRemoveDisabled) {
		return nil, false
	}
	var gone []string
	in := false
	for _, l := range strings.Split(out, "\n") {
		switch {
		case strings.TrimSpace(l) == aptRemovedHeader:
			in = true
		case in && strings.HasPrefix(l, " "):
			for _, p := range strings.Fields(l) {
				if p = strings.TrimSuffix(p, "*"); !slices.Contains(gone, p) {
					gone = append(gone, p)
				}
			}
		default:
			in = false
		}
	}
	return gone, true
}

// pkgLockRoot prefixes the paths of the package manager's lock files
// ("" means /; tests).
var pkgLockRoot = ""

// interruptedPkg looks for what an interrupted transaction left: what the
// package manager says about it ("" when nothing) and the command that
// finishes it. A transaction another process runs right now is not
// interrupted: its packages look the same until it ends, and it holds the
// locks. Tests replace it.
var interruptedPkg = func(ctx context.Context, manager string) (string, []string) {
	switch manager {
	case "apt-get":
		// The packages left unpacked, half-installed or half-configured
		// (dpkg exits 0 either way).
		if out, _ := queryCommand(ctx, "dpkg", "--audit"); strings.TrimSpace(out) != "" && !pkgLocked(pkgLockRoot, "apt") {
			return strings.TrimSpace(out), []string{"dpkg", "--configure", "-a"}
		}
	case "dnf":
		// "foo-1.2-1.el9.x86_64 is a duplicate with foo-1.1-3.el9.x86_64";
		// packages installed more than once on purpose (kernels) are not.
		if out, _ := queryCommand(ctx, "dnf", "-q", "check", "--duplicates"); strings.Contains(out, "is a duplicate with") && !pkgLocked(pkgLockRoot, "dnf") {
			return strings.TrimSpace(out), []string{"dnf", "remove", "--duplicates", "-y"}
		}
	}
	return "", nil
}

// repairInterrupted finishes what a package manager transaction left
// undone when it was killed or the machine went down half-way: otherwise
// apt refuses every transaction ("dpkg was interrupted, you must manually
// run 'dpkg --configure -a'"), and on dnf the packages of an unfinished
// upgrade stay installed twice. What it finds and does goes to the log.
func repairInterrupted(ctx context.Context, log io.Writer, manager string) error {
	found, repair := interruptedPkg(ctx, manager)
	if found == "" {
		return nil
	}
	_, _ = fmt.Fprintf(log, "An earlier package manager transaction did not finish:\n%s\nFinishing it first.\n", tailString(found, 2000))
	if err := runPkgCommand(ctx, log, repair[0], repair[1:]); err != nil {
		return &helperapi.Error{Code: helperapi.CodePkgRepairFailed, Params: map[string]any{"command": strings.Join(repair, " "), "detail": tailString(err.Error(), 300)}}
	}
	return nil
}

// RegisterPkg adds the package manager operations. manager is the platform
// profile's package manager (apt or dnf).
func RegisterPkg(r *Registry, o *Ops, manager string) {
	RegisterOp(r, o, helperapi.ActionPkgRefresh, OpSpec[helperapi.Empty]{
		Locks: func(helperapi.Empty) []string { return []string{LockPkg} },
		// Refreshing indexes can stop at any point without harm.
		CancelWhileRunning: true,
		Run: func(ctx context.Context, _ helperapi.Caller, _ helperapi.Empty, log io.Writer) (any, error) {
			switch manager {
			case "apt":
				return nil, runPackageManager(ctx, log, "apt-get", "update")
			case "dnf":
				return nil, runPackageManager(ctx, log, "dnf", "makecache", "--assumeyes")
			}
			return nil, &helperapi.Error{Code: CodePkgUnsupported}
		},
	})
}
