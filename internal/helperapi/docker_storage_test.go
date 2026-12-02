// SPDX-License-Identifier: AGPL-3.0-only

package helperapi

import (
	"net/netip"
	"strings"
	"testing"
)

func ruleOf(err error) string {
	he, ok := AsError(err)
	if !ok {
		return ""
	}
	return he.Params["field"].(string) + ":" + he.Params["rule"].(string)
}

func TestParseDockerSubnet(t *testing.T) {
	for s, want := range map[string]bool{
		"172.30.0.0/24": true, "10.0.0.0/8": true, "192.168.100.0/30": true, "100.64.0.0/10": true,
		"172.30.0.1/24": false, // not the network's address
		"172.30.0.0/31": false, // no room for containers
		"10.0.0.0/7":    false, // too large
		"127.0.0.0/8":   false, "169.254.0.0/16": false, "224.0.0.0/4": false, "240.0.0.0/8": false, "0.0.0.0/8": false,
		"fd00::/64": false, "172.30.0.0": false, "172.30.0.0/024": false, " 172.30.0.0/24": false, "": false,
		"::ffff:172.30.0.0/120": false,
	} {
		if _, ok := ParseDockerSubnet(s); ok != want {
			t.Errorf("%q: %v, want %v", s, ok, want)
		}
	}
	p := netip.MustParsePrefix("172.30.0.0/24")
	for s, want := range map[string]bool{
		"172.30.0.1": true, "172.30.0.254": true,
		"172.30.0.0": false, "172.30.0.255": false, "172.30.1.1": false, "fd00::1": false, "172.030.0.1": false, "": false,
	} {
		if ValidDockerGateway(p, s) != want {
			t.Errorf("gateway %q: want %v", s, want)
		}
	}
	if lastAddr(netip.MustParsePrefix("10.8.0.0/14")).String() != "10.11.255.255" {
		t.Fatal("last address")
	}
	if !DockerSubnetsOverlap("172.16.0.0/12", "172.17.0.0/16") || DockerSubnetsOverlap("172.30.0.0/25", "172.30.0.128/25") ||
		DockerSubnetsOverlap("bad", "172.17.0.0/16") || !DockerSubnetsOverlap("172.30.0.5/24", "172.30.0.0/28") {
		t.Fatal("overlaps")
	}
}

