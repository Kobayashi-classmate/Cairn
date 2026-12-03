// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/guard"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/core"
)

// The lines the panel writes for failed sign-ins, as journald stores them
// from cairn-web's output, are what intrusion prevention reads: the two
// must keep to the same message and the same form.
func TestGuardReadsFailedSignIns(t *testing.T) {
	if core.FailedSignInMessage != guard.SignInFailedMessage {
		t.Fatalf("the panel logs %q, the guard looks for %q", core.FailedSignInMessage, guard.SignInFailedMessage)
	}
	e := newEnv(t)
	e.setupAdmin("admin")
	c := e.clientFrom("127.0.6.1")
	const wrong = "wrong password 1234"
	c.expect(c.login("admin", wrong), 401, "auth.invalid_credentials")
	c.expect(c.login(`x" remote=10.9.9.9 reason=code user=y`, wrong), 401, "auth.invalid_credentials")
	c.expect(c.login("admin remote=10.9.9.9", wrong), 401, "auth.invalid_credentials")
	c.expect(c.login("admin", wrong), 401, "auth.invalid_credentials")
	c.expect(c.login("admin", wrong), 401, "auth.invalid_credentials")
	c.expect(c.login("admin", pw), 429, "auth.rate_limited")

	type seen struct{ reason, user string }
	want := []seen{
		{"credentials", "admin"},
		{"credentials", `x" remote=10.9.9.9 reason=code user=y`},
		{"credentials", "admin remote=10.9.9.9"},
		{"credentials", "admin"},
		{"credentials", "admin"},
		{"locked", "admin"},
	}
	var got []seen
	at := time.Unix(1_800_000_000, 0)
	for line := range strings.SplitSeq(e.coreLog.String(), "\n") {
		if !strings.Contains(line, core.FailedSignInMessage) {
			continue
		}
		ev, ok := guard.Rules{}.Match(guard.Entry{Unit: guard.PanelUnit, UID: "998", Message: line, Time: at})
		if !ok {
			t.Fatalf("the guard does not read %q", line)
		}
		if ev.Source != guard.SourcePanel || !ev.Failure || ev.Addr != netip.MustParseAddr("127.0.6.1") || !ev.Time.Equal(at) {
			t.Errorf("%q read as %+v", line, ev)
		}
		got = append(got, seen{ev.Reason, ev.User})
	}
	if len(got) != len(want) {
		t.Fatalf("read %v, want %v\nlog:\n%s", got, want, e.coreLog.String())
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d read as %+v, want %+v", i, got[i], want[i])
		}
	}
}
