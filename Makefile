# SPDX-License-Identifier: AGPL-3.0-only
#
# Every build step runs inside a throwaway container, so nothing has to be
# installed on the host besides Docker.

GO_IMAGE   ?= golang:1.27.4
NODE_IMAGE ?= node:24-trixie-slim
NFPM_IMAGE ?= goreleaser/nfpm:v2.49.0
LINT_IMAGE ?= golangci/golangci-lint:v2.15.0

# goproxy.cn first: proxy.golang.org downloads are unreachable on some networks.
GOPROXY ?= https://goproxy.cn,https://proxy.golang.org,direct
# With no tag in reach the version is 0.0.0-dev.g<commit>, never the bare
# commit id: dpkg refuses a version that starts with a letter.
VERSION ?= $(shell v=$$(git describe --tags --dirty 2>/dev/null | sed 's/^v//'); echo "$${v:-0.0.0-dev.g$$(git rev-parse --short HEAD 2>/dev/null || echo none)}")
ARCH    ?= amd64
GO_TAGS ?= embedui
DIST    := dist

MODULE  := github.com/Kobayashi-classmate/Cairn
LDFLAGS := -s -w -X $(MODULE)/internal/buildinfo.Version=$(VERSION)
BINARIES := cairn-web cairn-helper cairn

GO_RUN = docker run --rm \
	-v $(CURDIR):/src -w /src \
	-v cairn-gomod:/go/pkg/mod -v cairn-gocache:/root/.cache/go-build \
	-e GOPROXY=$(GOPROXY) -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false \
	$(GO_IMAGE)

NODE_RUN = docker run --rm \
	-v $(CURDIR)/web:/web -w /web \
	-v cairn-npm-cache:/root/.npm \
	$(NODE_IMAGE)

.PHONY: all build web go go-noui test vet fmt lint check-cjk check package repo release release-keygen smoke repo-test update-test software-test sites-test certs-test databases-test files-test backups-test firewall-test vm-test vm-accept vm-keep clean

all: check build

build: web go

## web: build the frontend and stage it for embedding into cairn-web
web:
	$(NODE_RUN) sh -c 'npm ci && npm run check:locales && npm run build'
	rm -rf internal/ui/dist && cp -r web/dist internal/ui/dist

## go: build all binaries (embeds the UI; run `make web` first)
# The container runs as root: dist/ is made here first so that it belongs to
# whoever runs make, and `make package` can write its nfpm config there.
go:
	mkdir -p $(DIST)/$(ARCH)
	$(GO_RUN) sh -c 'set -e; for b in $(BINARIES); do \
		GOOS=linux GOARCH=$(ARCH) go build -trimpath -tags "$(GO_TAGS)" \
		-ldflags "$(LDFLAGS)" -o $(DIST)/$(ARCH)/$$b ./cmd/$$b; done'

## go-noui: build without the embedded UI (serves a placeholder page)
go-noui:
	$(MAKE) go GO_TAGS=

test:
	$(GO_RUN) go test ./...

vet:
	$(GO_RUN) go vet ./...

fmt:
	$(GO_RUN) gofmt -l -w cmd internal

lint:
	docker run --rm -v $(CURDIR):/src -w /src \
		-v cairn-gomod:/go/pkg/mod -v cairn-golangci:/root/.cache \
		-e GOPROXY=$(GOPROXY) $(LINT_IMAGE) golangci-lint run ./...

check-cjk:
	sh scripts/check-cjk.sh

check: vet test check-cjk

## package: build .deb and .rpm packages for $(ARCH) into dist/
# nfpm does not expand variables in file sources, so render the config first.
# A pre-release such as 0.2.0-beta.1 is packaged as 0.2.0~beta.1, which apt
# and rpm sort before 0.2.0 (with "-" they would sort it after the release).
PKG_VERSION = $(shell printf '%s' '$(VERSION)' | sed -E 's/-(alpha|beta|rc)\./~\1./')

