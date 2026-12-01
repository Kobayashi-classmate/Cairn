#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
#
# Runs as root inside the test VM (see run.sh), in parts around power cuts:
# a change made through the panel, and a second later the machine reset
# without syncing its disks (sysrq b; what reached the virtual disk stays,
# as it would on a disk that lost power). After the boot the files the
# panel wrote are there with the change, none of them empty, and the panel,
# its firewall and sshd run.
#
# Before each change the file systems are made lazier than their defaults
# (ext4 commits its journal every 60 s instead of 5, XFS forces its log
# every 60 s instead of 30, dirty data waits 60 s), after a sync: what the
# panel does not flush to the disk itself is then lost in the cut every
# time, not only when the cut comes early enough. The boot brings the
# defaults back.
#
#   SCRIPT=powercut.sh bash test/vm/run.sh <target>
#
#   powercut.sh          install; a firewall rule (8095) added and
#                        confirmed; cut
#   powercut.sh rule     the rule is there; the SSH port 2222 added next
#                        to 22; cut
#   powercut.sh port     sshd listens on 2222 too, then moved back; with
#                        the nftables backend: the firewall switched off,
#                        its rules file removed, switched on again (a new
#                        file) and confirmed; cut
#   powercut.sh enabled  the new rules file is there and loaded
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
backend=$(cat /root/cut-backend 2>/dev/null || true)
# The file the backend keeps its rules in: the panel writes it, except
# ufw's, which ufw writes.
case "$backend" in
	nftables) rules_file=/etc/cairn-firewall/cairn.nft ;;
	ufw) rules_file=/etc/ufw/user.rules ;;
	*) rules_file=/etc/firewalld/policies/cairn.xml ;;
esac
rules() {
	case "$backend" in
		nftables) nft list table inet cairn ;;
		ufw) ufw status ;;
		firewalld) firewall-cmd --info-policy=cairn ;;
	esac 2>&1 || true
}
ssh_ports() { ss -Htln | awk '{print $4}' | grep -oE ':(22|2222)$' | sort -u | tr '\n' ' '; }
fail() {
	exec 1>&2
	printf 'FAIL: %s\n' "$*"
	echo "--- the rules ($backend):"
	rules
	echo "--- the panel's files:"
	ls -l /etc/ssh/sshd_config.d /var/lib/cairn-helper /var/lib/cairn-helper/firewall /etc/cairn-firewall 2>&1 || true
	tail -30 /root/job.log 2>/dev/null || true
	if [ "$selinux" = yes ]; then
		echo "--- AVC denials:"
		avcs | tail -20
	fi
	journalctl -b -u cairn-helper -u cairn-web -u cairn-firewall --no-pager -n 60 || true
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
# A step-up lasts 10 minutes: every call elevates again first once the
# last step-up is 8 minutes old (kept in a file: calls run in command
# substitutions).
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
run_job() { # method path body what: the job has to succeed; its log in /root/job.log
	local r id state="" offset=0 deadline
	r=$(api -X "$1" "$base$2" -d "$3")
	id=$(printf '%s' "$r" | json 'd["job"]["id"]' 2>/dev/null) || fail "$4: $r"
	: >/root/job.log
	deadline=$(($(date +%s) + 1800))
	while [ "$(date +%s)" -lt "$deadline" ]; do
		r=$(api "$base/api/v1/jobs/$id/log?offset=$offset&wait=10")
		printf '%s' "$r" | json 'd["log"]' >>/root/job.log
		offset=$(printf '%s' "$r" | json 'd["offset"]')
		state=$(printf '%s' "$r" | json 'd["job"]["state"]')
		case "$state" in succeeded | failed | canceled | interrupted) break ;; esac
	done
	[ "$state" = succeeded ] || fail "$4: job ${state:-unknown}: $(api "$base/api/v1/jobs/$id")"
}
# A firewall change counts once it is confirmed over a connection opened
# after it: confirm as the page does, a second later, then again while the
# server asks to retry.
confirm() { # id what
	local r tries
	sleep 1
	for tries in $(seq 20); do
		r=$(api -X POST "$base/api/v1/firewall/confirm" -d "{\"id\":\"$1\"}")
		printf '%s' "$r" | grep_q '^{}' && return 0
		printf '%s' "$r" | grep_q '"firewall.confirm_retry"' || fail "$2: confirm: $r"
		sleep 1.5
	done
	fail "$2: still asked to retry the confirmation after $tries tries: $r"
}

