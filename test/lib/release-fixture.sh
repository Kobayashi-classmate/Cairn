#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
#
# Publishes four test releases with a throwaway key, in the layout of the
# GitHub releases, for the update and VM tests:
#
#   release-fixture.sh OUT BASE_URL
#
#   OUT/keys.txt              trusted key list (the throwaway public key)
#   OUT/srv/releases/...      download/v0.1.0, v0.2.0, v0.3.0, v0.4.0-beta.1,
#                             download/feed (releases.json listing all four)
#                             and latest/download (a copy of 0.1.0)
#
# 0.3.0 cannot be installed: it depends on a package that does not exist.
# 0.4.0-beta.1 installs but does not run: its cairn-web applies one more
# database migration, which is committed, and then fails on the next one,
# so an update to it has to put back the previous version together with the
# database from before the update. It is a pre-release, on the beta
# channel: the newest stable release stays 0.3.0 (test/update/update.sh
# checks that), and the VM tests switch the channel to reach it.
# BASE_URL is where OUT/srv will be served (package URLs in releases.json).
# Packages are built into dist/update-test/ (amd64, without the web UI; with
# UI=1 the UI staged by `make web` is embedded); the caller removes it,
# together with dist/release and dist/feed.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
out=$1
base=${2%/}
build=dist/update-test
bad=0.4.0-beta.1
mkdir -p "$out" "$build"

goal=go-noui tags=""
[ "${UI:-0}" = 1 ] && goal=go tags=embedui
for v in 0.1.0 0.2.0 0.3.0 $bad; do
	make -s $goal VERSION="$v" DIST="$build/$v" >/dev/null
done
make -s package VERSION=0.1.0 DIST=$build/0.1.0 >/dev/null
make -s package VERSION=0.2.0 DIST=$build/0.2.0 >/dev/null
sed -e "s|\${ARCH}|amd64|g" -e "s|\${VERSION}|0.3.0|g" -e "s|\${DIST}|$build/0.3.0|g" \
	-e 's|^      - passwd$|      - passwd\n      - cairn-test-missing-dependency|' \
	-e 's|^      - shadow-utils$|      - shadow-utils\n      - cairn-test-missing-dependency|' \
	packaging/nfpm.yaml >$build/0.3.0/nfpm.yaml
[ "$(grep -c cairn-test-missing-dependency $build/0.3.0/nfpm.yaml)" -eq 2 ]
for p in deb rpm; do
	docker run --rm -v "$PWD:/src" -w /src goreleaser/nfpm:v2.49.0 \
		package --config $build/0.3.0/nfpm.yaml --packager $p --target $build/0.3.0/ >/dev/null
done

# cairn-web of 0.4.0-beta.1 is built again with two migrations after the
# last real one: the first creates a table, the second reads one that does
# not exist. They are mounted over the migrations directory in the build
# container only, so the checkout itself never changes. The flags are the
# Makefile's (target go).
mig=$build/$bad-migrations
mkdir -p "$mig"
cp internal/store/migrations/*.sql "$mig/"
last=$(find internal/store/migrations -maxdepth 1 -name '[0-9]*_*.sql' | sed 's|.*/\([0-9]*\)_.*|\1|' | sort -n | tail -1)
[ -n "$last" ]
printf 'CREATE TABLE acc_probe (x INTEGER);\n' >"$mig/$(printf '%04d' $((10#$last + 1)))_acc_probe.sql"
printf 'SELECT x FROM acc_no_such_table;\n' >"$mig/$(printf '%04d' $((10#$last + 2)))_acc_fail.sql"
module=$(sed -n 's/^module //p' go.mod)
docker run --rm -v "$PWD:/src" -v "$PWD/$mig:/src/internal/store/migrations:ro" -w /src \
	-v cairn-gomod:/go/pkg/mod -v cairn-gocache:/root/.cache/go-build \
	-e GOPROXY="${GOPROXY:-https://goproxy.cn,https://proxy.golang.org,direct}" \
	-e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false -e GOOS=linux -e GOARCH=amd64 "${GO_IMAGE:-golang:1.27.4}" \
	go build -trimpath -tags "$tags" -ldflags "-s -w -X $module/internal/buildinfo.Version=$bad" \
	-o "$build/$bad/amd64/cairn-web" ./cmd/cairn-web
make -s package VERSION=$bad DIST=$build/$bad >/dev/null

sh scripts/go.sh sh -euc 'mkdir -p /tmp/k
	go run ./tools/release keygen -out /tmp/k/test.key >/dev/null
	go run ./tools/release pubkey -key /tmp/k/test.key >/tmp/k/keys.txt
	cat /tmp/k/test.key /tmp/k/keys.txt' >"$out/key-and-list"
# Split the PEM private key from the key list line printed after it.
sed -n '/BEGIN PRIVATE KEY/,/END PRIVATE KEY/p' "$out/key-and-list" >"$out/test.key"
sed '/BEGIN PRIVATE KEY/,/END PRIVATE KEY/d' "$out/key-and-list" >"$out/keys.txt"
rm -f "$out/key-and-list"
chmod 0600 "$out/test.key"

srv=$out/srv/releases
mkdir -p "$srv/download/feed"
feed=""
for v in 0.1.0 0.2.0 0.3.0 $bad; do
	VERSION=$v PKG_DIR=$build/$v CAIRN_RELEASE_KEY="$out/test.key" CAIRN_TRUSTED_KEYS="$out/keys.txt" \
		ASSETS_URL=$base/releases/download/v$v FEED_IN=$feed sh scripts/release.sh >/dev/null
	mkdir -p "$srv/download/v$v" "$out/feed-$v"
	cp dist/release/* "$srv/download/v$v/"
	cp dist/feed/* "$out/feed-$v/"
	feed=$out/feed-$v/releases.json
done
cp "$out/feed-$bad"/* "$srv/download/feed/"
rm -rf "$out"/feed-*
mkdir -p "$srv/latest"
cp -r "$srv/download/v0.1.0" "$srv/latest/download"
