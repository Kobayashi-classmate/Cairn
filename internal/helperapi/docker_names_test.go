// SPDX-License-Identifier: AGPL-3.0-only

package helperapi

import (
	"strings"
	"testing"
)

func TestDockerObjectNames(t *testing.T) {
	for name, want := range map[string]bool{
		"web": true, "my_app.1": true, "a1": true, "Web-2": true, strings.Repeat("a", 128): true,
		"a": false, "_web": false, ".web": false, "-web": false, "web app": false, "web/app": false, "wéb": false,
		strings.Repeat("a", 129): false, "": false, "web\n": false,
	} {
		if ValidContainerName(name) != want || ValidNetworkName(name) != want || ValidVolumeName(name) != want {
			t.Errorf("%q: want %v", name, want)
		}
	}
	for ref, want := range map[string]bool{
		"web": true, "0123456789ab": true, strings.Repeat("f", 64): true,
		"0123456789AB": true, // a name, not an ID: names take upper case
		"web;rm":       false, "": false,
	} {
		if ValidContainerRef(ref) != want {
			t.Errorf("container %q: want %v", ref, want)
		}
	}
	if ValidDockerID("0123456789a") || ValidDockerID(strings.Repeat("f", 65)) || ValidDockerID("0123456789AB") {
		t.Error("bad IDs accepted")
	}
	for name, want := range map[string]bool{
		"blog": true, "my-app_2": true, "1app": true, strings.Repeat("a", 63): true,
		"Blog": false, "-app": false, "_app": false, "my.app": false, "": false, strings.Repeat("a", 64): false, "a b": false,
	} {
		if ValidComposeProject(name) != want {
			t.Errorf("project %q: want %v", name, want)
		}
	}
}

func TestImageReferences(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	for ref, registry := range map[string]string{
		"nginx":                                   DockerHub,
		"nginx:1.30":                              DockerHub,
		"library/nginx:1.30-alpine":               DockerHub,
		"nginx@" + digest:                         DockerHub,
		"nginx:1.30@" + digest:                    DockerHub,
		"bitnami/redis":                           DockerHub,
		"my-team/my__app.v2":                      DockerHub,
		"docker.io/library/alpine":                DockerHub,
		"index.docker.io/library/alpine":          DockerHub,
		"ghcr.io/owner/app:v2":                    "ghcr.io",
		"registry.example.com:5000/team/app:v2":   "registry.example.com:5000",
		"localhost/app":                           "localhost",
		"localhost:5000/app":                      "localhost:5000",
		"10.0.0.5:5000/app":                       "10.0.0.5:5000",
		"Registry.Example.com/app":                "registry.example.com",
		"quay.io/prometheus/node-exporter:v1.9.1": "quay.io",
	} {
		if !ValidImageRef(ref) || ImageRegistry(ref) != registry {
			t.Errorf("%q: valid %v, registry %q, want %q", ref, ValidImageRef(ref), ImageRegistry(ref), registry)
		}
	}
	for _, ref := range []string{
		"", "Nginx", "nginx:", ":latest", "nginx:-x", "nginx:" + strings.Repeat("a", 129), "nginx@sha256:abc",
		"team//app", "team/App", "Team/app", "-app", "app-", "a..b", "nginx latest", "nginx\n", "/nginx", "nginx/",
		"registry.example.com:0/app", "registry.example.com:70000/app", "registry.example.com:05/app",
		"https://registry.example.com/app", "--privileged", strings.Repeat("a/", 200) + "a",
	} {
		if ValidImageRef(ref) || ImageRegistry(ref) != "" {
			t.Errorf("%q accepted", ref)
		}
	}
}

