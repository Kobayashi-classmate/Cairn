// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The addresses cairn-web listens on, by scope and by the form of listen:
// a wildcard covers the loopback addresses itself, a specific address gets
// them beside it while a switch waits, and scope local is loopback only on
// listen's port, whatever its host.
func TestListenAddresses(t *testing.T) {
	req := func(a string) ListenAddress { return ListenAddress{Addr: a, Required: true} }
	opt := func(a string) ListenAddress { return ListenAddress{Addr: a} }
	loopback := []ListenAddress{req("127.0.0.1:28443"), opt("[::1]:28443")}
	for _, tc := range []struct {
		listen, scope, pending string
		want                   []ListenAddress
		local                  bool
		probe                  string
	}{
		{"0.0.0.0:28443", "", "", []ListenAddress{req("0.0.0.0:28443")}, false, "127.0.0.1:28443"},
		{"[::]:28443", "all", "", []ListenAddress{req("[::]:28443")}, false, "[::1]:28443"},
		{":28443", "", "", []ListenAddress{req(":28443")}, false, "127.0.0.1:28443"},
		{"203.0.113.5:28443", "", "", []ListenAddress{req("203.0.113.5:28443")}, false, "203.0.113.5:28443"},
		// A switch to local waits: as before, and loopback beside a
		// specific address.
		{"0.0.0.0:28443", "", "local", []ListenAddress{req("0.0.0.0:28443")}, false, "127.0.0.1:28443"},
		{"203.0.113.5:28443", "", "local", []ListenAddress{req("203.0.113.5:28443"), opt("127.0.0.1:28443"), opt("[::1]:28443")}, false,
			"127.0.0.1:28443"},
		{"[2001:db8::5]:28443", "", "local", []ListenAddress{req("[2001:db8::5]:28443"), opt("127.0.0.1:28443"), opt("[::1]:28443")}, false,
			"127.0.0.1:28443"},
		{"127.0.0.1:28443", "", "local", []ListenAddress{req("127.0.0.1:28443"), opt("[::1]:28443")}, false, "127.0.0.1:28443"},
		// Local: loopback only, whatever listen's host.
		{"0.0.0.0:28443", "local", "", loopback, true, "127.0.0.1:28443"},
		{"203.0.113.5:28443", "local", "", loopback, true, "127.0.0.1:28443"},
		// A switch back to all waits: listen as well.
		{"203.0.113.5:28443", "local", "all", []ListenAddress{req("203.0.113.5:28443"), opt("127.0.0.1:28443"), opt("[::1]:28443")}, false,
			"127.0.0.1:28443"},
		{"0.0.0.0:28443", "local", "all", []ListenAddress{req("0.0.0.0:28443")}, false, "127.0.0.1:28443"},
	} {
		s := Server{Listen: tc.listen, ListenScope: tc.scope, ListenPending: tc.pending}
		if got := s.ListenAddresses(); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%+v: %+v, want %+v", s, got, tc.want)
		}
		if s.LocalOnly() != tc.local {
			t.Errorf("%+v: local only %v", s, s.LocalOnly())
		}
		if got := s.LoopbackAddress(); got != tc.probe {
			t.Errorf("%+v: loopback address %q, want %q", s, got, tc.probe)
		}
	}
}

// The scope is written only when it is local, read back as written, and
// values that are not scopes, or a pending scope equal to the one in
// force, are refused.
func TestLoadSaveListenScope(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	c := Default()
	c.Server.Listen = "203.0.113.5:28443"
	c.Server.ListenScope = ListenScopeAll
	if err := Save(path, c, 0o600, -1, -1); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), "listen_scope") || strings.Contains(string(data), "listen_pending") {
		t.Fatalf("scope all written:\n%s", data)
	}
	c.Server.ListenPending = ListenScopeLocal
	if err := Save(path, c, 0o600, -1, -1); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil || got.Server.Scope() != ListenScopeAll || got.Server.ListenPending != ListenScopeLocal || got.Server.Listen != "203.0.113.5:28443" {
		t.Fatalf("%+v %v", got.Server, err)
	}
	c.Server.ListenScope, c.Server.ListenPending = ListenScopeLocal, ""
	if err := Save(path, c, 0o600, -1, -1); err != nil {
		t.Fatal(err)
	}
	if got, err := Load(path); err != nil || !got.Server.LocalOnly() || got.Server.Listen != "203.0.113.5:28443" {
		t.Fatalf("%+v %v", got.Server, err)
	}
	for _, s := range []Server{
		{Listen: ":1", ListenScope: "loopback"},
		{Listen: ":1", ListenPending: "all"},
		{Listen: ":1", ListenScope: "local", ListenPending: "local"},
		{Listen: ":1", ListenPending: "nowhere"},
	} {
		c := Default()
		c.Server = s
		if err := c.Validate(); err == nil {
			t.Errorf("%+v accepted", s)
		}
	}
}
