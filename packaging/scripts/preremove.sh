#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-only
#
# Pre-remove script shared by the .deb and .rpm packages.
#   deb: $1 = "remove" | "upgrade" | "deconfigure"
#   rpm: $1 = 0 on erase, 1 on upgrade
# Services are stopped only when the package is really going away.
set -e

case "$1" in
	remove | 0)
		if [ -d /run/systemd/system ]; then
			# Remember what was enabled: a deb removed without purging and
			# installed again counts as an upgrade, and postinstall.sh then
			# enables exactly these again (not what the user had turned off).
			# The list lives in the helper's root-only directory: the panel
			# user owns /var/lib/cairn and could plant a link there.
			if [ -d /var/lib/cairn-helper ]; then
				: >/var/lib/cairn-helper/enabled-before-remove
				for u in cairn-helper.socket cairn-web.service cairn-firewall.service cairn-forward.service \
					cairn-appguard.service cairn-dockerguard.service cairn-docker-forward.service \
					cairn-guard.service /etc/systemd/system/cairn-cron-*.timer; do
					u=${u##*/}
					case "$u" in *'*'*) continue ;; esac
					systemctl is-enabled --quiet "$u" 2>/dev/null && echo "$u" >>/var/lib/cairn-helper/enabled-before-remove
				done
			fi
			systemctl disable --now cairn-web.service cairn-helper.socket cairn-helper.service >/dev/null 2>&1 || true
			# Scheduled tasks run the helper binary, which is going away.
			for t in /etc/systemd/system/cairn-cron-*.timer; do
				[ -e "$t" ] && systemctl disable --now "${t##*/}" >/dev/null 2>&1 || true
			done
			# A pending firewall rollback would run the helper too.
			systemctl stop 'cairn-fw-rollback-*.timer' 'cairn-ssh-port-*.timer' >/dev/null 2>&1 || true
			# Cairn's nftables tables (its firewall, the port forwards on
			# ufw and firewalld systems, the guard of the containers'
			# published ports) stay loaded until the next boot; their unit
			# files go away with the package. firewalld and ufw keep the
			# other rules made in the panel, and Docker's DOCKER-USER chain
			# the port forwards' rules until Docker's chains are made anew.
			systemctl disable cairn-firewall.service cairn-forward.service cairn-dockerguard.service \
				cairn-docker-forward.service >/dev/null 2>&1 || true
			# The port guard of the panel and the apps goes now (stopping it
			# deletes its table): the apps keep running, and with nobody to
			# bring it up to date it could refuse an app the port another one
			# had, or whatever takes the panel's port later.
			systemctl disable --now cairn-appguard.service >/dev/null 2>&1 || true
			# Intrusion prevention runs the helper binary, which is going
			# away; stopping it deletes its table and lifts every ban.
			systemctl disable --now cairn-guard.service >/dev/null 2>&1 || true
			systemctl stop cairn-guard-follow.service >/dev/null 2>&1 || true
		fi
		;;
esac
exit 0
