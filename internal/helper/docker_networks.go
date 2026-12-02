// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"math/bits"
	"net"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/Kobayashi-classmate/Cairn/internal/docker"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// Docker networks: listed with the containers on them (running or
// stopped: a stopped container keeps its place and gets an address again
// when it starts), bridge networks created, containers connected and
// disconnected, unused networks removed. The engine's own networks stay,
// and a network a container is on stays until the container leaves it.
//
// A new network's subnet must not overlap another network's (the engine
// refuses that too, less clearly) nor the server's own addresses and
// routes: the bridge would take those addresses over, and the server
// would lose its way to them (its LAN, a VPN).

func registerDockerNetworks(r *Registry, d *Docker) {
	Register(r, helperapi.ActionDockerNetworks, func(ctx context.Context, _ helperapi.Caller, _ helperapi.Empty) (helperapi.DockerNetworks, error) {
		return d.netList(ctx)
	})
	Register(r, helperapi.ActionDockerNetworkInspect, func(ctx context.Context, _ helperapi.Caller, q helperapi.DockerNetworkRef) (helperapi.DockerNetworkDetail, error) {
		return d.netDetail(ctx, q.Network)
	})
	Register(r, helperapi.ActionDockerNetworkCreate, d.netCreate)
	Register(r, helperapi.ActionDockerNetworkRemove, func(ctx context.Context, _ helperapi.Caller, q helperapi.DockerNetworkRef) (helperapi.Empty, error) {
		return helperapi.Empty{}, d.netRemove(ctx, q)
	})
	Register(r, helperapi.ActionDockerNetworkConnect, func(ctx context.Context, _ helperapi.Caller, q helperapi.DockerNetworkConnect) (helperapi.Empty, error) {
		return helperapi.Empty{}, d.netConnect(ctx, q)
	})
	Register(r, helperapi.ActionDockerNetworkDisconnect, func(ctx context.Context, _ helperapi.Caller, q helperapi.DockerNetworkDisconnect) (helperapi.Empty, error) {
		return helperapi.Empty{}, d.netDisconnect(ctx, q)
	})
}

// netObject is a network as the engine describes it (GET /networks,
// GET /networks/{id}), the fields the panel reads.
type netObject struct {
	ID         string `json:"Id"`
	Name       string `json:"Name"`
	Created    string `json:"Created"`
	Scope      string `json:"Scope"`
	Driver     string `json:"Driver"`
	EnableIPv6 bool   `json:"EnableIPv6"`
	IPAM       struct {
		Driver string `json:"Driver"`
		Config []struct {
			Subnet  string `json:"Subnet"`
			Gateway string `json:"Gateway"`
		} `json:"Config"`
	} `json:"IPAM"`
	Internal   bool              `json:"Internal"`
	Attachable bool              `json:"Attachable"`
	Options    map[string]string `json:"Options"`
	Labels     map[string]string `json:"Labels"`
}

// ctrRefs is a container as the engine's list has it (GET
// /containers/json?all=1), the fields networks and volumes read: its
// networks and its mounts.
type ctrRefs struct {
	ID              string   `json:"Id"`
	Names           []string `json:"Names"`
	State           string   `json:"State"`
	NetworkSettings struct {
		Networks map[string]struct {
			NetworkID         string   `json:"NetworkID"`
			IPAddress         string   `json:"IPAddress"`
			GlobalIPv6Address string   `json:"GlobalIPv6Address"`
			Aliases           []string `json:"Aliases"`
		} `json:"Networks"`
	} `json:"NetworkSettings"`
	Mounts []struct {
		Type        string `json:"Type"`
		Name        string `json:"Name"`
		Destination string `json:"Destination"`
		RW          bool   `json:"RW"`
	} `json:"Mounts"`
}

// name is the container's name, without the engine's leading "/".
func (c ctrRefs) name() string {
	if len(c.Names) == 0 {
		return objShortID(c.ID)
	}
	return strings.TrimPrefix(c.Names[0], "/")
}

