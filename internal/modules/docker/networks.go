// SPDX-License-Identifier: AGPL-3.0-only

package docker

import (
	"errors"
	"net/http"
	"time"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
	"github.com/Kobayashi-classmate/Cairn/internal/modules/modutil"
)

// Networks: listed with their containers for everyone who sees Docker;
// created, removed, and containers connected and disconnected by those
// who manage it. Every change is audited (docker.network.*).

func (m *Module) networkRoutes(r *api.Router) {
	r.Handle("GET /api/v1/docker/networks", m.listNetworks, api.Require(Read),
		doc("Networks with their subnets and the containers on them, running or stopped"),
		api.Returns(200, helperapi.DockerNetworks{}))
	r.Handle("GET /api/v1/docker/networks/{network}", m.getNetwork, api.Require(Read),
		doc("One network by name or ID, with its options and containers"),
		api.Returns(200, helperapi.DockerNetworkDetail{}))
	r.Handle("POST /api/v1/docker/networks", m.createNetwork, api.Require(Manage), api.Body(helperapi.DockerNetworkCreate{}),
		doc("Create a bridge network, with an IPv4 subnet and gateway perhaps (refused when the subnet overlaps another network or one of the server's addresses or routes), internal perhaps"),
		api.Returns(201, helperapi.DockerNetwork{}))
	r.Handle("DELETE /api/v1/docker/networks/{network}", m.removeNetwork, api.Require(Manage),
		doc("Remove a network no container is on, running or stopped; the engine's own networks stay"),
		api.Returns(200, struct{}{}))
	r.Handle("POST /api/v1/docker/networks/{network}/connect", m.connectNetwork, api.Require(Manage), api.Body(networkMemberBody{}),
		doc("Connect a container to a network, with an alias perhaps (not on the default bridge)"),
		api.Returns(200, struct{}{}))
	r.Handle("POST /api/v1/docker/networks/{network}/disconnect", m.disconnectNetwork, api.Require(Manage), api.Body(networkMemberBody{}),
		doc("Disconnect a container from a network"),
		api.Returns(200, struct{}{}))
}

// networkMemberBody names the container a network takes or lets go.
type networkMemberBody struct {
	Container string `json:"container"`
	// Alias is another name the network's containers reach it by
	// (connect only).
	Alias string `json:"alias,omitempty"`
}

// storageCallLimit bounds the synchronous network and volume actions.
const storageCallLimit = 60 * time.Second

// storageNotFound answers the "no such network" and "no such volume" errors of
// the helper with 404.
func storageNotFound(err error) error {
	var ae *api.Error
	if errors.As(err, &ae) && (ae.Code == helperapi.CodeDockerNetworkNotFound || ae.Code == helperapi.CodeDockerVolumeNotFound) {
		ae.Status = http.StatusNotFound
	}
	return err
}

// auditedStorage runs a change, records it with params (whatever its result)
// and gives back its error.
func (m *Module) auditedStorage(r *http.Request, action string, params map[string]any, change func() error) error {
	err := storageNotFound(change())
	result := "ok"
	if err != nil {
		result = modutil.ErrorCode(err)
	}
	modutil.Audit(r, m.DB, m.Log, modutil.ActorOf(r), action, result, params)
	return err
}

func (m *Module) listNetworks(w http.ResponseWriter, r *http.Request) error {
	var list helperapi.DockerNetworks
	if err := m.call(r, helperapi.ActionDockerNetworks, nil, &list, storageCallLimit); err != nil {
		return err
	}
	if list.Networks == nil {
		list.Networks = []helperapi.DockerNetwork{}
	}
	return api.WriteJSON(w, http.StatusOK, list)
}

func (m *Module) getNetwork(w http.ResponseWriter, r *http.Request) error {
	q := helperapi.DockerNetworkRef{Network: r.PathValue("network")}
	if err := validation(q); err != nil {
		return err
	}
	var n helperapi.DockerNetworkDetail
	if err := storageNotFound(m.call(r, helperapi.ActionDockerNetworkInspect, q, &n, storageCallLimit)); err != nil {
		return err
	}
	return api.WriteJSON(w, http.StatusOK, n)
}

func (m *Module) createNetwork(w http.ResponseWriter, r *http.Request) error {
	var q helperapi.DockerNetworkCreate
	if err := api.DecodeJSON(r, &q); err != nil {
		return err
	}
	if err := validation(q); err != nil {
		return err
	}
	params := map[string]any{"name": q.Name, "internal": q.Internal}
	if q.Subnet != "" {
		params["subnet"] = q.Subnet
	}
	if q.Gateway != "" {
		params["gateway"] = q.Gateway
	}
	if len(q.Labels) > 0 {
		params["labels"] = len(q.Labels)
	}
	var n helperapi.DockerNetwork
	if err := m.auditedStorage(r, "docker.network.create", params, func() error {
		return m.call(r, helperapi.ActionDockerNetworkCreate, q, &n, storageCallLimit)
	}); err != nil {
		return err
	}
	return api.WriteJSON(w, http.StatusCreated, n)
}

func (m *Module) removeNetwork(w http.ResponseWriter, r *http.Request) error {
	q := helperapi.DockerNetworkRef{Network: r.PathValue("network")}
	if err := validation(q); err != nil {
		return err
	}
	if err := m.auditedStorage(r, "docker.network.remove", map[string]any{"name": q.Network}, func() error {
		return m.call(r, helperapi.ActionDockerNetworkRemove, q, nil, storageCallLimit)
	}); err != nil {
		return err
	}
	return api.WriteJSON(w, http.StatusOK, struct{}{})
}

func (m *Module) connectNetwork(w http.ResponseWriter, r *http.Request) error {
	var body networkMemberBody
	if err := api.DecodeJSON(r, &body); err != nil {
		return err
	}
	q := helperapi.DockerNetworkConnect{Network: r.PathValue("network"), Container: body.Container, Alias: body.Alias}
	if err := validation(q); err != nil {
		return err
	}
	params := map[string]any{"network": q.Network, "container": q.Container}
	if q.Alias != "" {
		params["alias"] = q.Alias
	}
	if err := m.auditedStorage(r, "docker.network.connect", params, func() error {
		return m.call(r, helperapi.ActionDockerNetworkConnect, q, nil, storageCallLimit)
	}); err != nil {
		return err
	}
	return api.WriteJSON(w, http.StatusOK, struct{}{})
}

func (m *Module) disconnectNetwork(w http.ResponseWriter, r *http.Request) error {
	var body networkMemberBody
	if err := api.DecodeJSON(r, &body); err != nil {
		return err
	}
	if body.Alias != "" {
		return api.NewError(http.StatusBadRequest, "validation.invalid", map[string]any{"field": "alias", "rule": "unexpected"})
	}
	q := helperapi.DockerNetworkDisconnect{Network: r.PathValue("network"), Container: body.Container}
	if err := validation(q); err != nil {
		return err
	}
	if err := m.auditedStorage(r, "docker.network.disconnect", map[string]any{"network": q.Network, "container": q.Container}, func() error {
		return m.call(r, helperapi.ActionDockerNetworkDisconnect, q, nil, storageCallLimit)
	}); err != nil {
		return err
	}
	return api.WriteJSON(w, http.StatusOK, struct{}{})
}
