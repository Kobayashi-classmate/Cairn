// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

func TestSSHConfigLine(t *testing.T) {
	for line, want := range map[string]string{
		"":                                "",
		"   # PasswordAuthentication yes": "",
		"PasswordAuthentication yes":      "passwordauthentication [yes]",
		"\tpasswordauthentication=yes":    "passwordauthentication [yes]",
		"KbdInteractiveAuthentication = yes  # x":  "kbdinteractiveauthentication [yes]",
		"Match User deploy,ops Address 10.0.0.0/8": "match [User deploy,ops Address 10.0.0.0/8]",
		`Include "/etc/ssh/a.conf" b.conf`:         "include [/etc/ssh/a.conf b.conf]",
		"Match all":                                "match [all]",
		"UsePAM":                                   "usepam []",
	} {
		key, args := sshConfigLine(line)
		got := ""
		if key != "" {
			got = key + " [" + strings.Join(args, " ") + "]"
		}
		if got != want {
			t.Errorf("%q: %q, want %q", line, got, want)
		}
	}
}

// Keyboard-interactive with PAM asks for the password: the status counts it
// as password sign-in, and turning passwords off checks it went too.
func TestSSHPasswordsCountKeyboardInteractive(t *testing.T) {
	s, _ := newTestSSH(t)
	ctx := context.Background()
	// Somebody can still log in (a CA's keys), so passwords may go off.
	writeSystemFile(t, s.Root, sshMainConfig, "Include /etc/ssh/sshd_config.d/*.conf\nUsePAM yes\nTrustedUserCAKeys /etc/ssh/ca.pub\n")
	// Read before the panel's drop-in (0- sorts before 00-).
	vendor := "/etc/ssh/sshd_config.d/0-vendor.conf"
	writeSystemFile(t, s.Root, vendor, "KbdInteractiveAuthentication yes\n")
	if st := s.Status(ctx); !st.PasswordAuthentication {
		t.Fatalf("keyboard-interactive with PAM not counted: %+v", st)
	}
	_, err := s.settings(ctx, helperapi.Caller{}, helperapi.SSHSettingsRequest{PermitRootLogin: helperapi.RootLoginKeysOnly}, io.Discard)
	he, ok := helperapi.AsError(err)
	if !ok || he.Code != helperapi.CodeSSHConflict || he.Params["key"] != "KbdInteractiveAuthentication" || he.Params["file"] != vendor {
		t.Fatalf("passwords off while keyboard-interactive asks for them: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.Root, sshDropIn)); !os.IsNotExist(err) {
		t.Fatalf("the drop-in stayed after the conflict: %v", err)
	}

	// Without the vendor's file the drop-in turns both off.
	if err := os.Remove(filepath.Join(s.Root, vendor)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.settings(ctx, helperapi.Caller{}, helperapi.SSHSettingsRequest{PermitRootLogin: helperapi.RootLoginKeysOnly}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if st := s.Status(ctx); st.PasswordAuthentication {
		t.Fatalf("still on after turning passwords off: %+v", st)
	}

	// Without PAM, keyboard-interactive asks for no password.
	writeSystemFile(t, s.Root, sshMainConfig, "Include /etc/ssh/sshd_config.d/*.conf\nUsePAM no\n")
	writeSystemFile(t, s.Root, vendor, "KbdInteractiveAuthentication yes\n")
	if st := s.Status(ctx); st.PasswordAuthentication {
		t.Fatalf("keyboard-interactive without PAM counted: %+v", st)
	}
}

// Without an Include of sshd_config.d before the first Match block, the
// drop-in would not count: the error says so (not that Include is set
// somewhere).
func TestSSHNoInclude(t *testing.T) {
	s, _ := newTestSSH(t)
	ctx := context.Background()
	for _, main := range []string{
		"PasswordAuthentication yes\n",
		"Match User deploy\n\tX11Forwarding no\nInclude /etc/ssh/sshd_config.d/*.conf\n",
	} {
		writeSystemFile(t, s.Root, sshMainConfig, main)
		_, err := s.settings(ctx, helperapi.Caller{}, helperapi.SSHSettingsRequest{PasswordAuthentication: true, PermitRootLogin: "no"}, io.Discard)
		he, ok := helperapi.AsError(err)
		if !ok || he.Code != helperapi.CodeSSHNoInclude || he.Params["file"] != sshMainConfig {
			t.Fatalf("%q: %v", main, err)
		}
	}
}

// Match blocks that let passwords in are found in the files sshd reads,
// through its Include lines; sshd -T does not show them.
func TestSSHPasswordMatches(t *testing.T) {
	s, _ := newTestSSH(t)
	ctx := context.Background()
	main := "Include /etc/ssh/sshd_config.d/*.conf\n" +
		// After cloud-init's "no": not in effect, and in no Match block.
		"PasswordAuthentication yes\n" +
		"UsePAM yes\nTrustedUserCAKeys /etc/ssh/ca.pub\n" +
		"Match User deploy\n\tPasswordAuthentication yes\n" +
		"Match Address 10.0.0.0/8\n\tPasswordAuthentication no\n" +
		"Match Group admins # the admins\n\tKbdInteractiveAuthentication=yes\n" +
		"Match all\n\tInclude match.d/*.conf\n"
	writeSystemFile(t, s.Root, sshMainConfig, main)
	writeSystemFile(t, s.Root, "/etc/ssh/match.d/a.conf", "ChallengeResponseAuthentication yes\n")
	// A block started in an included file ends with it.
	writeSystemFile(t, s.Root, "/etc/ssh/sshd_config.d/10-port.conf", "Match LocalPort 2222\nPasswordAuthentication yes\n")
	// A file that includes itself is followed only so far.
	writeSystemFile(t, s.Root, "/etc/ssh/sshd_config.d/30-loop.conf", "Include /etc/ssh/sshd_config.d/30-loop.conf\n")

	st := s.Status(ctx)
	want := []helperapi.SSHPasswordMatch{
		{File: "/etc/ssh/sshd_config.d/10-port.conf", Criteria: "LocalPort 2222"},
		{File: sshMainConfig, Criteria: "User deploy"},
		{File: sshMainConfig, Criteria: "Group admins"},
		{File: sshMainConfig, Criteria: "all"},
	}
	if st.PasswordAuthentication || !reflect.DeepEqual(st.PasswordMatches, want) {
		t.Fatalf("passwords %v, matches %+v", st.PasswordAuthentication, st.PasswordMatches)
	}
	// Without PAM keyboard-interactive asks for no password.
	writeSystemFile(t, s.Root, sshMainConfig, strings.Replace(main, "UsePAM yes", "UsePAM no", 1))
	if st := s.Status(ctx); !reflect.DeepEqual(st.PasswordMatches, want[:2]) {
		t.Fatalf("without PAM: %+v", st.PasswordMatches)
	}

	// Turning passwords off goes through; the job's log names the blocks.
	var log bytes.Buffer
	if _, err := s.settings(ctx, helperapi.Caller{}, helperapi.SSHSettingsRequest{PermitRootLogin: "no"}, &log); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), `"Match User deploy" in /etc/ssh/sshd_config still lets`) {
		t.Fatalf("log:\n%s", log.String())
	}

	// With passwords on for everyone there is nothing to point out.
	writeSystemFile(t, s.Root, sshDropIn, "PasswordAuthentication yes\n")
	if st := s.Status(ctx); !st.PasswordAuthentication || len(st.PasswordMatches) != 0 {
		t.Fatalf("passwords on: %+v", st)
	}
}
