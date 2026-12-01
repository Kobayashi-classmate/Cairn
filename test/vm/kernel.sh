#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
#
# Runs as root inside the test VM (see run.sh), in two parts around a reboot
# that the panel makes: the system updates installed through the panel, a
# kernel among them, and the machine booting into it. The package manager
# runs in a unit of its own (cairn-pkg.service), outside the helper's
# sandbox, which hides the kernel modules: depmod and the initramfs see the
# real /lib/modules, so the new kernel's initramfs has its modules and the
# running kernel's keeps them.
#
#   SCRIPT=kernel.sh bash test/vm/run.sh <target>
#
# On Debian and Ubuntu a test package from a local repository,
# cairn-vm-kmod (1 installed first, 2 through the panel), does in its
# postinst what a kernel package does: writes to /lib/modules, runs depmod
# and rebuilds the running kernel's initramfs. A cloud image may already
# have the newest kernel; for a real kernel update start from an older
# image of the target (host.sh), for example
#
#   IMAGE_BASE=https://cloud.debian.org/images/cloud/trixie/20261001-2618 \
#   IMAGE_FILE=debian-13-genericcloud-amd64-20261001-2618.qcow2 \
#   SCRIPT=kernel.sh bash test/vm/run.sh debian-13
#
#   kernel.sh          install; the updates through the panel and their
#                      checks; a reboot through the panel
#   kernel.sh after    the newest kernel runs, and the panel with it
set -euo pipefail
grep_q() { grep "$@" >/dev/null; }
R=http://10.0.2.2:8080/releases
. /etc/os-release
step() { printf '  - %s\n' "$*"; }
family=debian
case " $ID ${ID_LIKE:-} " in *" rhel "* | *" fedora "* | *" rocky "* | *" almalinux "*) family=el ;; esac
selinux=no
if command -v getenforce >/dev/null && [ "$(getenforce)" = Enforcing ]; then selinux=yes; fi
# AVC denials of this boot. Cloud images may run without auditd: then the
# kernel's audit messages are only in the journal.
avcs() {
	{
		ausearch -m AVC,USER_AVC -ts boot 2>/dev/null
		journalctl -b _TRANSPORT=audit --no-pager 2>/dev/null
		journalctl -b -k --no-pager 2>/dev/null
	} | grep -E 'avc: +denied' | sort -u || true
}
export DEBIAN_FRONTEND=noninteractive
repo=/srv/cairn-vm-repo
fail() {
	exec 1>&2
	printf 'FAIL: %s\n' "$*"
	echo "--- the job's log:"
	tail -40 /root/job.log 2>/dev/null || true
	echo "--- /boot:"
	ls -l /boot 2>&1 || true
	if [ "$family" = debian ]; then dpkg --audit 2>&1 || true; else dnf -q check 2>&1 || true; fi
	if [ "$selinux" = yes ]; then
		echo "--- AVC denials:"
		avcs | tail -20
	fi
	journalctl -b -u cairn-helper -u cairn-pkg --no-pager -n 60 || true
	exit 1
}