# The file systems holding /etc and the panel's state: everything written
# so far to the disk, then lazy until the boot.
lazy_fs() {
	local m t
	sync
	sysctl -qw vm.dirty_expire_centisecs=6000 vm.dirty_writeback_centisecs=6000
	lazy=""
	for m in $({ findmnt -no TARGET -T /etc; findmnt -no TARGET -T /var/lib/cairn-helper; findmnt -no TARGET -T /var/lib/cairn; } | sort -u); do
		t=$(findmnt -no FSTYPE "$m")
		case "$t" in
			ext4) mount -o remount,commit=60 "$m" || fail "remounting $m with commit=60" ;;
			xfs) echo 6000 >/proc/sys/fs/xfs/xfssyncd_centisecs || fail "fs.xfs.xfssyncd_centisecs" ;;
		esac
		lazy="$lazy $m ($t)"
	done
}
# Power off in a second: sysrq b resets the machine at once, without
# syncing or unmounting anything. It runs in a unit of its own, so that
# this part ends first and its output reaches host.sh.
power_cut() { # the part after the boot
	echo 1 >/proc/sys/kernel/sysrq
	systemd-run --quiet --no-block --unit=cairn-vm-cut /bin/sh -c 'sleep 1; echo b >/proc/sysrq-trigger' || fail "setting the power cut off"
	echo "== NEXT reboot $1 $(cat /proc/sys/kernel/random/boot_id)"
}
# After the boot: none of the panel's files is empty, its state files
# parse, its database is sound, the panel runs and its firewall is in force
# with nothing pending.
after_cut() {
	local f files empty="" db fw
	panel
	sign_in
	mapfile -t files < <(find /etc/ssh/sshd_config.d /var/lib/cairn-helper/firewall /etc/cairn-firewall /etc/firewalld/policies -type f 2>/dev/null)
	for f in /var/lib/cairn-helper/ssh.json /etc/ufw/user.rules /etc/ufw/user6.rules /etc/ufw/before.rules /etc/ufw/before6.rules; do
		[ ! -e "$f" ] || files+=("$f")
	done
	checked=0
	for f in "${files[@]}"; do
		# Empty by design: the firewall's lock file, and the mark that the
		# panel switched IPv4 forwarding on.
		case "$f" in /var/lib/cairn-helper/firewall/lock | */ip-forward-on) continue ;; esac
		checked=$((checked + 1))
		[ -s "$f" ] || empty="$empty $f"
	done
	[ -z "$empty" ] || fail "empty after the power cut:$empty"
	python3 - <<'EOF' || fail "a state file of the helper does not parse after the power cut"
import json, os
for f in ("/var/lib/cairn-helper/firewall/state.json", "/var/lib/cairn-helper/ssh.json"):
    if os.path.exists(f):
        with open(f) as fh:
            json.load(fh)
EOF
	# SQLite before 3.37 (EL 9 has 3.34) cannot parse the panel's STRICT
	# tables: with writable_schema it skips that error and still checks
	# every page (a damaged one is still an error).
	db=$(cd / && runuser -u cairn -- python3 - <<'EOF' 2>&1 || true
import sqlite3
c = sqlite3.connect("/var/lib/cairn/cairn.db")
if sqlite3.sqlite_version_info < (3, 37):
    c.execute("pragma writable_schema=on")
print(c.execute("pragma integrity_check").fetchone()[0])
EOF
	)
	[ "$db" = ok ] || fail "the panel's database after the power cut: $db"
	[ "$(systemctl is-active cairn-web.service)" = active ] || fail "cairn-web is not running after the power cut"
	fw=$(api "$base/api/v1/firewall")
	printf '%s' "$fw" | json 'd["enabled"] and d["loaded"] and d["pending"] is None' | grep_q True || fail "the firewall after the power cut: $fw"
	! journalctl -b -u cairn-helper --no-pager | grep -F "state file is empty" || fail "the helper found an empty state file"
	# At its start the helper writes the rules again when the backend's
	# files do not hold what its state says: the backend's file lost the
	# change (or a normal boot renders other rules, which it should not).
	rewritten=$(journalctl -b -u cairn-helper --no-pager | grep -c "rewritten in this version's form" || true)
}

