// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kobayashi-classmate/Cairn/catalog"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// storeEngine stands in for the Docker engine's networks, volumes,
// containers, disk usage and cleanups: each route answers what the test
// set, and every request is recorded.
type storeEngine struct {
	mu     sync.Mutex
	routes map[string]func(query string, body []byte) (int, any)
	calls  []storeCall
}

type storeCall struct {
	Method, Path, Query, Body string
}

func newStoreEngine(t *testing.T, sock string) *storeEngine {
	t.Helper()
	e := &storeEngine{routes: map[string]func(string, []byte) (int, any){}}
	e.answer("GET /version", 200, map[string]any{"Version": "29.1.3", "ApiVersion": "1.52"})
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		key := r.Method + " " + r.URL.EscapedPath()
		e.mu.Lock()
		e.calls = append(e.calls, storeCall{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, string(body)})
		fn := e.routes[key]
		e.mu.Unlock()
		if fn == nil {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "no route " + key})
			return
		}
		status, out := fn(r.URL.RawQuery, body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if s, ok := out.(string); ok {
			_, _ = io.WriteString(w, s)
			return
		}
		_ = json.NewEncoder(w).Encode(out)
	})}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	return e
}

// answer makes a route always answer status and out (a string is sent as
// it is, anything else as JSON).
func (e *storeEngine) answer(route string, status int, out any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.routes[route] = func(string, []byte) (int, any) { return status, out }
}

func (e *storeEngine) notFound(route, msg string) {
	e.answer(route, 404, map[string]string{"message": msg})
}

// called returns the requests to path (method and path, "POST /networks/create").
func (e *storeEngine) called(route string) []storeCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []storeCall
	for _, c := range e.calls {
		if c.Method+" "+c.Path == route {
			out = append(out, c)
		}
	}
	return out
}

// paths lists the requests in order, without the version checks.
func (e *storeEngine) paths() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for _, c := range e.calls {
		if c.Path != "/version" {
			out = append(out, c.Method+" "+c.Path)
		}
	}
	return out
}

// newStoreEnv is a Docker of the helper with Ubuntu's engine installed by
// the panel and a fake engine that knows the routes the test gives it.
func newStoreEnv(t *testing.T) (*dockerEnv, *storeEngine) {
	t.Helper()
	e := newDockerEnv(t)
	e.installed(t, catalog.OriginSystem)
	e.units("active", "active")
	old := dockerHostNets
	t.Cleanup(func() { dockerHostNets = old })
	dockerHostNets = func() ([]netip.Prefix, error) {
		return []netip.Prefix{netip.MustParsePrefix("10.0.2.0/24"), netip.MustParsePrefix("10.8.0.0/16")}, nil
	}
	return e, newStoreEngine(t, e.sock)
}

// The engine's networks, and its containers (one running on a Compose
// project's network with an alias, one never started on "lan", one on
// the default bridge).
var (
	testNetworks = []map[string]any{
		{"Name": "bridge", "Id": "b0" + strings.Repeat("0", 62), "Driver": "bridge", "Scope": "local",
			"IPAM": map[string]any{"Driver": "default", "Config": []map[string]string{{"Subnet": "172.17.0.0/16", "Gateway": "172.17.0.1"}}}},
		{"Name": "host", "Id": "h0" + strings.Repeat("0", 62), "Driver": "host", "Scope": "local", "IPAM": map[string]any{"Config": []any{}}},
		{"Name": "none", "Id": "n0" + strings.Repeat("0", 62), "Driver": "null", "Scope": "local", "IPAM": map[string]any{"Config": nil}},
		{"Name": "shop_default", "Id": "5d" + strings.Repeat("1", 62), "Driver": "bridge", "Scope": "local", "Created": "2026-12-01T10:00:00Z",
			"Labels": map[string]string{"com.docker.compose.project": "shop", "com.docker.compose.network": "default"},
			"IPAM":   map[string]any{"Config": []map[string]string{{"Subnet": "172.18.0.0/16", "Gateway": "172.18.0.1"}}}},
		{"Name": "lan", "Id": "1a" + strings.Repeat("2", 62), "Driver": "bridge", "Scope": "local", "Internal": true, "EnableIPv6": true,
			"Options": map[string]string{"com.docker.network.bridge.name": "br-lan"},
			"IPAM": map[string]any{"Driver": "default", "Config": []map[string]string{{"Subnet": "172.30.0.0/24", "Gateway": "172.30.0.1"},
				{"Subnet": "fd00:30::/64"}}}},
	}
	testContainers = []map[string]any{
		{"Id": "c1" + strings.Repeat("a", 62), "Names": []string{"/shop-web-1"}, "State": "running",
			"NetworkSettings": map[string]any{"Networks": map[string]any{"shop_default": map[string]any{
				"NetworkID": "5d" + strings.Repeat("1", 62), "IPAddress": "172.18.0.2"}}},
			"Mounts": []map[string]any{{"Type": "volume", "Name": "shop_data", "Destination": "/var/lib/data", "RW": true},
				{"Type": "bind", "Source": "/srv/docker/shop", "Destination": "/app"}}},
		{"Id": "c2" + strings.Repeat("b", 62), "Names": []string{"/worker"}, "State": "created",
			"NetworkSettings": map[string]any{"Networks": map[string]any{"lan": map[string]any{"NetworkID": ""}}},
			"Mounts":          []map[string]any{{"Type": "volume", "Name": "cache", "Destination": "/cache", "RW": false}}},
		{"Id": "c3" + strings.Repeat("c", 62), "Names": []string{"/tool"}, "State": "exited",
			"NetworkSettings": map[string]any{"Networks": map[string]any{"bridge": map[string]any{"NetworkID": "b0" + strings.Repeat("0", 62)}}}},
	}
)

