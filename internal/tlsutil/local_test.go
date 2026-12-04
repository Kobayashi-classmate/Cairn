// SPDX-License-Identifier: AGPL-3.0-only

package tlsutil

import (
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func ipStrings(ips []net.IP) []string {
	out := make([]string, len(ips))
	for i, ip := range ips {
		out[i] = ip.String()
	}
	return out
}

// Listening on this machine only, the self-signed certificate is made for
// localhost and the loopback addresses, once; listening outside again, the
// name it had before comes back, a specific one or the host name, and
// nothing of localhost is left.
func TestFollowListenScope(t *testing.T) {
	for _, before := range []string{"panel.example.com", "203.0.113.5", ""} {
		dir := t.TempDir()
		if before != "" {
			if _, err := RegenerateSelfSigned(dir, before, "", nil); err != nil {
				t.Fatal(err)
			}
		} else {
			selfSigned(t, dir)
		}
		first := certOn(t, dir)
		if changed, err := FollowListenScope(dir, false, "", nil); err != nil || changed {
			t.Fatalf("%q: all, nothing kept aside: %v %v", before, changed, err)
		}
		changed, err := FollowListenScope(dir, true, "", nil)
		if err != nil || !changed {
			t.Fatalf("%q: local: %v %v", before, changed, err)
		}
		c := certOn(t, dir)
		if c.Subject.CommonName != LocalName || !slices.Equal(c.DNSNames, []string{"localhost"}) ||
			!slices.Equal(ipStrings(c.IPAddresses), []string{"127.0.0.1", "::1"}) {
			t.Fatalf("%q: local certificate %q %v %v", before, c.Subject.CommonName, c.DNSNames, c.IPAddresses)
		}
		for _, name := range []string{"localhost", "127.0.0.1", "::1"} {
			if err := c.VerifyHostname(name); err != nil {
				t.Errorf("%q: %s: %v", before, name, err)
			}
		}
		// Again (the next start of cairn-web): no new certificate.
		if changed, err := FollowListenScope(dir, true, "", nil); err != nil || changed || !certOn(t, dir).Equal(c) {
			t.Fatalf("%q: local again: %v %v", before, changed, err)
		}
		if changed, err := FollowListenScope(dir, false, "", nil); err != nil || !changed {
			t.Fatalf("%q: back to all: %v %v", before, changed, err)
		}
		back := certOn(t, dir)
		if back.Subject.CommonName != first.Subject.CommonName || !slices.Equal(back.DNSNames, first.DNSNames) ||
			!slices.Equal(ipStrings(back.IPAddresses), ipStrings(first.IPAddresses)) || StoredName(dir) != before {
			t.Fatalf("%q: back %q %v %v, stored %q", before, back.Subject.CommonName, back.DNSNames, back.IPAddresses, StoredName(dir))
		}
		if _, err := os.Stat(filepath.Join(dir, LocalPrevNameFile)); !os.IsNotExist(err) {
			t.Fatalf("%q: the name kept aside is left: %v", before, err)
		}
		if changed, err := FollowListenScope(dir, false, "", nil); err != nil || changed {
			t.Fatalf("%q: all again: %v %v", before, changed, err)
		}
	}
}

// A name the administrator gives the certificate while the panel listens
// locally is theirs: it stays when the panel listens outside again, and
// the next start does not make a localhost certificate over it.
func TestFollowListenScopeKeepsANameGivenMeanwhile(t *testing.T) {
	dir := t.TempDir()
	if _, err := RegenerateSelfSigned(dir, "panel.example.com", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := FollowListenScope(dir, true, "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := RegenerateSelfSigned(dir, "tunnel.example.org", "", nil); err != nil {
		t.Fatal(err)
	}
	if changed, err := FollowListenScope(dir, true, "", nil); err != nil || changed || certOn(t, dir).Subject.CommonName != "tunnel.example.org" {
		t.Fatalf("local again: %v %v", changed, err)
	}
	if changed, err := FollowListenScope(dir, false, "", nil); err != nil || changed || StoredName(dir) != "tunnel.example.org" {
		t.Fatalf("back to all: %v %v %q", changed, err, StoredName(dir))
	}
}

// A certificate deployed for the panel (ACME, uploaded) is left as it is
// and still served; only the self-signed pair behind it follows.
func TestHolderFollowListenScopeLeavesADeployedCertificate(t *testing.T) {
	dir := t.TempDir()
	pair, _, _ := otherPair(t)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, DeployedFile), pair, 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := NewHolder(dir, "", quiet())
	if err != nil {
		t.Fatal(err)
	}
	deployed := served(t, h)
	if changed, err := h.FollowListenScope(true); err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	if !served(t, h).Equal(deployed) || !slices.Equal(readFile(t, filepath.Join(dir, DeployedFile)), pair) {
		t.Fatal("the deployed certificate changed")
	}
	if certOn(t, dir).Subject.CommonName != LocalName {
		t.Fatal("the self-signed pair did not follow")
	}
}

// Served by the holder: the localhost certificate at once.
func TestHolderFollowListenScope(t *testing.T) {
	dir := t.TempDir()
	h, err := NewHolder(dir, "", quiet())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.FollowListenScope(true); err != nil {
		t.Fatal(err)
	}
	if c := served(t, h); c.Subject.CommonName != LocalName {
		t.Fatalf("serves %q", c.Subject.CommonName)
	}
}
