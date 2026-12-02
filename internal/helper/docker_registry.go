// SPDX-License-Identifier: AGPL-3.0-only

package helper

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Kobayashi-classmate/Cairn/internal/docker"
	"github.com/Kobayashi-classmate/Cairn/internal/helperapi"
)

// Registry logins. The engine checks credentials (/auth) but keeps none:
// the helper keeps them, root only, in Docker's own config.json format in
// its state directory, so that "docker compose" (DOCKER_CONFIG) and the
// helper's own pulls (RegistryAuth) use the same logins. The web process
// only ever sees servers and user names.

// dockerConfigFile is Docker's config.json, the part the helper writes.
type dockerConfigFile struct {
	Auths map[string]dockerAuth `json:"auths"`
}

// dockerAuth is one login: "user:password" base64-encoded, as Docker's
// tools write it; a registry that answered with an identity token has
// that instead of the password.
type dockerAuth struct {
	Auth          string `json:"auth,omitempty"`
	IdentityToken string `json:"identitytoken,omitempty"`
}

// credentials decodes a login.
func (a dockerAuth) credentials() (user, password string, ok bool) {
	raw, err := base64.StdEncoding.DecodeString(a.Auth)
	if err != nil {
		return "", "", false
	}
	return strings.Cut(string(raw), ":")
}

// registryKey is the key a registry's login is kept under: Docker Hub's is
// the one Docker's tools use.
func registryKey(server string) string {
	if server == helperapi.DockerHub {
		return helperapi.DockerHubServer
	}
	return server
}

// registryName is the registry a key names, as the panel shows it.
func registryName(key string) string {
	if key == helperapi.DockerHubServer {
		return helperapi.DockerHub
	}
	return key
}

func (d *Docker) configPath() string { return filepath.Join(d.stateDir(), "config.json") }

// readConfig reads the logins; d.mu is held. A missing file has none.
func (d *Docker) readConfig() (dockerConfigFile, error) {
	cfg := dockerConfigFile{Auths: map[string]dockerAuth{}}
	data, err := os.ReadFile(d.configPath())
	if errors.Is(err, fs.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, err
	}
	if cfg.Auths == nil {
		cfg.Auths = map[string]dockerAuth{}
	}
	return cfg, nil
}

// writeConfig replaces the logins; d.mu is held.
func (d *Docker) writeConfig(cfg dockerConfigFile) error {
	if err := privateDir(d.stateDir()); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAs(d.configPath(), append(data, '\n'), 0o600)
}

// Registries lists the saved logins: servers and user names.
func (d *Docker) Registries() (helperapi.DockerRegistries, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	cfg, err := d.readConfig()
	if err != nil {
		return helperapi.DockerRegistries{}, err
	}
	out := helperapi.DockerRegistries{Registries: []helperapi.DockerRegistry{}}
	for key, a := range cfg.Auths {
		user, _, _ := a.credentials()
		out.Registries = append(out.Registries, helperapi.DockerRegistry{Server: registryName(key), Username: user})
	}
	slices.SortFunc(out.Registries, func(a, b helperapi.DockerRegistry) int { return strings.Compare(a.Server, b.Server) })
	return out, nil
}

// login has the engine check the credentials with the registry and keeps
// them when it accepts them.
func (d *Docker) login(ctx context.Context, _ helperapi.Caller, req helperapi.DockerLoginRequest) (helperapi.DockerRegistry, error) {
	c, err := d.Engine(ctx)
	if err != nil {
		return helperapi.DockerRegistry{}, err
	}
	key := registryKey(req.Server)
	ask, cancel := context.WithTimeout(ctx, dockerLoginLimit)
	defer cancel()
	res, err := c.Auth(ask, docker.AuthConfig{Username: req.Username, Password: req.Password, ServerAddress: key})
	if err != nil {
		var de *docker.Error
		if errors.As(err, &de) {
			// The engine's message names the registry and its answer,
			// never the password.
			return helperapi.DockerRegistry{}, dockerErr(helperapi.CodeDockerLoginFailed, map[string]any{"server": req.Server,
				"status": de.Status, "message": tailString(de.Message, 400)})
		}
		return helperapi.DockerRegistry{}, engineErr(err)
	}
	entry := dockerAuth{Auth: base64.StdEncoding.EncodeToString([]byte(req.Username + ":" + req.Password))}
	if res.IdentityToken != "" {
		// As Docker's tools do: the token instead of the password.
		entry = dockerAuth{Auth: base64.StdEncoding.EncodeToString([]byte(req.Username + ":")), IdentityToken: res.IdentityToken}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	cfg, err := d.readConfig()
	if err != nil {
		return helperapi.DockerRegistry{}, err
	}
	cfg.Auths[key] = entry
	if err := d.writeConfig(cfg); err != nil {
		return helperapi.DockerRegistry{}, err
	}
	d.Log.Info("docker registry login saved", "server", req.Server, "user", req.Username)
	return helperapi.DockerRegistry{Server: req.Server, Username: req.Username}, nil
}

// logout forgets a registry's login.
func (d *Docker) logout(req helperapi.DockerLogoutRequest) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	cfg, err := d.readConfig()
	if err != nil {
		return err
	}
	key := registryKey(req.Server)
	if _, ok := cfg.Auths[key]; !ok {
		return dockerErr(helperapi.CodeDockerRegistryUnknown, map[string]any{"server": req.Server})
	}
	delete(cfg.Auths, key)
	if err := d.writeConfig(cfg); err != nil {
		return err
	}
	d.Log.Info("docker registry login removed", "server", req.Server)
	return nil
}

// RegistryAuth is the X-Registry-Auth value for pulling an image: the
// saved login of the image's registry, "" when there is none (the pull
// goes without credentials). Pulls (images, Compose) use it.
func (d *Docker) RegistryAuth(image string) (string, error) {
	registry := helperapi.ImageRegistry(image)
	if registry == "" {
		return "", dockerErr("validation.invalid", map[string]any{"field": "image", "rule": "pattern"})
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	cfg, err := d.readConfig()
	if err != nil {
		return "", err
	}
	key := registryKey(registry)
	a, ok := cfg.Auths[key]
	if !ok {
		return "", nil
	}
	user, password, _ := a.credentials()
	ac := docker.AuthConfig{Username: user, Password: password, ServerAddress: key}
	if a.IdentityToken != "" {
		ac.Password, ac.IdentityToken = "", a.IdentityToken
	}
	return docker.EncodeAuth(ac), nil
}