func networkByName(name string) map[string]any {
	for _, n := range testNetworks {
		if n["Name"] == name {
			return n
		}
	}
	return nil
}

func (s *storeEngine) withNetworks() {
	s.answer("GET /networks", 200, testNetworks)
	s.answer("GET /containers/json", 200, testContainers)
	// The list leaves the aliases out; a container's details have them.
	s.answer("GET /containers/c1"+strings.Repeat("a", 62)+"/json", 200, map[string]any{"State": map[string]any{"Status": "running"}, "NetworkSettings": map[string]any{"Networks": map[string]any{
		"shop_default": map[string]any{"Aliases": []string{"web"}}}}})
	for _, n := range testNetworks {
		s.answer("GET /networks/"+n["Name"].(string), 200, n)
		s.answer("GET /networks/"+n["Id"].(string), 200, n)
	}
}

// The network list: the engine's own networks marked, Compose's project
// named, every container on its network (a stopped one by the network's
// name, as the engine leaves no ID before it first starts).
func TestDockerNetworkList(t *testing.T) {
	e, s := newStoreEnv(t)
	s.withNetworks()
	list, err := call[helperapi.DockerNetworks](t, e.r, helperapi.ActionDockerNetworks, helperapi.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	byName := map[string]helperapi.DockerNetwork{}
	for _, n := range list.Networks {
		names = append(names, n.Name)
		byName[n.Name] = n
	}
	if strings.Join(names, " ") != "bridge host lan none shop_default" {
		t.Fatalf("names: %v", names)
	}
	for _, n := range list.Networks {
		if n.Builtin != helperapi.DockerBuiltinNetwork(n.Name) || n.Labels == nil || n.IPAM == nil || n.Containers == nil {
			t.Errorf("%s: %+v", n.Name, n)
		}
	}
	shop := byName["shop_default"]
	if shop.Project != "shop" || len(shop.Containers) != 1 || shop.Containers[0].Name != "shop-web-1" || shop.Containers[0].IPv4 != "172.18.0.2" ||
		strings.Join(shop.Containers[0].Aliases, ",") != "web" || shop.IPAM[0].Subnet != "172.18.0.0/16" {
		t.Fatalf("shop_default: %+v", shop)
	}
	lan := byName["lan"]
	if !lan.Internal || !lan.IPv6 || len(lan.IPAM) != 2 || len(lan.Containers) != 1 || lan.Containers[0].Name != "worker" || lan.Containers[0].State != "created" {
		t.Fatalf("lan: %+v", lan)
	}
	if b := byName["bridge"]; len(b.Containers) != 1 || b.Containers[0].Name != "tool" {
		t.Fatalf("bridge: %+v", b)
	}
	if h := byName["host"]; len(h.IPAM) != 0 || len(h.Containers) != 0 {
		t.Fatalf("host: %+v", h)
	}

	d, err := call[helperapi.DockerNetworkDetail](t, e.r, helperapi.ActionDockerNetworkInspect, helperapi.DockerNetworkRef{Network: "lan"})
	if err != nil || d.Options["com.docker.network.bridge.name"] != "br-lan" || d.IPAMDriver != "default" || len(d.Containers) != 1 {
		t.Fatalf("detail: %+v %v", d, err)
	}
	s.notFound("GET /networks/gone", "network gone not found")
	if _, err := call[helperapi.DockerNetworkDetail](t, e.r, helperapi.ActionDockerNetworkInspect, helperapi.DockerNetworkRef{Network: "gone"}); code(err) != helperapi.CodeDockerNetworkNotFound {
		t.Fatalf("missing: %v", err)
	}
}

// A new network: its name free, its subnet clear of the other networks'
// and of the server's addresses and routes; a bridge without driver
// options.
func TestDockerNetworkCreate(t *testing.T) {
	e, s := newStoreEnv(t)
	s.withNetworks()
	create := func(q helperapi.DockerNetworkCreate) (helperapi.DockerNetwork, error) {
		return call[helperapi.DockerNetwork](t, e.r, helperapi.ActionDockerNetworkCreate, q)
	}
	for _, c := range []struct {
		q    helperapi.DockerNetworkCreate
		code string
		with map[string]any
	}{
		{helperapi.DockerNetworkCreate{Name: "lan"}, helperapi.CodeDockerNetworkExists, map[string]any{"name": "lan"}},
		{helperapi.DockerNetworkCreate{Name: "bridge"}, helperapi.CodeDockerNetworkExists, nil},
		{helperapi.DockerNetworkCreate{Name: "apps", Subnet: "172.30.0.128/25"}, helperapi.CodeDockerSubnetOverlap,
			map[string]any{"subnet": "172.30.0.128/25", "network": "lan", "networkSubnet": "172.30.0.0/24"}},
		{helperapi.DockerNetworkCreate{Name: "apps", Subnet: "172.16.0.0/12"}, helperapi.CodeDockerSubnetOverlap, map[string]any{"network": "bridge"}},
		{helperapi.DockerNetworkCreate{Name: "apps", Subnet: "10.0.0.0/8"}, helperapi.CodeDockerSubnetHost, map[string]any{"host": "10.0.2.0/24"}},
		{helperapi.DockerNetworkCreate{Name: "apps", Subnet: "10.8.4.0/24"}, helperapi.CodeDockerSubnetHost, map[string]any{"host": "10.8.0.0/16"}},
		// The helper checks the request again.
		{helperapi.DockerNetworkCreate{Name: "apps", Subnet: "10.9.0.1/24"}, "validation.invalid", map[string]any{"field": "subnet"}},
		{helperapi.DockerNetworkCreate{Name: "apps", Subnet: "10.9.0.0/24", Gateway: "10.9.1.1"}, "validation.invalid", map[string]any{"field": "gateway"}},
		{helperapi.DockerNetworkCreate{Name: "a..b"}, "validation.invalid", map[string]any{"field": "name"}},
	} {
		_, err := create(c.q)
		he, _ := helperapi.AsError(err)
		if he == nil || he.Code != c.code {
			t.Errorf("%+v: %v, want %s", c.q, err, c.code)
			continue
		}
		for k, v := range c.with {
			if fmt.Sprint(he.Params[k]) != fmt.Sprint(v) {
				t.Errorf("%+v: %s = %v, want %v", c.q, k, he.Params[k], v)
			}
		}
	}
	if len(s.called("POST /networks/create")) != 0 {
		t.Fatal("a refused network reached the engine")
	}

	// Created: the engine's answer, then the network as it is.
	id := "a9" + strings.Repeat("3", 62)
	s.answer("POST /networks/create", 201, map[string]string{"Id": id, "Warning": ""})
	s.answer("GET /networks/"+id, 200, map[string]any{"Name": "apps", "Id": id, "Driver": "bridge", "Scope": "local", "Internal": true,
		"Labels": map[string]string{"team": "web"}, "IPAM": map[string]any{"Config": []map[string]string{{"Subnet": "172.31.250.0/24", "Gateway": "172.31.250.254"}}}})
	n, err := create(helperapi.DockerNetworkCreate{Name: "apps", Subnet: "172.31.250.0/24", Gateway: "172.31.250.254", Internal: true,
		Labels: map[string]string{"team": "web"}})
	if err != nil || n.ID != id || n.Name != "apps" || !n.Internal || n.IPAM[0].Gateway != "172.31.250.254" || len(n.Containers) != 0 {
		t.Fatalf("created: %+v %v", n, err)
	}
	var body map[string]any
	_ = json.Unmarshal([]byte(s.called("POST /networks/create")[0].Body), &body)
	ipam, _ := json.Marshal(body["IPAM"])
	if body["Name"] != "apps" || body["Driver"] != "bridge" || body["Internal"] != true || body["EnableIPv6"] != false || body["Options"] != nil ||
		string(ipam) != `{"Config":[{"Gateway":"172.31.250.254","Subnet":"172.31.250.0/24"}],"Driver":"default"}` ||
		fmt.Sprint(body["Labels"]) != "map[team:web]" {
		t.Fatalf("create body: %v", body)
	}

	// Without a subnet the engine picks one; a name taken in between is
	// still "exists".
	if _, err := create(helperapi.DockerNetworkCreate{Name: "plain"}); err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal([]byte(s.called("POST /networks/create")[1].Body), &body)
	if ipam, _ := json.Marshal(body["IPAM"]); string(ipam) != `{"Driver":"default"}` || fmt.Sprint(body["Labels"]) != "map[]" {
		t.Fatalf("plain body: %v", body)
	}
	s.answer("POST /networks/create", 409, map[string]string{"message": "network with name plain already exists"})
	if _, err := create(helperapi.DockerNetworkCreate{Name: "plain"}); code(err) != helperapi.CodeDockerNetworkExists {
		t.Fatalf("conflict: %v", err)
	}
	s.answer("POST /networks/create", 400, map[string]string{"message": "invalid pool request"})
	if _, err := create(helperapi.DockerNetworkCreate{Name: "plain"}); code(err) != helperapi.CodeDockerEngine {
		t.Fatalf("engine error: %v", err)
	}
}

// Removing: never the engine's own networks, nor one a container is on,
// even a stopped one (it could not start again).
func TestDockerNetworkRemove(t *testing.T) {
	e, s := newStoreEnv(t)
	s.withNetworks()
	remove := func(name string) error {
		_, err := call[helperapi.Empty](t, e.r, helperapi.ActionDockerNetworkRemove, helperapi.DockerNetworkRef{Network: name})
		return err
	}
	if err := remove("bridge"); code(err) != helperapi.CodeDockerNetworkBuiltin {
		t.Fatalf("bridge: %v", err)
	}
	// By ID, the engine's own network is still refused.
	if err := remove(networkByName("none")["Id"].(string)); code(err) != helperapi.CodeDockerNetworkBuiltin {
		t.Fatalf("none by ID: %v", err)
	}
	err := remove("lan")
	he, _ := helperapi.AsError(err)
	if he == nil || he.Code != helperapi.CodeDockerNetworkInUse || he.Params["containers"] != "worker" || fmt.Sprint(he.Params["count"]) != "1" {
		t.Fatalf("in use: %v", err)
	}
	s.notFound("GET /networks/gone", "network gone not found")
	if err := remove("gone"); code(err) != helperapi.CodeDockerNetworkNotFound {
		t.Fatalf("gone: %v", err)
	}
	if len(s.called("DELETE /networks/"+networkByName("lan")["Id"].(string))) != 0 {
		t.Fatal("a refused removal reached the engine")
	}

	s.answer("GET /containers/json", 200, []any{})
	lanID := networkByName("lan")["Id"].(string)
	s.answer("DELETE /networks/"+lanID, 204, "")
	if err := remove("lan"); err != nil {
		t.Fatal(err)
	}
	if len(s.called("DELETE /networks/"+lanID)) != 1 {
		t.Fatalf("calls: %v", s.paths())
	}
}

func TestDockerNetworkConnect(t *testing.T) {
	e, s := newStoreEnv(t)
	s.withNetworks()
	connect := func(q helperapi.DockerNetworkConnect) error {
		_, err := call[helperapi.Empty](t, e.r, helperapi.ActionDockerNetworkConnect, q)
		return err
	}
	disconnect := func(q helperapi.DockerNetworkDisconnect) error {
		_, err := call[helperapi.Empty](t, e.r, helperapi.ActionDockerNetworkDisconnect, q)
		return err
	}
	for _, name := range []string{"host", "none"} {
		if err := connect(helperapi.DockerNetworkConnect{Network: name, Container: "tool"}); code(err) != helperapi.CodeDockerNetworkBuiltin {
			t.Errorf("connect %s: %v", name, err)
		}
		if err := disconnect(helperapi.DockerNetworkDisconnect{Network: name, Container: "tool"}); code(err) != helperapi.CodeDockerNetworkBuiltin {
			t.Errorf("disconnect %s: %v", name, err)
		}
	}
	// The default bridge has no names, whatever it is called by.
	bridgeID := networkByName("bridge")["Id"].(string)
	if err := connect(helperapi.DockerNetworkConnect{Network: bridgeID, Container: "tool", Alias: "api"}); code(err) != "validation.invalid" {
		t.Fatalf("alias on the bridge: %v", err)
	}
	if err := connect(helperapi.DockerNetworkConnect{Network: "lan", Container: "tool;rm"}); code(err) != "validation.invalid" {
		t.Fatalf("bad container: %v", err)
	}

	lanID := networkByName("lan")["Id"].(string)
	s.answer("POST /networks/"+lanID+"/connect", 200, "")
	s.answer("POST /networks/"+lanID+"/disconnect", 200, "")
	if err := connect(helperapi.DockerNetworkConnect{Network: "lan", Container: "tool", Alias: "api.internal"}); err != nil {
		t.Fatal(err)
	}
	if err := connect(helperapi.DockerNetworkConnect{Network: "lan", Container: "tool"}); err != nil {
		t.Fatal(err)
	}
	calls := s.called("POST /networks/" + lanID + "/connect")
	if len(calls) != 2 || strings.TrimSpace(calls[0].Body) != `{"Container":"tool","EndpointConfig":{"Aliases":["api.internal"]}}` ||
		strings.TrimSpace(calls[1].Body) != `{"Container":"tool","EndpointConfig":{}}` {
		t.Fatalf("connect bodies: %+v", calls)
	}
	if err := disconnect(helperapi.DockerNetworkDisconnect{Network: "lan", Container: "tool"}); err != nil {
		t.Fatal(err)
	}
	if c := s.called("POST /networks/" + lanID + "/disconnect"); len(c) != 1 || strings.TrimSpace(c[0].Body) != `{"Container":"tool","Force":false}` {
		t.Fatalf("disconnect: %+v", c)
	}
	// The engine's own refusal (no such container) comes back as it is.
	s.answer("POST /networks/"+lanID+"/connect", 404, map[string]string{"message": "No such container: ghost"})
	err := connect(helperapi.DockerNetworkConnect{Network: "lan", Container: "ghost"})
	if he, _ := helperapi.AsError(err); he == nil || he.Code != helperapi.CodeDockerEngine || he.Params["message"] != "No such container: ghost" {
		t.Fatalf("ghost: %v", err)
	}
}

// routeLine writes a line of /proc/net/route as this machine's kernel
// does: the words in the machine's byte order.
func routeLine(iface, dest, mask string, flags int) string {
	word := func(s string) string {
		a := netip.MustParseAddr(s).As4()
		return fmt.Sprintf("%08X", binary.NativeEndian.Uint32(a[:]))
	}
	return fmt.Sprintf("%s\t%s\t00000000\t%04X\t0\t0\t0\t%s\t0\t0\t0", iface, word(dest), flags, word(mask))
}

func TestParseProcRoutes(t *testing.T) {
	in := strings.Join([]string{
		"Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT",
		routeLine("eth0", "0.0.0.0", "0.0.0.0", 3),             // default: skipped
		routeLine("eth0", "10.0.2.0", "255.255.255.0", 1),      // the LAN
		routeLine("tun0", "10.8.0.0", "255.255.0.0", 1),        // a VPN
		routeLine("eth1", "192.168.9.0", "255.255.255.0", 0),   // down: skipped
		routeLine("wg0", "192.168.50.7", "255.255.255.255", 5), // a host route
		routeLine("bad", "10.1.0.0", "255.0.255.0", 1),         // not a mask: skipped
		"short line",
	}, "\n")
	got, err := parseProcRoutes(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	var s []string
	for _, p := range got {
		s = append(s, p.String())
	}
	if strings.Join(s, " ") != "10.0.2.0/24 10.8.0.0/16 192.168.50.7/32" {
		t.Fatalf("routes: %v", s)
	}
}

// The volumes as the engine's 1.52+ disk usage sizes them (with items),
// and as older engines do (the legacy list); without an answer from the
// disk usage the volumes are listed all the same.
func TestDockerVolumeList(t *testing.T) {
	e, s := newStoreEnv(t)
	volumes := []map[string]any{
		{"Name": "shop_data", "Driver": "local", "Mountpoint": "/var/lib/docker/volumes/shop_data/_data", "Scope": "local",
			"CreatedAt": "2026-12-01T10:00:00Z", "Labels": map[string]string{"com.docker.compose.project": "shop", "com.docker.compose.volume": "data"}},
		{"Name": "cache", "Driver": "local", "Mountpoint": "/var/lib/docker/volumes/cache/_data", "Scope": "local", "Labels": nil},
		{"Name": strings.Repeat("e", 64), "Driver": "local", "Scope": "local", "Labels": map[string]string{"com.docker.volume.anonymous": ""}},
	}
	usage := func(name string, size, refs int64) map[string]any {
		return map[string]any{"Name": name, "Driver": "local", "UsageData": map[string]int64{"Size": size, "RefCount": refs}}
	}
	s.answer("GET /volumes", 200, map[string]any{"Volumes": volumes, "Warnings": nil})
	s.answer("GET /containers/json", 200, testContainers)
	s.answer("GET /system/df", 200, map[string]any{"VolumeUsage": map[string]any{"TotalCount": 3, "ActiveCount": 2, "TotalSize": 3000,
		"Reclaimable": 100, "Items": []any{usage("shop_data", 2048, 1), usage("cache", 852, 1), usage(strings.Repeat("e", 64), 100, 0)}}})
	list, err := call[helperapi.DockerVolumes](t, e.r, helperapi.ActionDockerVolumes, helperapi.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	if !list.SizesKnown || len(list.Volumes) != 3 {
		t.Fatalf("list: %+v", list)
	}
	by := map[string]helperapi.DockerVolume{}
	for _, v := range list.Volumes {
		by[v.Name] = v
	}
	shop, cache, anon := by["shop_data"], by["cache"], by[strings.Repeat("e", 64)]
	if shop.Project != "shop" || shop.Size != 2048 || shop.RefCount != 1 || len(shop.Users) != 1 || shop.Users[0].Name != "shop-web-1" ||
		shop.Users[0].Destination != "/var/lib/data" || shop.Users[0].ReadOnly || shop.Anonymous {
		t.Fatalf("shop_data: %+v", shop)
	}
	if cache.Labels == nil || len(cache.Users) != 1 || cache.Users[0].Name != "worker" || !cache.Users[0].ReadOnly || cache.Size != 852 {
		t.Fatalf("cache: %+v", cache)
	}
	if !anon.Anonymous || anon.RefCount != 0 || len(anon.Users) != 0 {
		t.Fatalf("anonymous: %+v", anon)
	}
	if q := s.called("GET /system/df")[0].Query; !strings.Contains(q, "type=volume") || !strings.Contains(q, "verbose=1") {
		t.Fatalf("df query: %s", q)
	}

	// An engine before API 1.52: the legacy list.
	s.answer("GET /system/df", 200, map[string]any{"LayersSize": 0, "Volumes": []any{usage("cache", 4096, 1)}})
	list, _ = call[helperapi.DockerVolumes](t, e.r, helperapi.ActionDockerVolumes, helperapi.Empty{})
	for _, v := range list.Volumes {
		if want := map[string]int64{"cache": 4096}[v.Name]; (v.Name == "cache" && v.Size != want) || (v.Name != "cache" && v.Size != -1) {
			t.Fatalf("legacy sizes: %+v", list.Volumes)
		}
	}

	// The disk usage fails: sizes unknown, the list still there.
	s.answer("GET /system/df", 500, map[string]string{"message": "a du failed"})
	list, err = call[helperapi.DockerVolumes](t, e.r, helperapi.ActionDockerVolumes, helperapi.Empty{})
	if err != nil || list.SizesKnown || len(list.Volumes) != 3 || list.Volumes[0].Size != -1 || list.Volumes[0].RefCount != -1 {
		t.Fatalf("no sizes: %+v %v", list, err)
	}

	s.answer("GET /volumes/cache", 200, map[string]any{"Name": "cache", "Driver": "local", "Options": map[string]string{"type": "tmpfs", "device": "tmpfs"}})
	d, err := call[helperapi.DockerVolumeDetail](t, e.r, helperapi.ActionDockerVolumeInspect, helperapi.DockerVolumeRef{Name: "cache"})
	if err != nil || d.Options["type"] != "tmpfs" || len(d.Users) != 1 {
		t.Fatalf("detail: %+v %v", d, err)
	}
	s.notFound("GET /volumes/gone", "get gone: no such volume")
	if _, err := call[helperapi.DockerVolumeDetail](t, e.r, helperapi.ActionDockerVolumeInspect, helperapi.DockerVolumeRef{Name: "gone"}); code(err) != helperapi.CodeDockerVolumeNotFound {
		t.Fatalf("missing: %v", err)
	}
}

// A new volume: a name not taken (the engine would hand back the volume
// that has it), the local driver, no options. Removing: not while a
// container, even a stopped one, mounts it.
func TestDockerVolumeCreateRemove(t *testing.T) {
	e, s := newStoreEnv(t)
	s.answer("GET /containers/json", 200, testContainers)
	s.answer("GET /volumes/cache", 200, map[string]any{"Name": "cache", "Driver": "local"})
	s.notFound("GET /volumes/fresh", "get fresh: no such volume")
	create := func(q helperapi.DockerVolumeCreate) (helperapi.DockerVolume, error) {
		return call[helperapi.DockerVolume](t, e.r, helperapi.ActionDockerVolumeCreate, q)
	}
	remove := func(name string) error {
		_, err := call[helperapi.Empty](t, e.r, helperapi.ActionDockerVolumeRemove, helperapi.DockerVolumeRef{Name: name})
		return err
	}
	if _, err := create(helperapi.DockerVolumeCreate{Name: "cache"}); code(err) != helperapi.CodeDockerVolumeExists {
		t.Fatalf("taken: %v", err)
	}
	if _, err := create(helperapi.DockerVolumeCreate{Name: "fresh", Labels: map[string]string{"com.docker.compose.project": "x"}}); code(err) != "validation.invalid" {
		t.Fatalf("Compose's label: %v", err)
	}
	if len(s.called("POST /volumes/create")) != 0 {
		t.Fatal("a refused volume reached the engine")
	}
	s.answer("POST /volumes/create", 201, map[string]any{"Name": "fresh", "Driver": "local", "Mountpoint": "/var/lib/docker/volumes/fresh/_data",
		"Scope": "local", "Labels": map[string]string{"team": "web"}})
	v, err := create(helperapi.DockerVolumeCreate{Name: "fresh", Labels: map[string]string{"team": "web"}})
	if err != nil || v.Name != "fresh" || v.Size != -1 || v.Users == nil || v.Labels["team"] != "web" {
		t.Fatalf("created: %+v %v", v, err)
	}
	if b := strings.TrimSpace(s.called("POST /volumes/create")[0].Body); b != `{"Driver":"local","DriverOpts":{},"Labels":{"team":"web"},"Name":"fresh"}` {
		t.Fatalf("create body: %s", b)
	}

	err = remove("cache")
	if he, _ := helperapi.AsError(err); he == nil || he.Code != helperapi.CodeDockerVolumeInUse || he.Params["containers"] != "worker" {
		t.Fatalf("in use: %v", err)
	}
	if err := remove("fresh"); code(err) != helperapi.CodeDockerVolumeNotFound {
		t.Fatalf("missing: %v", err)
	}
	s.answer("GET /volumes/fresh", 200, map[string]any{"Name": "fresh", "Driver": "local"})
	s.answer("DELETE /volumes/fresh", 204, "")
	if err := remove("fresh"); err != nil {
		t.Fatal(err)
	}
	if len(s.called("DELETE /volumes/fresh")) != 1 || len(s.called("DELETE /volumes/cache")) != 0 {
		t.Fatalf("calls: %v", s.paths())
	}
	// A container that took the volume in between: the engine refuses.
	s.answer("DELETE /volumes/fresh", 409, map[string]string{"message": "remove fresh: volume is in use - [c9]"})
	if err := remove("fresh"); code(err) != helperapi.CodeDockerEngine {
		t.Fatalf("race: %v", err)
	}
}

// The disk usage of an engine before API 1.52 (items only), summed up as
// the docker command does, and of a newer one (its own sums); what each
// cleanup would remove.
func TestDockerDiskUsage(t *testing.T) {
	legacy := `{
	  "LayersSize": 1000,
	  "Images": [
	    {"Id": "sha256:a1", "RepoTags": ["nginx:1.30"], "Size": 600, "SharedSize": 100, "Containers": 1},
	    {"Id": "sha256:a2", "RepoTags": ["<none>:<none>"], "Size": 300, "SharedSize": 100, "Containers": 0},
	    {"Id": "sha256:a3", "RepoTags": null, "Size": 50, "SharedSize": -1, "Containers": 0},
	    {"Id": "sha256:a4", "RepoTags": ["redis:8"], "Size": 150, "SharedSize": 0, "Containers": 0},
	    {"Id": "sha256:a5", "RepoTags": [], "Size": 70, "SharedSize": 0, "Containers": 1}
	  ],
	  "Containers": [
	    {"Id": "c1", "State": "running", "SizeRw": 10},
	    {"Id": "c2", "State": "exited", "SizeRw": 20},
	    {"Id": "c3", "State": "created", "SizeRw": -1},
	    {"Id": "c4", "State": "paused", "SizeRw": 5}
	  ],
	  "Volumes": [
	    {"Name": "data", "Labels": {}, "UsageData": {"Size": 4000, "RefCount": 1}},
	    {"Name": "old", "Labels": null, "UsageData": {"Size": 700, "RefCount": 0}},
	    {"Name": "eeee", "Labels": {"com.docker.volume.anonymous": ""}, "UsageData": {"Size": 300, "RefCount": 0}},
	    {"Name": "nfs", "Labels": {}, "UsageData": {"Size": -1, "RefCount": -1}}
	  ],
	  "BuildCache": [
	    {"ID": "b1", "InUse": true, "Shared": false, "Size": 30},
	    {"ID": "b2", "InUse": false, "Shared": false, "Size": 70},
	    {"ID": "b3", "InUse": false, "Shared": true, "Size": 500}
	  ]
	}`
	var df engineDF
	if err := json.Unmarshal([]byte(legacy), &df); err != nil {
		t.Fatal(err)
	}
	got := df.preview(2)
	want := helperapi.DockerDiskUsage{
		// In use: a1 (600 - 100 shared) and a5, untagged but used (70).
		Images:     helperapi.DockerDiskUsageKind{Count: 5, Active: 2, Size: 1000, Reclaimable: 430},
		Containers: helperapi.DockerDiskUsageKind{Count: 4, Active: 2, Size: 35, Reclaimable: 20},
		Volumes:    helperapi.DockerDiskUsageKind{Count: 4, Active: 1, Size: 5000, Reclaimable: 1000},
		BuildCache: helperapi.DockerDiskUsageKind{Count: 3, Active: 1, Size: 100, Reclaimable: 70},
		Prune: helperapi.DockerPrunePreview{
			Containers: helperapi.DockerPrunable{Count: 2, Size: 20},
			Networks:   helperapi.DockerPrunable{Count: 2},
			// a2 (300 - 100 shared) and a3 (no shared size known): a5 is
			// untagged but used.
			DanglingImages:   helperapi.DockerPrunable{Count: 2, Size: 250},
			UnusedImages:     helperapi.DockerPrunable{Count: 3, Size: 430},
			BuildCache:       helperapi.DockerPrunable{Count: 2, Size: 70},
			AnonymousVolumes: helperapi.DockerPrunable{Count: 1, Size: 300},
			UnusedVolumes:    helperapi.DockerPrunable{Count: 2, Size: 1000},
		},
	}
	if got != want {
		t.Fatalf("legacy:\n got %+v\nwant %+v", got, want)
	}

	// API 1.52 and later: the engine's sums, items when verbose.
	current := `{
	  "ImageUsage": {"TotalCount": 5, "ActiveCount": 2, "TotalSize": 9000, "Reclaimable": 4000,
	    "Items": [{"Id": "sha256:d1", "RepoTags": [], "Size": 800, "SharedSize": 0, "Containers": 0}]},
	  "ContainerUsage": {"TotalCount": 3, "ActiveCount": 1, "TotalSize": 60, "Reclaimable": 50,
	    "Items": [{"Id": "c1", "State": "running", "SizeRw": 10}, {"Id": "c2", "State": "exited", "SizeRw": 40}, {"Id": "c3", "State": "dead", "SizeRw": 10}]},
	  "VolumeUsage": {"TotalCount": 2, "ActiveCount": 1, "TotalSize": 900, "Reclaimable": 400, "Items": null},
	  "BuildCacheUsage": {"TotalCount": 4, "ActiveCount": 0, "TotalSize": 1200, "Reclaimable": 1200},
	  "LayersSize": 1, "Images": [], "Containers": [], "Volumes": [], "BuildCache": []
	}`
	df = engineDF{}
	if err := json.Unmarshal([]byte(current), &df); err != nil {
		t.Fatal(err)
	}
	got = df.preview(0)
	want = helperapi.DockerDiskUsage{
		Images:     helperapi.DockerDiskUsageKind{Count: 5, Active: 2, Size: 9000, Reclaimable: 4000},
		Containers: helperapi.DockerDiskUsageKind{Count: 3, Active: 1, Size: 60, Reclaimable: 50},
		Volumes:    helperapi.DockerDiskUsageKind{Count: 2, Active: 1, Size: 900, Reclaimable: 400},
		BuildCache: helperapi.DockerDiskUsageKind{Count: 4, Active: 0, Size: 1200, Reclaimable: 1200},
		Prune: helperapi.DockerPrunePreview{
			Containers:     helperapi.DockerPrunable{Count: 2, Size: 50},
			DanglingImages: helperapi.DockerPrunable{Count: 1, Size: 800},
			UnusedImages:   helperapi.DockerPrunable{Count: 3, Size: 4000},
			BuildCache:     helperapi.DockerPrunable{Count: 4, Size: 1200},
			// Without items, all unused volumes as the engine sums them;
			// which are anonymous is not known.
			UnusedVolumes: helperapi.DockerPrunable{Count: 1, Size: 400},
		},
	}
	if got != want {
		t.Fatalf("current:\n got %+v\nwant %+v", got, want)
	}
}

// The cleanup preview through the action: the networks a cleanup would
// remove are those without a running container, not the engine's own.
func TestDockerCleanupPreview(t *testing.T) {
	e, s := newStoreEnv(t)
	s.withNetworks()
	s.answer("GET /system/df", 200, map[string]any{"ImageUsage": map[string]any{"TotalCount": 1}, "ContainerUsage": map[string]any{},
		"VolumeUsage": map[string]any{}, "BuildCacheUsage": map[string]any{}})
	du, err := call[helperapi.DockerDiskUsage](t, e.r, helperapi.ActionDockerDiskUsage, helperapi.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	// lan (only a container never started) goes; shop_default (running)
	// stays; bridge, host and none are the engine's.
	if du.Prune.Networks.Count != 1 || du.Images.Count != 1 {
		t.Fatalf("preview: %+v", du)
	}
	if q := s.called("GET /system/df")[0].Query; q != "verbose=1" {
		t.Fatalf("df query: %s", q)
	}
}

// A cleanup removes the kinds asked for in the order of "docker system
// prune", with the filters each needs, logs what went and the space
// freed, and goes on past a kind that fails.
func TestDockerPrune(t *testing.T) {
	e, s := newStoreEnv(t)
	s.answer("GET /containers/json", 200, testContainers)
	s.answer("POST /containers/prune", 200, map[string]any{"ContainersDeleted": []string{"c3" + strings.Repeat("c", 62)}, "SpaceReclaimed": 2048})
	s.answer("POST /networks/prune", 200, map[string]any{"NetworksDeleted": []string{"lan"}})
	s.answer("POST /volumes/prune", 200, map[string]any{"VolumesDeleted": []string{"old", "eeee"}, "SpaceReclaimed": 1000})
	s.answer("POST /images/prune", 200, map[string]any{"ImagesDeleted": []map[string]string{{"Untagged": "redis:8"}, {"Deleted": "sha256:" + strings.Repeat("d", 64)},
		{"Deleted": "sha256:" + strings.Repeat("f", 64)}}, "SpaceReclaimed": 3_500_000})
	s.answer("POST /build/prune", 200, map[string]any{"CachesDeleted": []string{"b2", "b3"}, "SpaceReclaimed": 1_250_000_000})

	op, log := e.runOp(t, helperapi.ActionDockerPrune, helperapi.DockerPruneRequest{Containers: true, Networks: true, Images: helperapi.DockerPruneUnused,
		BuildCache: true, Volumes: helperapi.DockerPruneAllVolumes})
	if op.State != helperapi.OpSucceeded {
		t.Fatalf("cleanup: %+v\n%s", op, log)
	}
	prunes := slices.DeleteFunc(s.paths(), func(p string) bool { return !strings.HasSuffix(p, "/prune") })
	if strings.Join(prunes, ",") != "POST /containers/prune,POST /networks/prune,POST /volumes/prune,POST /images/prune,POST /build/prune" {
		t.Fatalf("order: %v", prunes)
	}
	if q := s.called("POST /volumes/prune")[0].Query; q != "filters=%7B%22all%22%3A%5B%22true%22%5D%7D" {
		t.Fatalf("volumes query: %s", q)
	}
	if q := s.called("POST /images/prune")[0].Query; q != "filters=%7B%22dangling%22%3A%5B%22false%22%5D%7D" {
		t.Fatalf("images query: %s", q)
	}
	if q := s.called("POST /build/prune")[0].Query; q != "all=true" {
		t.Fatalf("build cache query: %s", q)
	}
	for _, want := range []string{"tool (c3cccccccccc)", "- lan", "- old", "untagged redis:8", "deleted dddddddddddd", "2 build cache records removed",
		"2.05 kB freed", "1.25 GB freed", "named ones too", "Freed 1.25 GB in all"} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %q:\n%s", want, log)
		}
	}
	var r helperapi.DockerPruneResult
	_ = json.Unmarshal(op.Result, &r)
	if r != (helperapi.DockerPruneResult{Containers: 1, Networks: 1, Volumes: 2, Images: 2, BuildCache: 2, SpaceReclaimed: 1_253_503_048}) {
		t.Fatalf("result: %+v", r)
	}

	// Anonymous volumes and dangling images: the engine's defaults, no
	// filters; a kind that fails does not stop the others.
	s.mu.Lock()
	s.calls = nil
	s.mu.Unlock()
	s.answer("POST /volumes/prune", 500, map[string]string{"message": "a volume plugin failed"})
	op, log = e.runOp(t, helperapi.ActionDockerPrune, helperapi.DockerPruneRequest{Volumes: helperapi.DockerPruneAnonymous, Images: helperapi.DockerPruneDangling})
	if op.State != helperapi.OpFailed || op.Error == nil || op.Error.Code != helperapi.CodeDockerEngine {
		t.Fatalf("failed kind: %+v", op)
	}
	if q := s.called("POST /volumes/prune")[0].Query; q != "" {
		t.Fatalf("anonymous volumes query: %s", q)
	}
	if c := s.called("POST /images/prune"); len(c) != 1 || c[0].Query != "" {
		t.Fatalf("images after a failure: %+v", c)
	}
	if !strings.Contains(log, "Removing unused anonymous volumes failed: a volume plugin failed") || !strings.Contains(log, "Removing dangling images.") {
		t.Fatalf("log:\n%s", log)
	}
	if len(s.called("POST /containers/prune")) != 0 || len(s.called("POST /build/prune")) != 0 {
		t.Fatalf("kinds not asked for: %v", s.paths())
	}

	// Nothing asked for: refused before anything starts.
	if _, err := call[helperapi.OpRef](t, e.r, helperapi.ActionDockerPrune, helperapi.DockerPruneRequest{}); code(err) != "validation.invalid" {
		t.Fatalf("nothing: %v", err)
	}
}

func TestCleanupSize(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", -1: "0 B", 999: "999 B", 1000: "1 kB", 2048: "2.05 kB", 1_500_000: "1.5 MB",
		10_000_000_000: "10 GB", 1_250_000_000: "1.25 GB"} {
		if got := cleanupSize(n); got != want {
			t.Errorf("%d: %q, want %q", n, got, want)
		}
	}
}