func TestDockerNetworkRequests(t *testing.T) {
	for _, c := range []struct {
		q    DockerNetworkCreate
		rule string
	}{
		{DockerNetworkCreate{Name: "apps"}, ""},
		{DockerNetworkCreate{Name: "apps", Subnet: "172.30.0.0/24", Gateway: "172.30.0.1", Internal: true,
			Labels: map[string]string{"team": "web", "traefik.enable": "true", "example.com/owner": "ops"}}, ""},
		{DockerNetworkCreate{Name: "a"}, "name:pattern"},
		{DockerNetworkCreate{Name: "apps net"}, "name:pattern"},
		{DockerNetworkCreate{Name: "apps", Gateway: "172.30.0.1"}, "gateway:pair"},
		{DockerNetworkCreate{Name: "apps", Subnet: "172.30.0.0/33"}, "subnet:cidr"},
		{DockerNetworkCreate{Name: "apps", Subnet: "172.30.0.0/24", Gateway: "172.30.0.255"}, "gateway:ip"},
		{DockerNetworkCreate{Name: "apps", Labels: map[string]string{"com.docker.compose.project": "shop"}}, "labels:pattern"},
		{DockerNetworkCreate{Name: "apps", Labels: map[string]string{"Com.Docker.x": "y"}}, "labels:pattern"},
		{DockerNetworkCreate{Name: "apps", Labels: map[string]string{"io.docker.x": "y"}}, "labels:pattern"},
		{DockerNetworkCreate{Name: "apps", Labels: map[string]string{"-team": "web"}}, "labels:pattern"},
		{DockerNetworkCreate{Name: "apps", Labels: map[string]string{"team": "a\nb"}}, "labels:printable"},
		{DockerNetworkCreate{Name: "apps", Labels: map[string]string{"team": strings.Repeat("x", 513)}}, "labels:printable"},
	} {
		if got := ruleOf(c.q.Validate()); got != c.rule {
			t.Errorf("%+v: %q, want %q", c.q, got, c.rule)
		}
	}
	many := map[string]string{}
	for i := range DockerLabelsMax + 1 {
		many["k"+strings.Repeat("x", i)] = "v"
	}
	if got := ruleOf((DockerNetworkCreate{Name: "apps", Labels: many}).Validate()); got != "labels:count" {
		t.Errorf("too many labels: %q", got)
	}

	for _, c := range []struct {
		q    DockerNetworkConnect
		rule string
	}{
		{DockerNetworkConnect{Network: "apps", Container: "web", Alias: "api"}, ""},
		{DockerNetworkConnect{Network: "apps", Container: "0123456789ab", Alias: "api.internal"}, ""},
		{DockerNetworkConnect{Network: "bridge", Container: "web"}, ""},
		{DockerNetworkConnect{Network: "bridge", Container: "web", Alias: "api"}, "alias:unexpected"},
		{DockerNetworkConnect{Network: "apps", Container: "web", Alias: "-api"}, "alias:pattern"},
		{DockerNetworkConnect{Network: "apps", Container: "web", Alias: "api..x"}, "alias:pattern"},
		{DockerNetworkConnect{Network: "apps", Container: "web/1"}, "container:pattern"},
		{DockerNetworkConnect{Network: "a", Container: "web"}, "network:pattern"},
	} {
		if got := ruleOf(c.q.Validate()); got != c.rule {
			t.Errorf("%+v: %q, want %q", c.q, got, c.rule)
		}
	}
	if ruleOf((DockerNetworkDisconnect{Network: "apps", Container: ""}).Validate()) != "container:pattern" ||
		(DockerNetworkDisconnect{Network: "apps", Container: "web"}).Validate() != nil || (DockerNetworkRef{Network: "x;y"}).Validate() == nil {
		t.Fatal("disconnect and ref")
	}
	if !DockerBuiltinNetwork("bridge") || !DockerBuiltinNetwork("host") || !DockerBuiltinNetwork("none") || DockerBuiltinNetwork("bridge2") {
		t.Fatal("built-in networks")
	}
}

func TestDockerVolumeAndPruneRequests(t *testing.T) {
	if (DockerVolumeCreate{Name: "data", Labels: map[string]string{"backup": "daily"}}).Validate() != nil ||
		ruleOf((DockerVolumeCreate{Name: "d"}).Validate()) != "name:pattern" ||
		ruleOf((DockerVolumeCreate{Name: "data", Labels: map[string]string{"com.docker.volume.anonymous": ""}}).Validate()) != "labels:pattern" ||
		(DockerVolumeRef{Name: strings.Repeat("e", 64)}).Validate() != nil || (DockerVolumeRef{Name: "../etc"}).Validate() == nil {
		t.Fatal("volumes")
	}
	for _, c := range []struct {
		q    DockerPruneRequest
		rule string
	}{
		{DockerPruneRequest{Containers: true}, ""},
		{DockerPruneRequest{Images: DockerPruneDangling}, ""},
		{DockerPruneRequest{Images: DockerPruneUnused, Volumes: DockerPruneAllVolumes, Networks: true, BuildCache: true}, ""},
		{DockerPruneRequest{Volumes: DockerPruneAnonymous}, ""},
		{DockerPruneRequest{}, "kinds:required"},
		{DockerPruneRequest{Images: "everything"}, "images:oneof"},
		{DockerPruneRequest{Containers: true, Volumes: "named"}, "volumes:oneof"},
	} {
		if got := ruleOf(c.q.Validate()); got != c.rule {
			t.Errorf("%+v: %q, want %q", c.q, got, c.rule)
		}
	}
}
