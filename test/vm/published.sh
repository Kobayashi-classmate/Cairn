#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
#
# Runs as root inside the test VM (see run.sh): installs a release that is
# published on GitHub, RELEASE (for example 0.1.0-rc.1), the way a user
# would, with the install.sh published with it, and checks that the panel
# runs and that it trusts the official signed release index. Unlike the
# other scripts it uses nothing of the local checkout but this file.
set -euo pipefail
grep_q() { grep "$@" >/dev/null; }

: "${RELEASE:?set RELEASE to a published version, for example 0.1.0-rc.1}"
repo=https://github.com/Kobayashi-classmate/Cairn
. /etc/os-release
step() { printf '  - %s\n' "$*"; }
fail() {
	printf 'FAIL: %s\n' "$*" >&2
	tail -20 /root/install.log >&2 2>/dev/null || true
	journalctl -u cairn-web -u cairn-helper --no-pager -n 60 >&2 || true
	exit 1
}
echo "== ${PRETTY_NAME} (VM): Cairn $RELEASE as published"

command -v curl >/dev/null || { apt-get update -qq && apt-get install -y -qq curl >/dev/null; }
curl -fsSL "$repo/releases/download/v$RELEASE/install.sh" -o /root/install.sh || fail "download install.sh of v$RELEASE"
grep_q '^TRUSTED_KEYS="[A-Za-z0-9+/=]' /root/install.sh || fail "the published install.sh has no trusted key"
sh /root/install.sh --version "$RELEASE" --lang zh-CN --yes >/root/install.log 2>&1 || fail "install.sh"
# Packages spell a pre-release with "~" (0.1.0~rc.1).
pkg=$(printf '%s' "$RELEASE" | sed -E 's/-(alpha|beta|rc)\./~\1./')
if command -v dpkg-query >/dev/null; then
	got=$(dpkg-query -W -f '${Version} ${db:Status-Abbrev}' cairn 2>/dev/null || true)
	[ "$got" = "$pkg-1 ii " ] || fail "installed package: '$got', want $pkg-1"
else
	got=$(rpm -q --qf '%{VERSION}-%{RELEASE}' cairn 2>/dev/null || true)
	[ "$got" = "$pkg-1" ] || fail "installed package: '$got', want $pkg-1"
fi
[ ! -e /etc/apt/sources.list.d/cairn.sources ] && [ ! -e /etc/yum.repos.d/cairn.repo ] || fail "a package repository was added"
systemctl is-active --quiet cairn-web.service || fail "cairn-web is not running"
systemctl is-active --quiet cairn-helper.socket || fail "helper socket is not listening"
step "install.sh of v$RELEASE from GitHub: package $pkg-1 installed, no repository added, cairn-web running"

port=$(sed -n 's/^listen = "0.0.0.0:\([0-9]*\)"/\1/p' /etc/cairn/config.toml)
base="https://127.0.0.1:${port}"
for _ in $(seq 120); do curl -sk -o /dev/null "$base/api/v1/meta" && break; sleep 1; done
jar=/root/jar
# A release that sets a secret entry path at its first install hides the
# panel behind it: a request without the cookie that path sets gets a
# plain 404. enter visits the path once for the jar. 0.1.0-rc.1 and the
# other releases before it set none: then it does nothing.
entry=$(sed -n "s/^entry = [\"']\([A-Za-z0-9_-]*\)[\"']\$/\1/p" /etc/cairn/config.toml)
enter() {
	[ -n "$entry" ] || return 0
	grep -qs cairn_entry "$jar" || curl -sk -c "$jar" -b "$jar" -o /dev/null "$base/$entry" || true
}
enter
meta=$(curl -sk -b "$jar" "$base/api/v1/meta") || fail "web did not answer"
printf '%s' "$meta" | grep_q "\"version\":\"$RELEASE\"" || fail "meta: $meta"
nft list table inet cairn_appguard >/dev/null 2>&1 || fail "the port guard's table is missing"
fw=off
nft list tables 2>/dev/null | grep_q -E '^table inet cairn$' && fw=on
step "panel answers on port $port as $RELEASE; port guard in place; firewall $fw after a run with nobody to ask"

req() {
	enter
	curl -sk -c "$jar" -b "$jar" -H "X-Cairn-Session: $(cat "$jar.key" 2>/dev/null || true)" \
		-H 'X-Cairn-Request: 1' -H 'Content-Type: application/json' "$@"
}
pw=vm-test-password-1
token=$(grep -o 'token=[A-Za-z0-9_-]*' /root/install.log | head -1 | cut -d= -f2)
[ -n "$token" ] || fail "install.sh printed no setup link"
out=$(req -X POST "$base/api/v1/setup" -d "{\"token\":\"$token\",\"username\":\"admin\",\"password\":\"$pw\",\"locale\":\"zh-CN\"}")
printf '%s' "$out" | sed -n 's/.*"sessionKey":"\([A-Za-z0-9_-]*\)".*/\1/p' >"$jar.key"
printf '%s' "$out" | grep_q '"username":"admin"' || fail "setup: $out"
step "first-run setup through the API with the printed link"

# The build checks the official index on GitHub with its built-in key: a
# key that did not sign it would report verification_failed. A release
# that is no longer the newest on its channel is offered the newer one.
upd=$(req -X POST "$base/api/v1/updates/check")
st=$(printf '%s' "$upd" | sed -n 's/.*"status":"\([a-z_]*\)".*/\1/p')
case $st in
up_to_date | available) ;;
*) fail "update check: $upd" ;;
esac
step "update check against the official signed index: $st"
echo "OK"