part_first() {
	local fw r id
	echo "== ${PRETTY_NAME} (VM, power cuts)"
	command -v curl >/dev/null || fail "no curl"
	curl -fsSL "$R/latest/download/install.sh" -o /root/install.sh
	sh /root/install.sh --mirror "$R" --lang en --yes >/root/install.log 2>&1 || { tail -30 /root/install.log >&2; fail "install.sh"; }
	panel
	token=$(grep -o 'token=[A-Za-z0-9_-]*' /root/install.log | head -1 | cut -d= -f2)
	[ -n "$token" ] || { tail -30 /root/install.log >&2; fail "no setup link in the installer's output"; }
	# The first answer may come while the panel still starts its parts.
	for try in 1 2 3; do
		r=$(req -X POST "$base/api/v1/setup" -d "{\"token\":\"$token\",\"username\":\"admin\",\"password\":\"$pw\",\"locale\":\"en\"}" | keep_key)
		if printf '%s' "$r" | grep_q '"username":"admin"'; then break; fi
		[ "$try" != 3 ] || fail "setup: $r"
		sleep 5
	done
	sign_in
	fw=$(api "$base/api/v1/firewall")
	backend=$(printf '%s' "$fw" | json 'd["backend"] if d["enabled"] and d["loaded"] else ""')
	case "$backend" in nftables | ufw | firewalld) ;; *) fail "the installer did not switch the firewall on: $fw" ;; esac
	echo "$backend" >/root/cut-backend
	step "installed, firewall on ($backend)"

	lazy_fs
	r=$(api -X POST "$base/api/v1/firewall/rules" -d '{"action":"allow","protocol":"tcp","ports":["8095"],"note":"power cut"}')
	id=$(printf '%s' "$r" | json 'd["pending"]["id"]') || fail "rule 8095: $r"
	confirm "$id" "rule 8095"
	step "file systems made lazy:$lazy; a firewall rule for 8095 added and confirmed; the power goes a second later"
	power_cut rule
}

part_rule() {
	local note=""
	after_cut
	grep_q 8095 /var/lib/cairn-helper/firewall/state.json || fail "state.json lost the confirmed rule for 8095"
	api "$base/api/v1/firewall" | json 'any("8095" in r["ports"] for r in d["rules"])' | grep_q True || fail "the panel lost rule 8095"
	grep_q 8095 "$rules_file" || fail "$rules_file lost rule 8095"
	rules | grep_q 8095 || fail "rule 8095 is not in force after the power cut"
	if [ "$backend" = ufw ]; then
		note=" (ufw's own files: $([ "$rewritten" = 0 ] && echo 'kept the rule' || echo 'the helper added the rule again at its start'))"
	else
		[ "$rewritten" = 0 ] || fail "the helper wrote the rules again at its start: $rules_file had lost the change"
	fi
	step "after the power cut: none of the $checked files of the panel's firewall and SSH settings is empty, state.json and $rules_file have rule 8095, it is in force$note; the panel's database is sound, the panel runs"

	lazy_fs
	run_job POST /api/v1/ssh/port '{"port":2222,"closeAfterMinutes":30}' "ssh port 2222"
	for _ in $(seq 10); do
		[ "$(ssh_ports)" = ":22 :2222 " ] && break
		sleep 1
	done
	[ "$(ssh_ports)" = ":22 :2222 " ] || fail "sshd ports before the cut: $(ssh_ports)"
	step "file systems made lazy again; the SSH port 2222 added next to 22 through the panel; the power goes a second later"
	power_cut port
}

