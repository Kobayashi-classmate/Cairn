#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
#
# Installs catalog software through the panel API in a throwaway container
# per distribution, with the real package managers and the real vendor
# repositories (keys downloaded and checked against the pinned
# fingerprints). Build the packages first: make go package.
#
#   bash test/software/run.sh            # every target
#   SOFTWARE_TARGETS="debian:trixie" bash test/software/run.sh
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
ls dist/cairn_*_amd64.deb dist/cairn-*.x86_64.rpm >/dev/null

# image|software@line[~origin][#source] list; the last entry is removed
# again. The runtime rows prove the prebuilt builds start on each glibc
# generation and that every approved mirror serves the official files.
# "~origin" installs from that source of the line. "pin:sw@line" checks
# that updates keep to the line. "ext:" rows install
# and remove PHP extensions, "cfg:" rows edit every configuration file of a
# line (see install.sh). "src:sw@line" installs a system line from an
# official mirror chosen for that installation only. "set:a@1,b@2"
# installs the lines the wizard's way: one probe, one job, one package
# manager transaction (the suites "PHP site" and "Node/Java projects").
# "sys:+pkg" and "sys:-pkg" install and remove a package outside the
# panel; "bin:/path" checks a line installed that executable.
runs=(
	"debian:trixie|src:nginx@1.26 php@8.4 php@8.3 mysql@8.4 postgresql@18 ext:php@8.4:intl,redis ext:php@8.3:gd cfg:nginx@1.26 cfg:php@8.4 cfg:php@8.3 cfg:mysql@8.4 cfg:postgresql@18 php@8.3"
	"debian:trixie|nodejs@24#npmmirror python@3.14#npmmirror go@1.27#google-cn java@21#tuna dotnet@10 nodejs@24"
	"debian:bookworm|set:nginx@1.22,php@8.2,mariadb@10.11,redis@7.0 set:nodejs@24#tuna,java@21 php@8.5 postgresql@17 ext:php@8.2:redis,zip ext:php@8.5:intl cfg:mariadb@10.11 cfg:redis@7.0 cfg:php@8.5 php@8.5"
	"ubuntu:22.04|php@8.3 nodejs@26#tuna python@3.12 ext:php@8.3:mbstring,imagick cfg:php@8.3 php@8.3"
	"ubuntu:24.04|php@8.2 mysql@8.4 redis@7.0 ext:php@8.2:zip cfg:mysql@8.4 php@8.2"
	"ubuntu:26.04|nginx@1.28 php@8.5 postgresql@16 valkey@9.0 ext:php@8.5:intl,redis cfg:php@8.5 cfg:valkey@9.0 cfg:postgresql@16 valkey@9.0"
	"rockylinux:9|src:nginx@1.26 php@8.2 postgresql@17 mariadb@11.8 nodejs@22 python@3.13 ext:php@8.2:redis,intl cfg:php@8.2 cfg:nginx@1.26 cfg:mariadb@11.8 php@8.2"
	"almalinux:10|php@8.4 valkey@8.1 mysql@8.4 set:nginx@1.26,php@8.3,nodejs@24 ext:php@8.3:redis,zip ext:php@8.4:imagick cfg:php@8.3 cfg:mysql@8.4 cfg:valkey@8.1 php@8.4"
	# The official repositories: nginx.org, MariaDB, Redis (pinned to the
	# installed line), MySQL 9.7, PGDG's newest; "~origin" installs a line
	# the system has from the official repository instead.
	"debian:trixie|nginx@1.30 cfg:nginx@1.30 mariadb@12.3 cfg:mariadb@12.3 redis@8.10 cfg:redis@8.10 pin:redis@8.10 redis@8.10"
	"debian:trixie|mariadb@11.8~mariadb cfg:mariadb@11.8 mariadb@11.8"
	"ubuntu:24.04|nginx@1.31 cfg:nginx@1.31 mysql@9.7 cfg:mysql@9.7 nginx@1.31"
	"rockylinux:9|nginx@1.30 cfg:nginx@1.30 redis@8.12 cfg:redis@8.12 pin:redis@8.12 mariadb@12.3 cfg:mariadb@12.3 mariadb@12.3"
	"almalinux:10|redis@8.10 pin:redis@8.10 mariadb@11.4 cfg:mariadb@11.4 postgresql@19 redis@8.10"
	# A line the system has, from a vendor repository instead: the packages
	# of the line, its extensions and apt's candidates for them come from
	# the vendor (the system's of the same names won before: apt refused
	# the install, or mixed the builds), next to another line from the
	# vendor; its preferences go with it.
	"debian:bookworm|php@8.2~sury ext:php@8.2:redis,intl postgresql@15~pgdg php@8.2"
	"debian:trixie|php@8.4~sury php@8.3 ext:php@8.4:intl php@8.4"
	"ubuntu:24.04|php@8.3~ondrej-php ext:php@8.3:zip php@8.3"
	"ubuntu:22.04|mariadb@10.6~mariadb cfg:mariadb@10.6 mariadb@10.6"
	# A line whose own package is a metapackage takes the server with it
	# (Ubuntu's and Oracle's mysql-server, Ubuntu 22.04's mariadb-server and
	# nginx); the data a removed line leaves keeps an older version and the
	# other product from starting on it, the same line starts again.
	"ubuntu:24.04|mysql@8.0 rm:mysql@8.0 deny:mariadb@10.11=pkg.data_other mysql@8.0 mysql@8.0"
	"debian:trixie|mariadb@12.3 rm:mariadb@12.3 deny:mariadb@11.8=pkg.data_newer deny:mysql@8.4=pkg.data_other mariadb@12.3 mariadb@12.3"
	"debian:trixie|mysql@8.4 mysql@8.4"
	"ubuntu:22.04|mariadb@10.6 rm:mariadb@10.6 nginx@1.18 nginx@1.18"
	# Time sync, which the host page offers where there is none:
	# systemd-timesyncd conflicts with every other time daemon, and apt
	# would remove one installed outside the panel to make room; the panel
	# refuses that install and leaves it. chrony on EL.
	"debian:bookworm|sys:+chrony deny:systemd-timesyncd@252=pkg.install_removes sys:-chrony systemd-timesyncd@252 bin:/usr/lib/systemd/systemd-timesyncd systemd-timesyncd@252"
	"rockylinux:9|chrony@4 bin:/usr/sbin/chronyd chrony@4"
	# No install removes installed packages, whatever the software: on
	# Ubuntu 24.04 MariaDB conflicts with the MySQL client, which apt would
	# remove; the panel refuses, leaves it, and installs MariaDB once the
	# administrator has removed it.
	"ubuntu:24.04|sys:+mysql-client-core-8.0 deny:mariadb@10.11=pkg.install_removes sys:-mysql-client-core-8.0 mariadb@10.11 mariadb@10.11"
	# Docker: Docker's repository (pinned to the installed major version)
	# on every release, Ubuntu's own docker.io 29 (the default there) and
	# Debian 13's docker.io 26; the Compose and Buildx plugins come with
	# each (their own versions), and daemon.json takes only what
	# "dockerd --validate" accepts. The engine does not run here: no
	# systemd, and dockerd would need privileges.
	"debian:trixie|docker@29 cfg:docker@29 pin:docker@29 bin:/usr/libexec/docker/cli-plugins/docker-compose bin:/usr/libexec/docker/cli-plugins/docker-buildx docker@29"
	"debian:trixie|docker@26 cfg:docker@26 bin:/usr/libexec/docker/cli-plugins/docker-compose bin:/usr/bin/docker docker@26"
	"debian:bookworm|docker@29 cfg:docker@29 pin:docker@29 docker@29"
	"ubuntu:22.04|docker@29 bin:/usr/libexec/docker/cli-plugins/docker-compose docker@29"
	"ubuntu:24.04|docker@29 cfg:docker@29 bin:/usr/libexec/docker/cli-plugins/docker-compose bin:/usr/libexec/docker/cli-plugins/docker-buildx docker@29"
	"ubuntu:24.04|docker@29~docker cfg:docker@29 pin:docker@29 docker@29"
	"ubuntu:26.04|docker@29 cfg:docker@29 docker@29"
	"rockylinux:9|docker@29 cfg:docker@29 pin:docker@29 bin:/usr/libexec/docker/cli-plugins/docker-compose docker@29"
	"almalinux:10|docker@29 cfg:docker@29 pin:docker@29 bin:/usr/libexec/docker/cli-plugins/docker-buildx docker@29"
)
targets=${SOFTWARE_TARGETS:-"debian:trixie debian:bookworm ubuntu:22.04 ubuntu:24.04 ubuntu:26.04 rockylinux:9 almalinux:10"}
failed=()
for run in "${runs[@]}"; do
	image=${run%%|*}
	case " $targets " in *" $image "*) ;; *) continue ;; esac
	# SYS_NICE: EL's mysqld carries that file capability, and a binary whose
	# file capabilities exceed the container's bounding set does not start
	# (the configuration check runs it).
	if ! docker run --rm --cap-add SYS_NICE -v "$PWD/dist:/pkgs:ro" -v "$PWD/test/software:/t:ro" -e CASES="${run#*|}" \
		"$image" bash /t/install.sh; then
		failed+=("$image")
	fi
done
if [ ${#failed[@]} -gt 0 ]; then
	echo "Software test failed on: ${failed[*]}" >&2
	exit 1
fi
echo "Software test passed on all targets."
