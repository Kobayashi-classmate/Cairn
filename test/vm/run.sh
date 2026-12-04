#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
#
# End-to-end test in a real virtual machine, with systemd as PID 1:
#
#   bash test/vm/run.sh [debian-13]
#   SCRIPT=security.sh bash test/vm/run.sh ubuntu-24.04   (firewall, SSH, host)
#   SCRIPT=sites.sh bash test/vm/run.sh rocky-9           (sites and databases)
#   SCRIPT=forward.sh bash test/vm/run.sh debian-13       (port forwards, Docker)
#   SCRIPT=docker.sh bash test/vm/run.sh rocky-9          (Docker through the panel)
#   SCRIPT=guard.sh bash test/vm/run.sh alma-10           (intrusion prevention:
#                                real sshd, journald, nftables; a reboot)
#   SCRIPT=kernel.sh bash test/vm/run.sh debian-13        (a kernel update, reboot)
#   SCRIPT=powercut.sh bash test/vm/run.sh rocky-9        (power cuts after changes)
#   SCRIPT=published.sh RELEASE=0.1.0-rc.1 bash test/vm/run.sh debian-13
#                                (a release as published on GitHub)
#
# inside.sh (the full test, with the online update) needs Debian; the other
# scripts run on every target. IMAGE_BASE and IMAGE_FILE boot an older image
# of the target (see host.sh and kernel.sh).
#
# QEMU runs inside a throwaway container (software emulation; no KVM or extra
# privileges needed), boots the distribution's official cloud image and runs
# test/vm/inside.sh in it as root. The test releases (test/lib/
# release-fixture.sh) are served to the guest from the same container. Only
# one VM runs at a time; downloaded images are kept in the Docker volume
# cairn-vm-images (remove it with `docker volume rm cairn-vm-images`).
#
# SCRIPT=accept.sh is the P1 acceptance; it needs the test services
# (Pebble, a DNS server for "test.", an S3 bucket), which run in the QEMU
# container. KEEP=1 instead installs the panel and leaves the VM running
# for a person to try, its ports published on this machine's 127.0.0.1
# only (reach them through an SSH tunnel). KEEP=1 SCRIPT=accept.sh runs the
# acceptance first and keeps its sites and data (signed in as admin with
# the password in accept.sh), for screenshots and UI tests. KEEP_PORTS
# publishes it on other ports than "28443 28080 28444" (panel, HTTP,
# HTTPS), "none" on none: test/ui/run.sh reaches it from inside the QEMU
# container. HOLD_ON_FAIL=N keeps a VM whose script failed up for N
# seconds, for a look inside.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
# shellcheck source=test/lib/images.sh
. test/lib/images.sh
target=${1:-debian-13}
script=${SCRIPT:-inside.sh}
# The QEMU container's name; another one lets a second VM run next to a
# kept one (KEEP=1).
vm=${VM_NAME:-cairn-vm}
keep=${KEEP:-0}
read -r -a keep_ports <<<"${KEEP_PORTS:-28443 28080 28444}"
case "${keep_ports[*]}" in
	none) ;;
	*[!0-9\ ]* | "") echo "KEEP_PORTS: three port numbers, or none" >&2; exit 2 ;;
	*) [ ${#keep_ports[@]} = 3 ] || { echo "KEEP_PORTS: three port numbers, or none" >&2; exit 2; } ;;
esac
[ "$keep" = 1 ] && [ "$script" != accept.sh ] && script=keep.sh
if [ "$script" = published.sh ]; then
	printf '%s\n' "${RELEASE:-}" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$' ||
		{ echo "SCRIPT=published.sh needs RELEASE, a published version such as 0.1.0-rc.1" >&2; exit 2; }
fi
case "$target" in
	debian-13 | debian-12) ;;
	ubuntu-22.04 | ubuntu-24.04 | ubuntu-26.04 | rocky-9 | alma-10)
		[ "$script" != inside.sh ] || { echo "$target runs SCRIPT=security.sh, sites.sh, accept.sh, update.sh, forward.sh, kernel.sh, powercut.sh, published.sh, docker.sh or guard.sh" >&2; exit 2; } ;;
	*) echo "unsupported VM target: $target" >&2; exit 2 ;;
esac

work=$(mktemp -d)
cleanup() {
	if [ "$keep" != 1 ]; then
		docker rm -f "$vm" >/dev/null 2>&1 || true
		rm -rf "$work"
	fi
	rm -rf dist/update-test dist/release dist/feed
}
trap cleanup EXIT

ui=0
if [ "$keep" = 1 ]; then
	# A person uses this one: build the web UI and embed it.
	echo "== web UI"
	make -s web >/dev/null
	ui=1
fi
echo "== signed test releases (throwaway key)"
# QEMU user networking shows the container to the guest as 10.0.2.2.
UI=$ui bash test/lib/release-fixture.sh "$work/fixture" http://10.0.2.2:8080

services=0
case "$script" in accept.sh | keep.sh) services=1 ;; esac
if [ "$services" = 1 ]; then
	# Pebble and rclone come out of their images as they are.
	mkdir -p "$work/tools"
	cid=$(docker create "$PEBBLE_IMAGE")
	docker cp "$cid:/app" "$work/tools/pebble" >/dev/null
	docker cp "$cid:/test" "$work/tools/pebble-test" >/dev/null
	docker rm "$cid" >/dev/null
	cid=$(docker create "$RCLONE_IMAGE")
	docker cp "$cid:/usr/local/bin/rclone" "$work/tools/rclone" >/dev/null
	docker rm "$cid" >/dev/null
fi

echo "== $target VM"
run=(--rm)
if [ "$keep" = 1 ]; then
	docker rm -f "$vm" >/dev/null 2>&1 || true
	run=(-d)
	if [ "${keep_ports[*]}" != none ]; then
		run+=(-p "127.0.0.1:${keep_ports[0]}:28443" -p "127.0.0.1:${keep_ports[1]}:28080" -p "127.0.0.1:${keep_ports[2]}:28444")
	fi
fi
docker run "${run[@]}" --name "$vm" -e VM_NAME="$vm" \
	-v "$PWD/test/vm:/t:ro" -v "$PWD/test/files:/f:ro" -v "$work:/work" -v cairn-vm-images:/images \
	-e TARGET="$target" -e SCRIPT="$script" -e SERVICES="$services" -e KEEP="$keep" -e IMAGE_BASE -e IMAGE_FILE -e HOLD_ON_FAIL -e RELEASE \
	-e TRUSTED_KEY="$(awk '{print $1}' "$work/fixture/keys.txt")" \
	debian:trixie bash /t/host.sh
if [ "$keep" = 1 ]; then
	# Wait for the guest to be ready, then show how to reach it.
	for _ in $(seq 360); do
		docker logs "$vm" 2>&1 | grep -q '^== READY' && break
		if ! docker ps -q --filter "name=^$vm\$" | grep -q .; then
			docker logs "$vm" 2>&1 | tail -30
			exit 1
		fi
		sleep 5
	done
	docker logs "$vm" 2>&1 | sed -n '/^== READY/,$p'
	echo
	case "${keep_ports[*]}" in
		"28443 28080 28444") ;;
		none) echo "Published on no port of this machine: reach it with test/ui/run.sh (VM_NAME=$vm)." ;;
		*) echo "Published on 127.0.0.1 instead: panel ${keep_ports[0]} (for 28443), HTTP ${keep_ports[1]} (28080), HTTPS ${keep_ports[2]} (28444)." ;;
	esac
	echo "Stop it with: docker rm -f $vm && rm -rf $work"
fi
