// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/execx"
)

// On a host, the module tree the helper's sandbox hides is looked at by
// modinfo in a unit of its own that can read it; only what modinfo says
// decides, since systemd-run exits 1 on its own failures too.
func TestDockerIptablesCompatUnit(t *testing.T) {
	modinfo := filepath.Join(t.TempDir(), "modinfo")
	if err := os.WriteFile(modinfo, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	oldRun, oldSystemd, oldPaths, oldLoaded := dbRun, systemdRunning, modinfoPaths, xtAddrtypeLoaded
	t.Cleanup(func() {
		dbRun, systemdRunning, modinfoPaths, xtAddrtypeLoaded = oldRun, oldSystemd, oldPaths, oldLoaded
	})
	xtAddrtypeLoaded = filepath.Join(t.TempDir(), "xt_addrtype")
	unitRetryWait = time.Millisecond
	systemdRunning = func() bool { return true }
	modinfoPaths = []string{filepath.Join(t.TempDir(), "none"), modinfo}
	var args []string
	var res execx.Result
	var result error
	dbRun = func(_ context.Context, c execx.Cmd) (execx.Result, error) {
		if c.Name != "systemd-run" {
			return execx.Result{}, nil // stopping the unit after a failure
		}
		args = append([]string{c.Name}, c.Args...)
		return res, result
	}
	d := &Docker{Log: slog.New(slog.DiscardHandler)}
	for _, tc := range []struct {
		name   string
		stdout string
		err    error
		want   bool
	}{
		{"a module", "/lib/modules/5.14.0-611.el9.x86_64/kernel/net/netfilter/xt_addrtype.ko.xz\n", nil, true},
		{"built in", "(builtin)\n", nil, true},
		{"not there", "", &execx.ExitError{Name: "systemd-run", ExitCode: 1, Stderr: "modinfo: ERROR: Module xt_addrtype not found.\n"}, false},
		// systemd-run's own failure, or a module tree that could not be
		// read: no answer, Docker's default stays.
		{"systemd-run failed", "", &execx.ExitError{Name: "systemd-run", ExitCode: 1, Stderr: "Failed to start transient service unit\n"}, true},
		{"no module tree", "", &execx.ExitError{Name: "systemd-run", ExitCode: 1,
			Stderr: "modinfo: ERROR: could not open moddep file '/lib/modules/x/modules.dep.bin'\nmodinfo: ERROR: Module xt_addrtype not found.\n"}, true},
	} {
		res, result = execx.Result{Stdout: []byte(tc.stdout)}, tc.err
		if got := d.iptablesCompat(context.Background()); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
	cmd := strings.Join(args, " ")
	if !strings.HasPrefix(cmd, "systemd-run ") || strings.Contains(cmd, "ProtectKernelModules") ||
		!strings.Contains(cmd, "--property=DynamicUser=yes") || !strings.HasSuffix(cmd, modinfo+" -F filename xt_addrtype") {
		t.Fatalf("command: %s", cmd)
	}
	// systemd reloading right after the packages: tried again.
	calls := 0
	dbRun = func(_ context.Context, c execx.Cmd) (execx.Result, error) {
		if c.Name != "systemd-run" {
			return execx.Result{}, nil
		}
		calls++
		if calls < 3 {
			return execx.Result{}, &execx.ExitError{Name: "systemd-run", ExitCode: 1, Stderr: "Failed to start transient service unit: Connection reset by peer\n"}
		}
		return execx.Result{}, &execx.ExitError{Name: "systemd-run", ExitCode: 1, Stderr: "modinfo: ERROR: Module xt_addrtype not found.\n"}
	}
	if d.iptablesCompat(context.Background()) || calls != 3 {
		t.Fatalf("after a reset: %d calls", calls)
	}
	// It gives up after a few: no answer.
	calls = -100
	if !d.iptablesCompat(context.Background()) || calls != -95 {
		t.Fatalf("giving up: %d", calls)
	}

	// No modinfo at all: no answer either.
	modinfoPaths = []string{filepath.Join(t.TempDir(), "none")}
	args = nil
	if !d.iptablesCompat(context.Background()) || args != nil {
		t.Fatalf("without modinfo: %v", args)
	}
}
