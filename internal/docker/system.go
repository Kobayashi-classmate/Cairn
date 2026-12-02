// SPDX-License-Identifier: AGPL-3.0-only

package docker

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// MinAPIVersion is the oldest Engine API the panel works with: Docker 25,
// the oldest engine Docker 29's own client still talks to. An older engine
// is shown with its version and nothing else.
const MinAPIVersion = "1.44"

// Ping checks that the engine answers (GET /_ping).
func (c *Client) Ping(ctx context.Context) error {
	ctx, cancel := c.withTimeout(ctx)
	defer cancel()
	res, err := c.Do(ctx, http.MethodGet, "/_ping", nil, nil, nil)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<10))
	return res.Body.Close()
}

// Version is the engine's version (GET /version), the fields the panel
// reads.
type Version struct {
	Version       string `json:"Version"`
	APIVersion    string `json:"ApiVersion"`
	MinAPIVersion string `json:"MinAPIVersion"`
	Os            string `json:"Os"`
	Arch          string `json:"Arch"`
	KernelVersion string `json:"KernelVersion"`
}

// Supported reports whether the engine speaks MinAPIVersion or later.
func (v Version) Supported() bool { return APIAtLeast(v.APIVersion, MinAPIVersion) }

// Version asks the engine for its version.
func (c *Client) Version(ctx context.Context) (Version, error) {
	var v Version
	err := c.GetJSON(ctx, "/version", nil, &v)
	return v, err
}

// APIAtLeast compares two Engine API versions ("1.52" >= "1.44"); a
// version that does not parse is never at least another.
func APIAtLeast(have, want string) bool {
	h, ok1 := parseAPI(have)
	w, ok2 := parseAPI(want)
	if !ok1 || !ok2 {
		return false
	}
	if h[0] != w[0] {
		return h[0] > w[0]
	}
	return h[1] >= w[1]
}

func parseAPI(v string) ([2]int, bool) {
	major, minor, ok := strings.Cut(v, ".")
	a, err1 := strconv.Atoi(major)
	b, err2 := strconv.Atoi(minor)
	if !ok || err1 != nil || err2 != nil || a < 0 || b < 0 {
		return [2]int{}, false
	}
	return [2]int{a, b}, true
}

// Info is the engine's system information (GET /info), the fields the
// panel reads.
type Info struct {
	ID                string `json:"ID"`
	Name              string `json:"Name"`
	ServerVersion     string `json:"ServerVersion"`
	Containers        int    `json:"Containers"`
	ContainersRunning int    `json:"ContainersRunning"`
	ContainersPaused  int    `json:"ContainersPaused"`
	ContainersStopped int    `json:"ContainersStopped"`
	Images            int    `json:"Images"`
	// Driver is the storage driver (overlay2; overlayfs with the
	// containerd image store).
	Driver             string          `json:"Driver"`
	DockerRootDir      string          `json:"DockerRootDir"`
	CgroupDriver       string          `json:"CgroupDriver"`
	CgroupVersion      string          `json:"CgroupVersion"`
	LoggingDriver      string          `json:"LoggingDriver"`
	LiveRestoreEnabled bool            `json:"LiveRestoreEnabled"`
	RegistryConfig     *RegistryConfig `json:"RegistryConfig"`
	OperatingSystem    string          `json:"OperatingSystem"`
	KernelVersion      string          `json:"KernelVersion"`
	SecurityOptions    []string        `json:"SecurityOptions"`
	Warnings           []string        `json:"Warnings"`
}

// RegistryConfig is the part of Info about registries.
type RegistryConfig struct {
	// Mirrors are the registry mirrors in use, as the engine normalized
	// them (with a trailing "/").
	Mirrors []string `json:"Mirrors"`
}

// Mirrors are the registry mirrors the engine uses.
func (i Info) Mirrors() []string {
	if i.RegistryConfig == nil {
		return nil
	}
	return i.RegistryConfig.Mirrors
}

// Info asks the engine for its system information.
func (c *Client) Info(ctx context.Context) (Info, error) {
	var i Info
	err := c.GetJSON(ctx, "/info", nil, &i)
	return i, err
}

// AuthConfig is a registry's credentials as the engine takes them: in the
// body of /auth, and encoded (EncodeAuth) in the X-Registry-Auth header of
// pulls and pushes.
type AuthConfig struct {
	Username      string `json:"username,omitempty"`
	Password      string `json:"password,omitempty"`
	ServerAddress string `json:"serveraddress,omitempty"`
	IdentityToken string `json:"identitytoken,omitempty"`
}

// AuthResult is the engine's answer to accepted credentials.
type AuthResult struct {
	Status        string `json:"Status"`
	IdentityToken string `json:"IdentityToken"`
}

// Auth has the engine check credentials with the registry (POST /auth).
// Refused credentials are an *Error (401 Unauthorized from current
// engines); a registry that cannot be reached is one too (500).
func (c *Client) Auth(ctx context.Context, a AuthConfig) (AuthResult, error) {
	var res AuthResult
	err := c.PostJSON(ctx, "/auth", nil, a, &res)
	return res, err
}

// AuthHeader is the request header that carries registry credentials.
const AuthHeader = "X-Registry-Auth"

// EncodeAuth is the X-Registry-Auth value of credentials: their JSON,
// base64url-encoded.
func EncodeAuth(a AuthConfig) string {
	b, _ := json.Marshal(a) //nolint:gosec // G117: the engine reads the credentials from this header; it goes nowhere else.
	return base64.URLEncoding.EncodeToString(b)
}
