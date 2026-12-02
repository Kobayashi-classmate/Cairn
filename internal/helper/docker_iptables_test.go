// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/execx"
)

// On a host, the module tree the helper's sandbox hides is looked at by
// modinfo in a unit of its own.
func TestDockerIptablesCompatUnit(t *testing.T) {
	if _, err := os.Stat("/sys/module/xt_addrtype"); err == nil {
		t.Skip("xt_addrtype is loaded on this machine")
	}
	oldRun, oldSystemd := dbRun, systemdRunning
	t.Cleanup(func() { dbRun, systemdRunning = oldRun, oldSystemd })
	systemdRunning = func() bool { return true }
	var args []string
	var result error
	dbRun = func(_ context.Context, c execx.Cmd) (execx.Result, error) {
		args = append([]string{c.Name}, c.Args...)
		return execx.Result{}, result
	}
	d := &Docker{Log: slog.New(slog.DiscardHandler)}
	if !d.iptablesCompat(context.Background()) {
		t.Fatal("modinfo found it")
	}
	cmd := strings.Join(args, " ")
	if !strings.HasPrefix(cmd, "systemd-run ") || !strings.Contains(cmd, "--property=ProtectKernelModules=no") ||
		!strings.HasSuffix(cmd, "modinfo -F filename xt_addrtype") {
		t.Fatalf("command: %s", cmd)
	}
	result = &execx.ExitError{Name: "systemd-run", ExitCode: 1}
	if d.iptablesCompat(context.Background()) {
		t.Fatal("modinfo did not find it")
	}
	// Anything else cannot tell: Docker's default stays.
	result = &execx.ExitError{Name: "systemd-run", ExitCode: 127}
	if !d.iptablesCompat(context.Background()) {
		t.Fatal("unknown")
	}
}
