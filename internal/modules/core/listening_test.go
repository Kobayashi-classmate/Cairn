// SPDX-License-Identifier: AGPL-3.0-only

package core

import (
	"io"
	"net"
	"net/http"
	"strconv"
	"testing"
	"time"
)

// outsideAddress is an address of this machine other than loopback, or
// "" when it has none.
func outsideAddress() string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return ""
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() && !n.IP.IsLinkLocalUnicast() {
			return n.IP.String()
		}
	}
	return ""
}

// A switch to local counts only over a connection that is loopback at
// both ends: one from 127.0.0.1 to an outside address of this machine (a
// real second listener) is no tunnel's.
func TestTunnelNeedsALoopbackListener(t *testing.T) {
	outside := outsideAddress()
	if outside == "" {
		t.Skip("no address but loopback here")
	}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, strconv.FormatBool(listenConnection(r).Tunnel))
	})}
	var addrs []string
	for _, host := range []string{"127.0.0.1", outside} {
		ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
		if err != nil {
			t.Fatal(err)
		}
		addrs = append(addrs, ln.Addr().String())
		go func() { _ = srv.Serve(ln) }()
	}
	t.Cleanup(func() { _ = srv.Close() })
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DialContext:       (&net.Dialer{LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)}}).DialContext,
		DisableKeepAlives: true,
	}}
	tunnel := func(addr string) string {
		res, err := client.Get("http://" + addr + "/")
		if err != nil {
			t.Fatalf("%s: %v", addr, err)
		}
		defer func() { _ = res.Body.Close() }()
		body, _ := io.ReadAll(res.Body)
		return string(body)
	}
	if got := tunnel(addrs[0]); got != "true" {
		t.Errorf("on the loopback listener: %s", got)
	}
	if got := tunnel(addrs[1]); got != "false" {
		t.Errorf("from 127.0.0.1 to %s: %s", addrs[1], got)
	}
}
