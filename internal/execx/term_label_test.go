// SPDX-License-Identifier: AGPL-3.0-only

package execx

import (
	"errors"
	"os"
	"testing"
)

// A pty with the generic devpts_t gets the type of a user's terminal; any
// other label, or none, is left alone.
func TestUserPTYLabel(t *testing.T) {
	for in, want := range map[string]string{
		"system_u:object_r:devpts_t:s0":             "system_u:object_r:user_devpts_t:s0",
		"system_u:object_r:devpts_t:s0\x00":         "system_u:object_r:user_devpts_t:s0",
		"system_u:object_r:devpts_t:s0-s0:c0.c1023": "system_u:object_r:user_devpts_t:s0-s0:c0.c1023",
		"unconfined_u:object_r:user_devpts_t:s0":    "",
		"system_u:object_r:unconfined_devpts_t:s0":  "",
		"":         "",
		"devpts_t": "",
	} {
		if got := userPTYLabel(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// preparePTY relabels the terminal under SELinux, and goes on without it.
func TestPreparePTYRelabels(t *testing.T) {
	if _, err := os.Stat("/dev/ptmx"); err != nil {
		t.Skip("no /dev/ptmx")
	}
	sh := "/bin/sh"
	if !listedShell(sh) {
		t.Skip("/bin/sh is not in /etc/shells")
	}
	oldGet, oldSet := ptyLabel, setPTYLabel
	t.Cleanup(func() { ptyLabel, setPTYLabel = oldGet, oldSet })
	var set []string
	setPTYLabel = func(_ *os.File, l string) error { set = append(set, l); return nil }

	open := func() {
		t.Helper()
		m, s, err := preparePTY(Terminal{Shell: sh, Uid: uint32(os.Getuid()), TTYGroup: os.Getgid(), Cols: 80, Rows: 24})
		if err != nil {
			t.Fatal(err)
		}
		_ = m.Close()
		_ = s.Close()
	}
	ptyLabel = func(*os.File) (string, error) { return "system_u:object_r:devpts_t:s0", nil }
	open()
	if len(set) != 1 || set[0] != "system_u:object_r:user_devpts_t:s0" {
		t.Fatalf("labels set: %q", set)
	}
	// Without SELinux there is no label to read: nothing is set.
	set = nil
	ptyLabel = func(*os.File) (string, error) { return "", errors.New("no data available") }
	open()
	if len(set) != 0 {
		t.Fatalf("labels set without SELinux: %q", set)
	}
}
