// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// On EL the RPM database tells whether the running kernel's packages have
// xt_addrtype: the helper's sandbox hides the module tree. EL 9 has it in
// kernel-modules-core; EL 10 only in kernel-modules-extra, which may be
// there for a newer kernel not yet booted.
func TestDockerIptablesCompatRPM(t *testing.T) {
	const running = "6.12.0-264.16.1.el10_3.x86_64"
	release := filepath.Join(t.TempDir(), "osrelease")
	if err := os.WriteFile(release, []byte(running+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldQuery, oldLoaded, oldRelease := queryCommand, xtAddrtypeLoaded, osReleasePath
	t.Cleanup(func() { queryCommand, xtAddrtypeLoaded, osReleasePath = oldQuery, oldLoaded, oldRelease })
	xtAddrtypeLoaded, osReleasePath = filepath.Join(t.TempDir(), "xt_addrtype"), release
	var known bool
	var providers string
	var calls []string
	queryCommand = func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		switch {
		case name == "rpm" && len(args) == 2 && args[1] == "kernel-core-"+running:
			if !known {
				return "package kernel-core-" + running + " is not installed\n", errors.New("exit status 1")
			}
			return "kernel-core-6.12.0-264.16.1.el10_3.x86_64\n", nil
		case name == "rpm" && args[len(args)-1] == "kmod(xt_addrtype.ko)":
			if providers == "" {
				return "no package provides kmod(xt_addrtype.ko)\n", errors.New("exit status 1")
			}
			return providers, nil
		}
		t.Fatalf("unexpected command %s %v", name, args)
		return "", nil
	}
	d := &Docker{Software: &Software{Manager: "dnf"}, Log: slog.New(slog.DiscardHandler)}
	for _, tc := range []struct {
		name      string
		known     bool
		providers string
		want      bool
	}{
		{"EL 9: in kernel-modules-core", true, "5.14.0-611.el9.x86_64\n" + running + "\n", true},
		{"EL 10: only for the kernel not yet booted", true, "6.12.0-264.22.1.el10_3.x86_64\n", false},
		{"EL 10: nowhere", true, "", false},
		{"a kernel the RPM database does not know", false, "", true},
	} {
		known, providers = tc.known, tc.providers
		if got, why := d.iptablesCompat(context.Background()); got != tc.want || why == "" {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
	// Loaded already: nothing to ask.
	if err := os.WriteFile(xtAddrtypeLoaded, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	calls = nil
	known, providers = true, ""
	if ok, _ := d.iptablesCompat(context.Background()); !ok || calls != nil {
		t.Fatalf("loaded: %v", calls)
	}
	// Debian and Ubuntu: their kernels have it; the RPM database is not
	// asked.
	if err := os.Remove(xtAddrtypeLoaded); err != nil {
		t.Fatal(err)
	}
	d.Software.Manager = "apt"
	if ok, _ := d.iptablesCompat(context.Background()); !ok || calls != nil {
		t.Fatalf("apt: %v", calls)
	}
}