func TestRegistriesAndPorts(t *testing.T) {
	for s, want := range map[string]bool{
		"docker.io": true, "ghcr.io": true, "registry.example.com:5000": true, "localhost:5000": true, "10.0.0.5": true,
		"Registry.example.com": false, "https://ghcr.io": false, "ghcr.io/owner": false, "ghcr.io:0": false, "": false,
		"[::1]:5000": false, "ghcr.io:": false, "-x.io": false, "a b": false,
	} {
		if ValidRegistry(s) != want {
			t.Errorf("registry %q: want %v", s, want)
		}
	}
	for n, want := range map[int]bool{1: true, 80: true, 65535: true, 0: false, -1: false, 65536: false} {
		if ValidPort(n) != want {
			t.Errorf("port %d: want %v", n, want)
		}
	}
	for s, want := range map[string]bool{"1": true, "8080": true, "65535": true, "0": false, "080": false, "+80": false, "65536": false, "": false, "8o": false} {
		if ValidPortString(s) != want {
			t.Errorf("port %q: want %v", s, want)
		}
	}
}

func TestDockerRequests(t *testing.T) {
	ok := DockerSettings{RegistryMirrors: []string{"https://mirror.example.com", "https://m2.example.com:8443/path/"},
		LogMaxSize: "10m", LogMaxFiles: 3, LiveRestore: true}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (DockerSettings{}).Validate(); err != nil {
		t.Fatalf("nothing set: %v", err)
	}
	bad := func(field, rule string, s DockerSettings) {
		t.Helper()
		err := s.Validate()
		he, isHE := AsError(err)
		if !isHE || he.Params["field"] != field || he.Params["rule"] != rule {
			t.Errorf("%+v: %v, want %s %s", s, err, field, rule)
		}
	}
	for _, m := range []string{"http://mirror.example.com", "https://user:pw@mirror.example.com", "https://mirror.example.com/?x=1",
		"https://mirror.example.com/#x", "https://", "mirror.example.com", "https://mirror example.com", "https://[::1]/",
		"https://mirror.example.com:99999", "https://mirror.example.com/\n", "https://" + strings.Repeat("a", 250) + ".com"} {
		bad("registryMirrors", "https_url", DockerSettings{RegistryMirrors: []string{m}})
	}
	bad("registryMirrors", "unique", DockerSettings{RegistryMirrors: []string{"https://a.example", "https://a.example"}})
	bad("registryMirrors", "count", DockerSettings{RegistryMirrors: strings.Split(strings.Repeat("https://a.example,", 11), ",")[:11]})
	bad("logMaxSize", "pair", DockerSettings{LogMaxSize: "10m"})
	bad("logMaxSize", "pair", DockerSettings{LogMaxFiles: 3})
	for _, size := range []string{"10", "10mb", "0m", "10M", "1.5m", "123456m", "-1m"} {
		bad("logMaxSize", "pattern", DockerSettings{LogMaxSize: size, LogMaxFiles: 3})
	}
	bad("logMaxFiles", "range", DockerSettings{LogMaxSize: "10m", LogMaxFiles: 101})
	bad("logMaxFiles", "range", DockerSettings{LogMaxSize: "10m", LogMaxFiles: -1})

	if err := (DockerServiceRequest{Action: "restart"}).Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (DockerServiceRequest{Action: "reload"}).Validate(); err == nil {
		t.Fatal("reload accepted")
	}

	login := DockerLoginRequest{Server: "docker.io", Username: "me", Password: "s3cret token"}
	if err := login.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, l := range []DockerLoginRequest{
		{Server: "https://docker.io", Username: "me", Password: "x"},
		{Server: "docker.io", Username: "", Password: "x"},
		{Server: "docker.io", Username: "me:you", Password: "x"},
		{Server: "docker.io", Username: "me\n", Password: "x"},
		{Server: "docker.io", Username: "me", Password: ""},
		{Server: "docker.io", Username: "me", Password: "line\nbreak"},
		{Server: "docker.io", Username: "me", Password: strings.Repeat("x", DockerPasswordMax+1)},
	} {
		err := l.Validate()
		if err == nil {
			t.Errorf("%q %q accepted", l.Server, l.Username)
		} else if strings.Contains(err.Error(), l.Password) && l.Password != "" && l.Password != "x" {
			t.Errorf("the error repeats the password: %v", err)
		}
	}
	if err := (DockerLogoutRequest{Server: "ghcr.io"}).Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (DockerLogoutRequest{Server: "ghcr.io/x"}).Validate(); err == nil {
		t.Fatal("bad server accepted")
	}
}
