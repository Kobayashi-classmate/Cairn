// SPDX-License-Identifier: AGPL-3.0-only

package docker

import (
	"net/http"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// exposureRoutes serve, read only, what the firewall does with the ports
// running containers publish, for the container and Compose views; the
// firewall page opens and closes them (firewall.manage).
func (m *Module) exposureRoutes(r *api.Router) {
	r.Handle("GET /api/v1/docker/exposure", m.exposure, api.Require(Read),
		doc("The ports running containers publish, and whether the firewall lets other hosts reach them"),
		api.Returns(200, helperapi.FirewallDockerPorts{}))
}

func (m *Module) exposure(w http.ResponseWriter, r *http.Request) error {
	var out helperapi.FirewallDockerPorts
	if err := m.call(r, helperapi.ActionFirewallDockerPorts, nil, &out, 30*time.Second); err != nil {
		return err
	}
	if out.Ports == nil {
		out.Ports = []helperapi.FirewallDockerPort{}
	}
	return api.WriteJSON(w, http.StatusOK, out)
}