part_port() {
	local r id p
	after_cut
	for p in 22 2222; do
		grep_q -x "Port $p" /etc/ssh/sshd_config.d/00-cairn.conf ||
			fail "the panel's sshd drop-in lost port $p in the power cut: $(cat /etc/ssh/sshd_config.d/00-cairn.conf 2>&1)"
	done
	json '(d.get("pending") or {}).get("newPort") == 2222' </var/lib/cairn-helper/ssh.json | grep_q True ||
		fail "ssh.json lost the pending move: $(cat /var/lib/cairn-helper/ssh.json)"
	for _ in $(seq 30); do
		[ "$(ssh_ports)" = ":22 :2222 " ] && break
		sleep 1
	done
	[ "$(ssh_ports)" = ":22 :2222 " ] || fail "sshd listens on $(ssh_ports) after the power cut"
	rules | grep_q 2222 || fail "the firewall does not let 2222 in after the power cut"
	if [ "$family" = el ]; then
		semanage port -l | grep -E '^ssh_port_t' | grep_q 2222 || fail "SELinux lost the type of port 2222: $(semanage port -l | grep -E '^ssh_port_t')"
	fi
	api "$base/api/v1/ssh" | json '(d["pending"] or {}).get("newPort") == 2222' | grep_q True || fail "the SSH page after the power cut: $(api "$base/api/v1/ssh")"
	[ "$backend" = ufw ] || [ "$rewritten" = 0 ] || fail "the helper wrote the rules again at its start: $rules_file had lost port 2222"
	run_job POST /api/v1/ssh/port/cancel '' "moving back to 22"
	[ "$(ssh_ports)" = ":22 " ] || fail "after moving back: $(ssh_ports)"
	step "after the power cut: none of the $checked files is empty, the sshd drop-in and ssh.json have the move, sshd listens on 22 and 2222, the firewall lets 2222 in$([ "$family" = el ] && echo ', SELinux keeps its type'); moved back to 22"

	if [ "$backend" != nftables ]; then
		step "a rules file the panel creates anew (switching the firewall on): for the nftables backend, skipped with $backend"
		echo "== PASS: ${PRETTY_NAME} (VM, power cuts)"
		return 0
	fi
	run_job POST /api/v1/firewall/disable '' "switching the firewall off"
	! nft list table inet cairn >/dev/null 2>&1 || fail "the table is still loaded after switching off"
	rm -f /etc/cairn-firewall/cairn.nft
	lazy_fs
	run_job POST /api/v1/firewall/enable '' "switching the firewall on"
	r=$(api "$base/api/v1/firewall")
	id=$(printf '%s' "$r" | json 'd["pending"]["id"]') || fail "switching on left nothing to confirm: $r"
	confirm "$id" "switching the firewall on"
	[ -s /etc/cairn-firewall/cairn.nft ] || fail "no cairn.nft after switching on"
	step "the firewall switched off, cairn.nft removed (on the disk), switched on again through the panel (a new cairn.nft) and confirmed; the power goes a second later"
	power_cut enabled
}

part_enabled() {
	after_cut
	[ "$(head -1 /etc/cairn-firewall/cairn.nft)" = '#!/usr/sbin/nft -f' ] || fail "cairn.nft after the power cut: $(head -3 /etc/cairn-firewall/cairn.nft)"
	nft list table inet cairn >/dev/null 2>&1 || fail "the table is not loaded after the power cut"
	[ "$(systemctl is-enabled cairn-firewall.service)" = enabled ] || fail "cairn-firewall.service is $(systemctl is-enabled cairn-firewall.service) after the power cut"
	[ "$(systemctl is-active cairn-firewall.service)" = active ] || fail "cairn-firewall.service did not load the rules at boot"
	[ "$rewritten" = 0 ] || fail "the helper wrote the rules again at its start: cairn.nft had lost the change"
	step "after the power cut: the new cairn.nft is there (none of the $checked files is empty) and loaded at boot by cairn-firewall.service (enabled); the panel shows the firewall on, nothing pending"
	echo "== PASS: ${PRETTY_NAME} (VM, power cuts)"
}

case "${1:-}" in
	"") part_first ;;
	rule | port | enabled) "part_$1" ;;
	*)
		echo "usage: powercut.sh [rule|port|enabled]" >&2
		exit 2
		;;
esac