pw=vm-test-password-1
jar=/root/jar elevated=/root/elevated-at
# A browser session is the cookie in the jar and the session key that setup
# and sign-in answer with: keep_key saves it next to the jar, and every
# request sends it (the cookie alone is refused).
skey() { cat "$jar.key" 2>/dev/null || true; }
keep_key() (
	out=$(cat)
	printf '%s' "$out" | sed -n 's/.*"sessionKey":"\([A-Za-z0-9_-]*\)".*/\1/p' >"$jar.key"
	printf '%s\n' "$out"
)
# A fresh install hides the panel behind a secret entry path (panel reads
# it): a request without the cookie that path sets gets a plain 404. enter
# visits the path once for a jar, and again once sign_in removed the jar;
# without an entry it does nothing.
enter() {
	[ -n "${entry:-}" ] || return 0
	grep -qs cairn_entry "${1:-$jar}" || curl -sk -c "${1:-$jar}" -b "${1:-$jar}" -o /dev/null "$base/$entry" || true
}
# A body (-d) goes to curl through a file.
req() {
	local a=() body=""
	enter
	while [ $# -gt 0 ]; do
		if [ "$1" = -d ] && [ $# -gt 1 ]; then
			body=$(mktemp)
			printf '%s' "$2" >"$body"
			a+=(--data-binary "@$body")
			shift 2
		else
			a+=("$1")
			shift
		fi
	done
	curl -sk -c "$jar" -b "$jar" -H "X-Cairn-Session: $(skey)" -H 'X-Cairn-Request: 1' -H 'Content-Type: application/json' "${a[@]}"
	local rc=$?
	[ -z "$body" ] || rm -f "$body"
	return $rc
}
elevate() {
	req -X POST "$base/api/v1/auth/elevate" -d "{\"password\":\"$pw\"}" | grep_q '"elevatedUntil"' || fail "elevate"
	date +%s >"$elevated"
}
# A step-up lasts 10 minutes, and the update alone can take longer: every
# call elevates again first once the last step-up is 8 minutes old (kept in
# a file: calls run in command substitutions).
api() {
	if [ -s "$elevated" ] && [ $(($(date +%s) - $(cat "$elevated"))) -ge 480 ]; then elevate; fi
	req "$@"
}
json() { python3 -c "import json,sys; d=json.load(sys.stdin); print($1)"; }
# The panel's address, once it answers (after a boot it may come up after
# sshd), and its entry path, read again in every part.
panel() {
	port=$(sed -n 's/^listen = "0.0.0.0:\([0-9]*\)"/\1/p' /etc/cairn/config.toml)
	base="https://127.0.0.1:${port}"
	entry=$(sed -n "s/^entry = [\"']\([A-Za-z0-9_-]*\)[\"']\$/\1/p" /etc/cairn/config.toml)
	for _ in $(seq 300); do curl -sk -o /dev/null "$base/api/v1/meta" && return 0; sleep 1; done
	fail "the panel does not answer on $base"
}
sign_in() {
	rm -f "$jar" "$jar.key" "$elevated"
	req -X POST "$base/api/v1/auth/login" -d "{\"username\":\"admin\",\"password\":\"$pw\"}" | keep_key | grep_q '"username":"admin"' || fail "login"
	elevate
}
# run_job METHOD PATH BODY WHAT: start a job and follow its log (into
# /root/job.log) until it ends; it has to succeed. Under emulation a
# system update can take long, and its log keeps the polls short: the
# limit is in time (3 hours), not in polls.
run_job() {
	local r id state="" offset=0 deadline
	r=$(api -X "$1" "$base$2" -d "$3")
	id=$(printf '%s' "$r" | json 'd["job"]["id"]' 2>/dev/null) || fail "$4: $r"
	: >/root/job.log
	deadline=$(($(date +%s) + 10800))
	while [ "$(date +%s)" -lt "$deadline" ]; do
		r=$(api "$base/api/v1/jobs/$id/log?offset=$offset&wait=10")
		printf '%s' "$r" | json 'd["log"]' >>/root/job.log
		offset=$(printf '%s' "$r" | json 'd["offset"]')
		state=$(printf '%s' "$r" | json 'd["job"]["state"]')
		case "$state" in succeeded | failed | canceled | interrupted) break ;; esac
	done
	[ "$state" = succeeded ] || fail "$4: job ${state:-unknown}: $(api "$base/api/v1/jobs/$id")"
}

# The initramfs of a kernel and the number of modules in it.
initrd_of() { if [ "$family" = el ]; then echo "/boot/initramfs-$1.img"; else echo "/boot/initrd.img-$1"; fi; }
modules_in() {
	local f
	f=$(initrd_of "$1")
	[ -s "$f" ] || { echo 0; return 0; }
	if [ "$family" = el ]; then lsinitrd "$f"; else lsinitramfs "$f"; fi 2>/dev/null | grep -c '\.ko' || true
}
# The newest kernel installed (what the panel compares the running one with).
newest() {
	local f
	for f in /boot/vmlinuz-*; do
		f=${f#/boot/vmlinuz-}
		case "$f" in *rescue* | '*') continue ;; esac
		printf '%s\n' "$f"
	done | sort -V | tail -1
}

# cairn-vm-kmod <version>, a package that does what a kernel package does in
# its postinst, in the local repository.
mk_kmod() {
	local d
	d=$(mktemp -d)
	mkdir -p "$d/DEBIAN"
	cat >"$d/DEBIAN/control" <<EOF
Package: cairn-vm-kmod
Version: $1
Architecture: all
Maintainer: Cairn VM test <root@localhost>
Section: kernel
Priority: optional
Description: Cairn VM test: what a kernel package does in its postinst
 Writes to /lib/modules, runs depmod and rebuilds the running kernel's
 initramfs.
EOF
	cat >"$d/DEBIAN/postinst" <<EOF
#!/bin/sh
set -e
[ "\$1" = configure ] || exit 0
k=\$(uname -r)
echo $1 >"/lib/modules/\$k/cairn-vm-kmod"
depmod -a "\$k"
update-initramfs -u -k "\$k"
EOF
	chmod 0755 "$d/DEBIAN/postinst"
	dpkg-deb -b "$d" "$repo/cairn-vm-kmod_$1_all.deb" >/dev/null || fail "building cairn-vm-kmod $1"
	rm -rf "$d"
}
# A flat repository with both versions, which apt trusts without a
# signature: it only exists in this VM.
mk_repo() {
	local f
	mkdir -p "$repo"
	chmod 755 "$repo"
	mk_kmod 1
	mk_kmod 2
	for f in "$repo"/*.deb; do
		dpkg-deb -f "$f"
		printf 'Filename: ./%s\nSize: %s\nSHA256: %s\n\n' "${f##*/}" "$(stat -c %s "$f")" "$(sha256sum "$f" | cut -d' ' -f1)"
	done >"$repo/Packages"
	{
		printf 'Origin: cairn-vm\nLabel: cairn-vm\nDate: %s\nSHA256:\n' "$(LC_ALL=C date -u '+%a, %d %b %Y %H:%M:%S UTC')"
		printf ' %s %s Packages\n' "$(sha256sum "$repo/Packages" | cut -d' ' -f1)" "$(stat -c %s "$repo/Packages")"
	} >"$repo/Release"
	chmod 644 "$repo"/*
}

part_first() {
	local old n0 n1 n2 before new kmod=no list kernels n d r
	echo "== ${PRETTY_NAME} (VM, a kernel update through the panel)"
	command -v curl >/dev/null || fail "no curl"
	curl -fsSL "$R/latest/download/install.sh" -o /root/install.sh
	sh /root/install.sh --mirror "$R" --lang en --yes >/root/install.log 2>&1 || { tail -30 /root/install.log >&2; fail "install.sh"; }
	panel
	token=$(grep -o 'token=[A-Za-z0-9_-]*' /root/install.log | head -1 | cut -d= -f2)
	req -X POST "$base/api/v1/setup" -d "{\"token\":\"$token\",\"username\":\"admin\",\"password\":\"$pw\",\"locale\":\"en\"}" | keep_key |
		grep_q '"username":"admin"' || fail "setup"
	sign_in
	old=$(uname -r)
	if [ "$family" = debian ]; then
		mk_repo
		apt-get -o DPkg::Lock::Timeout=900 install -y "$repo/cairn-vm-kmod_1_all.deb" >/root/kmod.log 2>&1 ||
			{ tail -30 /root/kmod.log >&2; fail "installing cairn-vm-kmod 1"; }
		[ "$(cat "/lib/modules/$old/cairn-vm-kmod" 2>/dev/null)" = 1 ] || fail "cairn-vm-kmod 1: its postinst did not run"
		printf 'Types: deb\nURIs: file:%s\nSuites: ./\nTrusted: yes\n' "$repo" >/etc/apt/sources.list.d/cairn-vm.sources
		kmod=yes
	fi
	n0=$(modules_in "$old")
	[ "$n0" -gt 0 ] || fail "the running kernel's initramfs $(initrd_of "$old") has no modules before the update"
	before=$(newest)
	step "installed; running kernel $old, $n0 modules in its initramfs; newest installed $before$([ "$kmod" = yes ] && echo '; cairn-vm-kmod 1 installed, 2 in a local repository')"

	run_job POST /api/v1/host/updates/check '' "updates check"
	list=$(api "$base/api/v1/host" | json '" ".join(sorted(p["name"] for p in d["updates"]["packages"]))')
	kernels=$(api "$base/api/v1/host" | json '" ".join(p["name"] for p in d["updates"]["packages"] if p["name"].startswith("linux-image") or p["name"] in ("kernel", "kernel-core"))')
	n=$(printf '%s\n' "$list" | wc -w)
	if [ "$kmod" = yes ]; then
		case " $list " in *" cairn-vm-kmod "*) ;; *) fail "the update list lacks cairn-vm-kmod: $list" ;; esac
	fi
	step "updates checked through the panel: $n pending; kernel packages among them: ${kernels:-none}"

	run_job POST /api/v1/host/updates/install '{"securityOnly":false}' "installing the updates"
	! grep -nE 'Read-only file system|depmod: FATAL|W: missing /lib/modules|dpkg: error|more space on the /usr/lib/modules' /root/job.log ||
		fail "the update's log shows the package manager kept from the kernel modules"
	if [ "$family" = debian ]; then
		d=$(dpkg --audit 2>&1 || true)
		[ -z "$d" ] || fail "dpkg --audit after the update: $d"
		! dpkg -l | grep -E '^(iU|iF|iH|iW|iT)' || fail "packages left half installed"
	else
		d=$(dnf -q check 2>&1 || true)
		[ -z "$d" ] || fail "dnf check after the update: $d"
	fi
	step "all updates installed through the panel; the package database is clean"

	if [ "$kmod" = yes ]; then
		[ "$(dpkg-query -W -f '${Version}' cairn-vm-kmod)" = 2 ] || fail "cairn-vm-kmod is $(dpkg-query -W -f '${Version}' cairn-vm-kmod), want 2"
		[ "$(cat "/lib/modules/$old/cairn-vm-kmod" 2>/dev/null)" = 2 ] || fail "the postinst of cairn-vm-kmod 2 could not write to /lib/modules/$old"
		n1=$(modules_in "$old")
		[ "$n1" -ge "$n0" ] || fail "after cairn-vm-kmod 2 rebuilt it, the running kernel's initramfs has $n1 modules, $n0 before"
		step "cairn-vm-kmod 1 to 2 through the panel: its postinst wrote to /lib/modules/$old, ran depmod and update-initramfs; the running kernel's initramfs has $n1 modules ($n0 before)"
	else
		step "the test package that does what a kernel package does is for Debian and Ubuntu (dpkg): skipped on $PRETTY_NAME"
	fi

	new=$(newest)
	if [ "$new" != "$before" ]; then
		[ "$new" != "$old" ] || fail "the newest kernel is still the running one"
		[ -s "/lib/modules/$new/modules.dep" ] || fail "kernel $new: no /lib/modules/$new/modules.dep"
		n2=$(modules_in "$new")
		[ "$n2" -gt 0 ] || fail "kernel $new: no modules in its initramfs $(initrd_of "$new")"
		# Rebuilt by another package or not, it keeps its modules (a rebuild
		# that does not see /lib/modules leaves fewer, or none).
		n1=$(modules_in "$old")
		[ "$n1" -ge "$n0" ] || fail "the running kernel's initramfs has $n1 modules after the update, $n0 before"
		if [ "$family" = el ]; then
			[ "$(grubby --default-kernel)" = "/boot/vmlinuz-$new" ] || fail "the boot loader's default is $(grubby --default-kernel), not $new"
			d=$(rpm -V "kernel-core-$new" 2>&1 || true)
			[ -z "$d" ] || fail "rpm -V kernel-core-$new: $d"
			d=$(avcs | grep -E 'dracut|depmod|kmod|kernel-install' || true)
			[ -z "$d" ] || fail "SELinux denials while the kernel went in: $d"
		fi
		api "$base/api/v1/host" | json "d[\"rebootRequired\"] and d[\"kernel\"][\"latest\"] == \"$new\" and d[\"kernel\"][\"running\"] == \"$old\"" |
			grep_q True || fail "the host page after the kernel update: $(api "$base/api/v1/host" | json 'd["kernel"], d["rebootRequired"]')"
		step "kernel $new installed through the panel (running $old): modules.dep there, $n2 modules in its initramfs, the running kernel's has $n1 ($n0 before)$([ "$family" = el ] && echo '; it is the boot default, rpm -V clean, no SELinux denial'); the panel asks for a reboot"
	else
		[ -z "$kernels" ] || fail "the panel listed kernel packages ($kernels) but no new kernel is in /boot"
		step "no kernel update for this image (newest kernel $before): for a real one start from an older image (IMAGE_BASE, IMAGE_FILE; see kernel.sh)"
	fi
	echo "$new" >/root/kernel-expect

	r=""
	for _ in $(seq 30); do
		r=$(api -X POST "$base/api/v1/host/reboot")
		printf '%s' "$r" | grep_q '"at"' && break
		printf '%s' "$r" | grep_q '"host.reboot_busy"' || fail "reboot: $r"
		sleep 2
	done
	printf '%s' "$r" | grep_q '"at"' || fail "reboot: $r"
	step "the machine restarts (through the panel)"
	echo "== NEXT reboot after $(cat /proc/sys/kernel/random/boot_id)"
}

part_after() {
	local want state failed d
	want=$(cat /root/kernel-expect)
	[ "$(uname -r)" = "$want" ] || fail "kernel $(uname -r) runs after the reboot, want $want (the newest installed)"
	[ -s "/lib/modules/$want/modules.dep" ] || fail "no modules.dep for the running kernel"
	state=$(timeout 600 systemctl is-system-running --wait 2>/dev/null || true)
	failed=$(systemctl list-units --failed --plain --no-legend 2>/dev/null | awk '{print $1}' | tr '\n' ' ')
	case "$state" in
		running) ;;
		degraded) ! printf '%s' "$failed" | grep_q cairn || fail "units of the panel failed after the reboot: $failed" ;;
		*) fail "the system is $state after the reboot (failed: $failed)" ;;
	esac
	panel
	# Through the entry again, in a jar of its own: the session's is from
	# before the reboot.
	rm -f /root/meta-jar
	enter /root/meta-jar
	[ "$(curl -sk -b /root/meta-jar -o /dev/null -w '%{http_code}' "$base/api/v1/meta")" = 200 ] || fail "the panel does not answer 200"
	rm -f /root/meta-jar
	sign_in
	api "$base/api/v1/host" | json "d[\"kernel\"][\"running\"] == \"$want\" and not d[\"rebootRequired\"]" | grep_q True ||
		fail "the host page after the reboot: $(api "$base/api/v1/host" | json 'd["kernel"], d["rebootRequired"]')"
	# The firewall loads its kernel modules (nf_tables) from the new kernel's
	# /lib/modules.
	api "$base/api/v1/firewall" | json 'd["enabled"] and d["loaded"]' | grep_q True || fail "the firewall is not in force after the reboot: $(api "$base/api/v1/firewall")"
	if [ "$selinux" = yes ]; then
		d=$(avcs | grep -E 'dracut|depmod|kmod|kernel|cairn' || true)
		[ -z "$d" ] || fail "SELinux denials since the boot: $d"
	fi
	step "after the reboot: kernel $want runs (the newest installed), the system is $state${failed:+ (failed: $failed)}; the panel answers 200, asks for no reboot, and its firewall is in force"
	echo "== PASS: ${PRETTY_NAME} (VM, a kernel update through the panel)"
}

case "${1:-}" in
	"") part_first ;;
	after) part_after ;;
	*)
		echo "usage: kernel.sh [after]" >&2
		exit 2
		;;
esac