package:
	mkdir -p $(DIST)
	sed -e 's|$${ARCH}|$(ARCH)|g' -e 's|$${VERSION}|$(PKG_VERSION)|g' -e 's|$${DIST}|$(DIST)|g' \
		packaging/nfpm.yaml > $(DIST)/nfpm-$(ARCH).yaml
	for p in deb rpm; do \
		docker run --rm -v $(CURDIR):/src -w /src $(NFPM_IMAGE) \
			package --config $(DIST)/nfpm-$(ARCH).yaml --packager $$p --target $(DIST)/ || exit 1; \
	done

## repo: build the signed apt/dnf repository into repo/
# Needs CAIRN_SIGNING_KEY and CAIRN_REPO_URL; see scripts/build-repo.sh.
repo:
	sh scripts/build-repo.sh

## release-keygen: create the release signing key at KEY, outside this repository
# Prints the public key for internal/cloud/trusted_keys.txt. Never overwrites.
release-keygen:
	@test -n "$(KEY)" || { echo "usage: make release-keygen KEY=/path/outside/the/repo/cairn-release.key" >&2; exit 2; }
	@case "$(abspath $(KEY))" in "$(CURDIR)"/*) echo "KEY must be outside the repository" >&2; exit 2 ;; esac
	mkdir -p $(dir $(abspath $(KEY)))
	docker run --rm -v $(CURDIR):/src -w /src -v $(dir $(abspath $(KEY))):/key \
		-v cairn-gomod:/go/pkg/mod -v cairn-gocache:/root/.cache/go-build \
		-e GOPROXY=$(GOPROXY) -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false \
		$(GO_IMAGE) go run ./tools/release keygen -out /key/$(notdir $(KEY))
	@echo "(/key/ above is $(dir $(abspath $(KEY))) on this machine)"

## release: sign the assets of VERSION into dist/release and dist/feed
# Needs CAIRN_RELEASE_KEY; see scripts/release.sh. CI does this on a tag push.
release:
	VERSION=$(VERSION) sh scripts/release.sh

## smoke: install the packages on every tier-1 distribution (containers)
smoke:
	bash test/smoke/run.sh

## repo-test: build a repository with a throwaway key and run install.sh against it
repo-test:
	bash test/repo/run.sh

## update-test: publish test releases, install with install.sh, update online and roll back
update-test:
	bash test/update/run.sh

## software-test: install catalog software through the API on every tier-1 distribution (containers)
software-test:
	bash test/software/run.sh

## sites-test: create sites through the API with the real nginx and PHP-FPM (Debian/Ubuntu containers)
sites-test:
	bash test/sites/run.sh

## databases-test: manage MySQL/MariaDB, PostgreSQL and Redis through the API (Debian/Ubuntu containers)
databases-test:
	bash test/databases/run.sh

## files-test: file manager and terminal through the API (tier-1 containers)
files-test:
	bash test/files/run.sh

## backups-test: back up and restore through the API into a local S3 server (containers)
backups-test:
	bash test/backups/run.sh

## firewall-test: run the nftables, ufw and firewalld backends for real and check reachability, port forwards included (containers)
firewall-test:
	bash test/firewall/run.sh

## certs-test: issue certificates against Pebble (Let's Encrypt's test CA) with a local DNS server (containers)
certs-test:
	bash test/certs/run.sh

## vm-test: the same in a real VM with systemd (QEMU in a container); VM=debian-13|debian-12 (SCRIPT=sites.sh|security.sh: any target)
vm-test:
	bash test/vm/run.sh $(or $(VM),debian-13)

## vm-accept: the P1 acceptance in a VM (Pebble, DNS and a bucket in the QEMU container); VM=<target>
vm-accept:
	SCRIPT=accept.sh bash test/vm/run.sh $(or $(VM),debian-13)

## vm-keep: install the panel in a VM and leave it running, ports on 127.0.0.1:28443/28080/28444; VM=<target>
# SCRIPT=accept.sh runs the acceptance first and keeps its sites and data.
vm-keep:
	KEEP=1 SCRIPT=$(SCRIPT) bash test/vm/run.sh $(or $(VM),debian-13)

clean:
	rm -rf $(DIST) internal/ui/dist web/dist repo