// objShortID is an object's ID as the docker command prints it.
func objShortID(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// containerRefs lists every container, running or not, with its networks
// and mounts.
func containerRefs(ctx context.Context, c *docker.Client) ([]ctrRefs, error) {
	var list []ctrRefs
	if err := c.GetJSON(ctx, "/containers/json", url.Values{"all": {"1"}}, &list); err != nil {
		return nil, engineErr(err)
	}
	return list, nil
}

// withAliases fills in the aliases of the containers' network endpoints:
// the engine's container list leaves them out, only a container's own
// details have them.
func withAliases(ctx context.Context, c *docker.Client, refs []ctrRefs) {
	for i := range refs {
		if len(refs[i].NetworkSettings.Networks) == 0 {
			continue
		}
		// Only the endpoints: a container's details have its state as an
		// object, where the list has a word.
		var detail struct {
			NetworkSettings struct {
				Networks map[string]struct {
					Aliases []string `json:"Aliases"`
				} `json:"Networks"`
			} `json:"NetworkSettings"`
		}
		if err := c.GetJSON(ctx, "/containers/"+refs[i].ID+"/json", nil, &detail); err != nil {
			continue // gone meanwhile: listed without aliases
		}
		for name, ep := range refs[i].NetworkSettings.Networks {
			if in, ok := detail.NetworkSettings.Networks[name]; ok && len(in.Aliases) > 0 {
				ep.Aliases = in.Aliases
				refs[i].NetworkSettings.Networks[name] = ep
			}
		}
	}
}

// hasEndpoints reports a container state in which the container has its
// network endpoints (the engine's "docker system prune" spares these).
func hasEndpoints(state string) bool {
	return state == "running" || state == "paused" || state == "restarting"
}

// netMembers are the containers on network n.
func netMembers(n netObject, refs []ctrRefs) []helperapi.DockerNetworkMember {
	out := []helperapi.DockerNetworkMember{}
	for _, c := range refs {
		for name, ep := range c.NetworkSettings.Networks {
			if (ep.NetworkID == "" || ep.NetworkID != n.ID) && name != n.Name {
				continue
			}
			aliases := ep.Aliases
			if aliases == nil {
				aliases = []string{}
			}
			out = append(out, helperapi.DockerNetworkMember{ID: c.ID, Name: c.name(), State: c.State, IPv4: ep.IPAddress,
				IPv6: ep.GlobalIPv6Address, Aliases: aliases})
			break
		}
	}
	slices.SortFunc(out, func(a, b helperapi.DockerNetworkMember) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// netOf is a network as the list shows it.
func netOf(n netObject, refs []ctrRefs) helperapi.DockerNetwork {
	out := helperapi.DockerNetwork{ID: n.ID, Name: n.Name, Driver: n.Driver, Scope: n.Scope, Created: n.Created,
		IPAM: []helperapi.DockerIPAM{}, Internal: n.Internal, IPv6: n.EnableIPv6, Builtin: helperapi.DockerBuiltinNetwork(n.Name),
		Project: n.Labels[helperapi.DockerLabelComposeProject], Labels: n.Labels, Containers: netMembers(n, refs)}
	for _, cfg := range n.IPAM.Config {
		if cfg.Subnet != "" {
			out.IPAM = append(out.IPAM, helperapi.DockerIPAM{Subnet: cfg.Subnet, Gateway: cfg.Gateway})
		}
	}
	if out.Labels == nil {
		out.Labels = map[string]string{}
	}
	return out
}

// getNetObjects asks the engine for its networks.
func getNetObjects(ctx context.Context, c *docker.Client) ([]netObject, error) {
	var nets []netObject
	if err := c.GetJSON(ctx, "/networks", nil, &nets); err != nil {
		return nil, engineErr(err)
	}
	return nets, nil
}

// getNetObject asks the engine for one network, by name or ID.
func getNetObject(ctx context.Context, c *docker.Client, ref string) (netObject, error) {
	var n netObject
	if err := c.GetJSON(ctx, "/networks/"+url.PathEscape(ref), nil, &n); err != nil {
		if docker.IsNotFound(err) {
			return n, dockerErr(helperapi.CodeDockerNetworkNotFound, map[string]any{"name": ref})
		}
		return n, engineErr(err)
	}
	return n, nil
}

// netList lists the networks with their containers.
func (d *Docker) netList(ctx context.Context) (helperapi.DockerNetworks, error) {
	c, err := d.Engine(ctx)
	if err != nil {
		return helperapi.DockerNetworks{}, err
	}
	nets, err := getNetObjects(ctx, c)
	if err != nil {
		return helperapi.DockerNetworks{}, err
	}
	refs, err := containerRefs(ctx, c)
	if err != nil {
		return helperapi.DockerNetworks{}, err
	}
	withAliases(ctx, c, refs)
	out := helperapi.DockerNetworks{Networks: make([]helperapi.DockerNetwork, 0, len(nets))}
	for _, n := range nets {
		out.Networks = append(out.Networks, netOf(n, refs))
	}
	slices.SortFunc(out.Networks, func(a, b helperapi.DockerNetwork) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// netDetail describes one network.
func (d *Docker) netDetail(ctx context.Context, ref string) (helperapi.DockerNetworkDetail, error) {
	c, err := d.Engine(ctx)
	if err != nil {
		return helperapi.DockerNetworkDetail{}, err
	}
	n, err := getNetObject(ctx, c, ref)
	if err != nil {
		return helperapi.DockerNetworkDetail{}, err
	}
	refs, err := containerRefs(ctx, c)
	if err != nil {
		return helperapi.DockerNetworkDetail{}, err
	}
	withAliases(ctx, c, refs)
	out := helperapi.DockerNetworkDetail{DockerNetwork: netOf(n, refs), Attachable: n.Attachable, IPAMDriver: n.IPAM.Driver, Options: n.Options}
	if out.Options == nil {
		out.Options = map[string]string{}
	}
	return out, nil
}

// netCreate creates a bridge network: its name not taken, its subnet
// (when one is given) clear of the other networks' and of the server's own
// addresses and routes.
func (d *Docker) netCreate(ctx context.Context, _ helperapi.Caller, q helperapi.DockerNetworkCreate) (helperapi.DockerNetwork, error) {
	if strings.Contains(q.Name, "..") {
		// The engine's paths cannot carry it: the panel could not remove
		// the network again.
		return helperapi.DockerNetwork{}, &helperapi.Error{Code: "validation.invalid", Params: map[string]any{"field": "name", "rule": "pattern"}}
	}
	c, err := d.Engine(ctx)
	if err != nil {
		return helperapi.DockerNetwork{}, err
	}
	nets, err := getNetObjects(ctx, c)
	if err != nil {
		return helperapi.DockerNetwork{}, err
	}
	for _, n := range nets {
		if n.Name == q.Name {
			return helperapi.DockerNetwork{}, dockerErr(helperapi.CodeDockerNetworkExists, map[string]any{"name": q.Name})
		}
	}
	ipam := map[string]any{"Driver": "default"}
	if q.Subnet != "" {
		if err := d.netCheckSubnet(q.Subnet, nets); err != nil {
			return helperapi.DockerNetwork{}, err
		}
		cfg := map[string]string{"Subnet": q.Subnet}
		if q.Gateway != "" {
			cfg["Gateway"] = q.Gateway
		}
		ipam["Config"] = []map[string]string{cfg}
	}
	labels := q.Labels
	if labels == nil {
		labels = map[string]string{}
	}
	body := map[string]any{"Name": q.Name, "Driver": "bridge", "Internal": q.Internal, "Attachable": false,
		"EnableIPv6": false, "Labels": labels, "IPAM": ipam}
	var created struct {
		ID      string `json:"Id"`
		Warning string `json:"Warning"`
	}
	if err := c.PostJSON(ctx, "/networks/create", nil, body, &created); err != nil {
		if docker.IsConflict(err) {
			return helperapi.DockerNetwork{}, dockerErr(helperapi.CodeDockerNetworkExists, map[string]any{"name": q.Name})
		}
		return helperapi.DockerNetwork{}, engineErr(err)
	}
	d.Log.Info("docker network created", "name", q.Name, "id", objShortID(created.ID), "subnet", q.Subnet, "internal", q.Internal)
	n, err := getNetObject(ctx, c, created.ID)
	if err != nil {
		return helperapi.DockerNetwork{ID: created.ID, Name: q.Name, Driver: "bridge", IPAM: []helperapi.DockerIPAM{}, Internal: q.Internal,
			Labels: labels, Containers: []helperapi.DockerNetworkMember{}}, nil
	}
	return netOf(n, nil), nil
}

// netCheckSubnet refuses a subnet that overlaps another network's, or one of
// the server's addresses or routes.
func (d *Docker) netCheckSubnet(subnet string, nets []netObject) error {
	p, ok := helperapi.ParseDockerSubnet(subnet)
	if !ok {
		return &helperapi.Error{Code: "validation.invalid", Params: map[string]any{"field": "subnet", "rule": "cidr"}}
	}
	for _, n := range nets {
		for _, cfg := range n.IPAM.Config {
			if helperapi.DockerSubnetsOverlap(subnet, cfg.Subnet) {
				return dockerErr(helperapi.CodeDockerSubnetOverlap, map[string]any{"subnet": subnet, "network": n.Name, "networkSubnet": cfg.Subnet})
			}
		}
	}
	host, err := dockerHostNets()
	if err != nil {
		// The engine still refuses what overlaps its own networks.
		d.Log.Warn("the server's addresses and routes are unknown", "err", err)
	}
	for _, h := range host {
		if h.Overlaps(p) {
			return dockerErr(helperapi.CodeDockerSubnetHost, map[string]any{"subnet": subnet, "host": h.String()})
		}
	}
	return nil
}

// dockerHostNets are the server's IPv4 networks: those of its addresses
// and those of its routes but the default one. A variable for tests.
var dockerHostNets = func() ([]netip.Prefix, error) {
	var out []netip.Prefix
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(ipn.IP)
		ones, size := ipn.Mask.Size()
		if !ok || !ip.Unmap().Is4() || size == 0 {
			continue
		}
		if size == 128 {
			ones -= 96
		}
		out = append(out, netip.PrefixFrom(ip.Unmap(), ones).Masked())
	}
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return out, err
	}
	defer func() { _ = f.Close() }()
	routes, err := parseProcRoutes(f)
	return append(out, routes...), err
}

// parseProcRoutes reads /proc/net/route: the destinations of the routes that
// are up, but the default route. The kernel prints addresses and masks as
// the hexadecimal of a 32-bit word in the machine's byte order.
func parseProcRoutes(r io.Reader) ([]netip.Prefix, error) {
	var out []netip.Prefix
	sc := bufio.NewScanner(r)
	first := true
	for sc.Scan() {
		if first {
			first = false
			continue
		}
		f := strings.Fields(sc.Text())
		if len(f) < 8 {
			continue
		}
		flags, err1 := strconv.ParseUint(f[3], 16, 32)
		dest, err2 := routeWord(f[1])
		mask, err3 := routeWord(f[7])
		if err1 != nil || err2 != nil || err3 != nil || flags&0x1 == 0 {
			continue
		}
		m := binary.BigEndian.Uint32(mask[:])
		if m == 0 || bits.LeadingZeros32(^m) != bits.OnesCount32(m) {
			continue
		}
		out = append(out, netip.PrefixFrom(netip.AddrFrom4(dest), bits.OnesCount32(m)).Masked())
	}
	return out, sc.Err()
}

// routeWord turns a word of /proc/net/route into the address bytes in
// network order.
func routeWord(s string) ([4]byte, error) {
	var out [4]byte
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 4 {
		return out, errors.New("bad word")
	}
	binary.NativeEndian.PutUint32(out[:], binary.BigEndian.Uint32(b))
	return out, nil
}

// netRemove removes a network no container is on, running or
// stopped (the engine would leave the stopped ones unable to start).
func (d *Docker) netRemove(ctx context.Context, q helperapi.DockerNetworkRef) error {
	c, err := d.Engine(ctx)
	if err != nil {
		return err
	}
	n, err := getNetObject(ctx, c, q.Network)
	if err != nil {
		return err
	}
	if helperapi.DockerBuiltinNetwork(n.Name) {
		return dockerErr(helperapi.CodeDockerNetworkBuiltin, map[string]any{"name": n.Name})
	}
	refs, err := containerRefs(ctx, c)
	if err != nil {
		return err
	}
	if members := netMembers(n, refs); len(members) > 0 {
		names := make([]string, 0, len(members))
		for _, m := range members {
			names = append(names, m.Name)
		}
		return dockerErr(helperapi.CodeDockerNetworkInUse, map[string]any{"name": n.Name, "containers": objNameList(names), "count": len(names)})
	}
	if err := c.Delete(ctx, "/networks/"+url.PathEscape(n.ID), nil); err != nil {
		if docker.IsNotFound(err) {
			return dockerErr(helperapi.CodeDockerNetworkNotFound, map[string]any{"name": q.Network})
		}
		return engineErr(err)
	}
	d.Log.Info("docker network removed", "name", n.Name, "id", objShortID(n.ID))
	return nil
}

// objNameList names up to 5 objects, ending with "…" when there are more
// (the count goes with it).
func objNameList(names []string) string {
	if len(names) > 5 {
		return strings.Join(names[:5], ", ") + ", …"
	}
	return strings.Join(names, ", ")
}

// memberNetObject finds the network a container joins or leaves: not host
// or none, whose containers the engine does not move.
func memberNetObject(ctx context.Context, c *docker.Client, ref string) (netObject, error) {
	n, err := getNetObject(ctx, c, ref)
	if err != nil {
		return n, err
	}
	if n.Name == helperapi.DockerNetworkHost || n.Name == helperapi.DockerNetworkNone {
		return n, dockerErr(helperapi.CodeDockerNetworkBuiltin, map[string]any{"name": n.Name})
	}
	return n, nil
}

// netConnect connects a container to a network, with an alias
// perhaps.
func (d *Docker) netConnect(ctx context.Context, q helperapi.DockerNetworkConnect) error {
	c, err := d.Engine(ctx)
	if err != nil {
		return err
	}
	n, err := memberNetObject(ctx, c, q.Network)
	if err != nil {
		return err
	}
	endpoint := map[string]any{}
	if q.Alias != "" {
		if n.Name == helperapi.DockerNetworkBridge {
			// The default bridge has no names (Validate checks the name
			// given; this the network it turned out to be).
			return &helperapi.Error{Code: "validation.invalid", Params: map[string]any{"field": "alias", "rule": "unexpected"}}
		}
		endpoint["Aliases"] = []string{q.Alias}
	}
	body := map[string]any{"Container": q.Container, "EndpointConfig": endpoint}
	if err := c.PostJSON(ctx, "/networks/"+url.PathEscape(n.ID)+"/connect", nil, body, nil); err != nil {
		return engineErr(err)
	}
	d.Log.Info("docker network connected", "network", n.Name, "container", q.Container, "alias", q.Alias)
	return nil
}

// netDisconnect disconnects a container from a network.
func (d *Docker) netDisconnect(ctx context.Context, q helperapi.DockerNetworkDisconnect) error {
	c, err := d.Engine(ctx)
	if err != nil {
		return err
	}
	n, err := memberNetObject(ctx, c, q.Network)
	if err != nil {
		return err
	}
	body := map[string]any{"Container": q.Container, "Force": false}
	if err := c.PostJSON(ctx, "/networks/"+url.PathEscape(n.ID)+"/disconnect", nil, body, nil); err != nil {
		return engineErr(err)
	}
	d.Log.Info("docker network disconnected", "network", n.Name, "container", q.Container)
	return nil
}
