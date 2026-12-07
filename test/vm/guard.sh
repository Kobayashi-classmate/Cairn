#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
#
# Runs as root inside the test VM (see run.sh): intrusion prevention (the
# guard, cairn-guard.service; plan P2 3.9) against the real sshd, journald,
# nftables and panel, with SELinux enforcing on EL.
#
#   SCRIPT=guard.sh bash test/vm/run.sh rocky-9
#   SCRIPT='guard.sh ssh panel' bash test/vm/run.sh debian-13   (some sections only)
#
# Every connection from the test host arrives at the guest from QEMU's
# 10.0.2.2, which the installer put on the guard's list of addresses never
# banned (this script runs through it, under sudo): nothing done from that
# side can be banned, and nothing here bans it or loopback. The attackers
# are network namespaces inside the guest instead, each joined to the
# guest's root namespace by a veth pair and talking to the guest's address
# on that link: their packets come in on the veth, through the root
# namespace's prerouting hook where the guard's chain sits, like packets
# from another host (loopback, which the chain lets through first, is
# never used). Their addresses are in 198.18.0.0/15 (RFC 2544, set aside
# for tests and never routed; neither QEMU's 10.0.2.0/24, Docker's
# networks nor security.sh's 10.99.0.0/16): 198.18.N.0/24 with N counting
# the runs, so that a run again in a kept VM meets no ban, offence or
# exemption the guard remembers from the last one; namespace X is
# 198.18.N.(4i+2) on a /30 with the guest at 198.18.N.(4i+1). The IPv6
# attacker uses fd6a:7e5f:N::/48 (a unique local prefix).
#
# The failed SSH sign-ins are real: ssh in a namespace typing passwords
# through SSH_ASKPASS (SSH_ASKPASS_REQUIRE=force, OpenSSH 8.4 and later on
# every target's client) at a user made for the test, with password
# sign-in on through the panel's SSH settings for the time of the test.
# OpenSSH 9.8 and later (Debian 13, Ubuntu 26.04, AlmaLinux 10) refuse a
# source for a while by themselves after a few failed connections
# (PerSourcePenalties): a drop-in exempts the test's ranges from that, so
# that what the test counts is the guard's doing. sshd logs as ssh.service
# on Debian and Ubuntu and sshd.service on EL, through sshd-session from
# 9.8 and sshd-auth from 10.0; the guard reads all of them.
#
# Sections, in the order of SECTIONS (arguments name some of them):
#
#   install   after the install: the unit enabled and running in its
#             sandbox (CapabilityBoundingSet cap_net_admin, journalctl its
#             child), the table loaded, cairn guard says on, 10.0.2.2 on
#             the list never banned (origin install: found through the
#             process tree, sudo drops SSH_CONNECTION), no errors logged
#   ssh       namespace A: wrong passwords for an existing and for an
#             unknown user up to one short of the threshold (no ban), a
#             correct sign-in (which clears nothing), one more failure: A
#             banned on the SSH port only (set ssh4), the panel's port open
#             to it, namespace B unaffected; the ban in cairn guard and the
#             API with source, reason and user, notified (security.ban),
#             not audited. The same over IPv6: the /64 is banned (another
#             address in it too), another /64 is not
#   keys      (A banned: the guard at work) namespace C offers five wrong
#             keys before the right one (signed in, twice), and five or
#             seven wrong ones alone in six connections (more than a ban
#             takes; seven exceeds MaxAuthTries): C in no set, no ban.
#             No sshd line for rejected keys is assumed (at sshd's default
#             level there is none), only that sshd saw the connections
#   panel     namespace D fails the panel's sign-in (through the entry
#             path): banned from the panel's port, SSH still open to it;
#             Basic Auth turned on, namespace Q fails it: banned the same
#             way; Basic Auth off again
#   expiry    the SSH ban time set to 60 s: namespace E banned, reaches SSH
#             again once the ban expired (in the history as expired); a
#             second ban lasts twice as long. Meanwhile, with A's ban: a
#             restart of cairn-guard, a flush by nftables.service (nftables
#             backend: its restart, passed on by cairn-guard-follow.service,
#             and its reload, by ReloadPropagatedFrom; back at once) and the
#             table deleted by hand (put right by the daemon's 10 s check):
#             the ban is back each time, its remaining time not longer than
#             before
#   allow     namespace F on the list never banned fails seven times
#             unbanned; administrator G signed in from its namespace is
#             exempt: its failed panel sign-ins do not count, its SSH
#             failures ban it from SSH, and a ban on every port leaves it
#             the panel's port (but not port 80)
#   firewall  the panel's firewall switched off and on again (confirmed):
#             A stays banned, B not; the table, deleted by hand before
#             each, back within 3 s (the helper has the guard reload after
#             every apply); the table's ports are the SSH and panel ports
#             the guard reports
#   probes    (when the guard has a probe source) namespace I asks for
#             wrong paths without Sec-Fetch-Site: banned from the panel's
#             port; namespace J the same with Sec-Fetch-Site: cross-site:
#             no line, no ban; namespace K presents a wrong API token
#             through the entry: banned (source panel, reason token)
#   console   namespace H banned on every port through the API, lifted
#             with cairn guard unban; cairn guard off stops the unit and
#             removes the table; the panel switches it on again; cairn
#             guard unban --all with nothing banned is no error
#   reboot    namespace R banned on SSH and 192.0.2.77 banned by hand,
#             then the machine restarts through the panel and the script
#             goes on in its part "booted" (host.sh): both bans in force
#             again, their remaining times only shorter, R still blocked;
#             then cleaned up
#
# The end of each run (or a failure) puts back what it changed: no bans,
# no namespaces, the test users and sshd drop-in gone, password sign-in
# and the guard's settings as they were, Basic Auth off, the firewall on.
# With HOLD_ON_FAIL set (host.sh passes it on) a failure leaves everything
# as it is for a look; "guard.sh cleanup" puts it back afterwards. On EL,
# SELinux may deny nothing to cairn-helper, nft or journalctl.
set -euo pipefail
grep_q() { grep "$@" >/dev/null; }
R=http://10.0.2.2:8080/releases
. /etc/os-release
step() { printf '  - %s\n' "$*"; }
SECTIONS=(install ssh keys panel expiry allow firewall probes console reboot)
family=debian
case " $ID ${ID_LIKE:-} " in *" rhel "* | *" fedora "* | *" rocky "* | *" almalinux "*) family=el ;; esac
selinux=no
if command -v getenforce >/dev/null && [ "$(getenforce)" = Enforcing ]; then selinux=yes; fi
export DEBIAN_FRONTEND=noninteractive

# This script's files, kept over the reboot.
work=/root/guard-vm
mkdir -p "$work"
chmod 700 "$work"

# AVC denials of this boot. Cloud images may run without auditd: then the
# kernel's audit messages are only in the journal.
avcs() {
	{
		ausearch -m AVC,USER_AVC -ts boot 2>/dev/null
		journalctl -b _TRANSPORT=audit --no-pager 2>/dev/null
		journalctl -b -k --no-pager 2>/dev/null
	} | grep -E 'avc: +denied' | sort -u || true
}
# The denials that concern the guard: its daemon and its children.
denials() {
	[ "$selinux" = yes ] || return 0
	avcs | grep -E 'comm="(cairn-helper|nft|journalctl)"' || true
}
fail() {
	exec 1>&2
	printf 'FAIL: %s\n' "$*"
	echo "--- cairn guard:"
	cairn guard -lang en 2>&1 || true
	echo "--- the guard's table:"
	nft list table inet cairn_guard 2>&1 | head -60 || true
	echo "--- cairn-guard.service:"
	systemctl status cairn-guard.service --no-pager -n 0 2>&1 || true
	journalctl -u cairn-guard -u cairn-web -u cairn-helper --since "@$(cat "$work/t0" 2>/dev/null || echo 0)" --no-pager -n 60 2>&1 || true
	if [ "$selinux" = yes ]; then
		echo "--- AVC denials:"
		denials | tail -20
	fi
	exit 1
}

# --- The panel: installed from the test releases, an administrator signed
# in and re-authenticated (the API helpers are docker.sh's).
pw=vm-test-password-1
jar=$work/jar elevated=$work/elevated-at
port="" base="" entry=""
panel_conf() {
	port=$(sed -n "s/^listen = [\"']0\.0\.0\.0:\([0-9]*\)[\"'].*/\1/p" /etc/cairn/config.toml)
	base="https://127.0.0.1:${port}"
	entry=$(sed -n "s/^entry = [\"']\([A-Za-z0-9_-]*\)[\"']\$/\1/p" /etc/cairn/config.toml)
}
enter() {
	[ -n "$entry" ] || return 0
	grep -qs cairn_entry "${1:-$jar}" || curl -sk -c "${1:-$jar}" -b "${1:-$jar}" -o /dev/null "$base/$entry" || true
}
skey() { cat "${1:-$jar}.key" 2>/dev/null || true; }
keep_key() (
	out=$(cat)
	printf '%s' "$out" | sed -n 's/.*"sessionKey":"\([A-Za-z0-9_-]*\)".*/\1/p' >"${1:-$jar}.key"
	printf '%s\n' "$out"
)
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
# A step-up lasts 10 minutes: every call elevates again first once the last
# one is 8 minutes old.
api() {
	if [ -s "$elevated" ] && [ $(($(date +%s) - $(cat "$elevated"))) -ge 480 ]; then elevate; fi
	req "$@"
}
json() { python3 -c "import json,sys; d=json.load(sys.stdin); print($1)"; }
# show EXPR [ARG...]: prints EXPR over the JSON value d on stdin, the
# arguments in a; a tuple space-separated. ban(KEY[, SOURCE]) is the ban
# of KEY in a guard status (None when there is none).
show() {
	python3 -c '
import json, sys
d = json.load(sys.stdin)
a = sys.argv[2:]
def ban(key, source=None):
    for b in (d.get("daemon") or {}).get("bans", []):
        if b["key"] == key and source in (None, b["source"]):
            return b
    return None
v = eval(sys.argv[1])
print(" ".join(map(str, v)) if isinstance(v, tuple) else v)' "$@"
}
# gstat EXPR [ARG...]: EXPR over the guard's status (GET /api/v1/guard).
gstat() { api "$base/api/v1/guard" | show "$@"; }
# start_job METHOD PATH [BODY]: starts a job and prints its ID, "" when the
# request was refused (the answer is in $work/answer).
start_job() {
	local r
	r=$(api -X "$1" "$base$2" ${3:+-d "$3"})
	printf '%s' "$r" >"$work/answer"
	printf '%s' "$r" | python3 -c 'import json, sys
try:
    print(json.load(sys.stdin).get("job", {}).get("id", ""))
except ValueError:
    print("")'
}
# wait_job ID: waits for the job to end and prints "<state> <error code>";
# its log is in $work/job.log.
wait_job() {
	local r="" state="" offset=0
	: >"$work/job.log"
	for _ in $(seq 300); do
		r=$(api "$base/api/v1/jobs/$1/log?offset=$offset&wait=20")
		printf '%s' "$r" | python3 -c 'import json,sys; print(json.load(sys.stdin)["log"], end="")' >>"$work/job.log"
		offset=$(printf '%s' "$r" | json 'd["offset"]')
		state=$(printf '%s' "$r" | json 'd["job"]["state"]')
		case "$state" in succeeded | failed | canceled | interrupted) break ;; esac
	done
	printf '%s %s\n' "$state" "$(printf '%s' "$r" | json '(d["job"].get("error") or {}).get("code", "")')"
}
# follow METHOD PATH [BODY]: a job that must succeed; its ID in $job.
job=""
follow() {
	local out
	job=$(start_job "$@")
	[ -n "$job" ] || fail "$1 $2 not started: $(cat "$work/answer")"
	out=$(wait_job "$job")
	[ "${out%% *}" = succeeded ] || fail "$1 $2 ended $out: $(tail -20 "$work/job.log")"
}
# confirm ID: a firewall change kept, over a connection opened after it,
# as the page does; 1 (and why on stderr) when it was not.
confirm() {
	local r
	sleep 1
	for _ in $(seq 20); do
		r=$(api -X POST "$base/api/v1/firewall/confirm" -d "{\"id\":\"$1\"}")
		printf '%s' "$r" | grep_q '^{}' && return 0
		printf '%s' "$r" | grep_q '"firewall.confirm_retry"' || { printf 'confirm: %s\n' "$r" >&2; return 1; }
		sleep 1.5
	done
	printf 'confirm: still asked to retry after 20 tries: %s\n' "$r" >&2
	return 1
}
# sign_in: a new session of the administrator, re-authenticated.
sign_in() {
	rm -f "$jar" "$jar.key" "$elevated"
	req -X POST "$base/api/v1/auth/login" -d "{\"username\":\"admin\",\"password\":\"$pw\"}" | keep_key | grep_q '"username":"admin"' ||
		fail "the administrator's sign-in"
	elevate
}

setup_panel() {
	local token
	echo "== ${PRETTY_NAME} (VM, intrusion prevention; $family family, SELinux enforcing: $selinux)"
	# Run again in a VM kept after a failure (HOLD_ON_FAIL): the panel and
	# its administrator are there already.
	if [ -s /etc/cairn/config.toml ] && command -v cairn >/dev/null; then
		panel_conf
		for _ in $(seq 120); do curl -sk -o /dev/null "$base/api/v1/meta" && break; sleep 1; done
		sign_in
		step "panel installed before, administrator signed in again"
		return 0
	fi
	curl -fsSL "$R/latest/download/install.sh" -o /root/install.sh
	sh /root/install.sh --mirror "$R" --lang en --yes >/root/install.log 2>&1 || { tail -30 /root/install.log >&2; fail "install.sh"; }
	panel_conf
	for _ in $(seq 120); do curl -sk -o /dev/null "$base/api/v1/meta" && break; sleep 1; done
	token=$(grep -o 'token=[A-Za-z0-9_-]*' /root/install.log | head -1 | cut -d= -f2)
	req -X POST "$base/api/v1/setup" -d "{\"token\":\"$token\",\"username\":\"admin\",\"password\":\"$pw\",\"locale\":\"en\"}" | keep_key |
		grep_q '"username":"admin"' || fail "setup"
	elevate
	step "panel installed, administrator signed in"
}

# --- The guard's table.
# elems SET: the elements of a set of the guard's table, "address
# seconds-left" a line (0: no timeout); nothing when there is no table.
elems() {
	nft -j list set inet cairn_guard "$1" 2>/dev/null | python3 -c '
import json, sys
try:
    d = json.load(sys.stdin)
except ValueError:
    sys.exit(0)
for o in d.get("nftables", []):
    for e in (o.get("set") or {}).get("elem", []):
        left = 0
        if isinstance(e, dict) and "elem" in e:
            left = e["elem"].get("expires", 0)
            e = e["elem"]["val"]
        if isinstance(e, dict) and "prefix" in e:
            e = "%s/%s" % (e["prefix"]["addr"], e["prefix"]["len"])
        if isinstance(e, str):
            print(e, left)' || true
}
# left SET ADDRESS: the seconds ADDRESS (an IPv6 /64 as its network
# address) has left in SET; nothing when it is not in it.
left() {
	elems "$1" | python3 -c '
import ipaddress, sys
want = ipaddress.ip_network(sys.argv[1], strict=False)
for line in sys.stdin:
    e, s = line.split()
    if ipaddress.ip_network(e, strict=False) == want:
        print(s)
        break' "$2"
}
in_set() { [ -n "$(left "$1" "$2")" ]; }
# wait_in SET ADDRESS SECONDS, wait_out SET ADDRESS SECONDS: until the
# address is in the set, or no longer in it.
wait_in() {
	for _ in $(seq "$3"); do in_set "$1" "$2" && return 0; sleep 1; done
	return 1
}
wait_out() {
	for _ in $(seq "$3"); do in_set "$1" "$2" || return 0; sleep 1; done
	return 1
}
table() { nft list table inet cairn_guard >/dev/null 2>&1; }
# table_with SET ADDRESS SECONDS: until the table is loaded with the
# address in the set.
table_with() {
	for _ in $(seq "$3"); do table && in_set "$1" "$2" && return 0; sleep 1; done
	return 1
}
# chain_ports SET: the ports the chain's rule for SET drops (or lets
# through) on, space-separated, sorted.
chain_ports() {
	nft -j list chain inet cairn_guard prerouting 2>/dev/null | python3 -c '
import json, sys
want = "@" + sys.argv[1]
for o in json.load(sys.stdin).get("nftables", []):
    r = o.get("rule")
    if not r:
        continue
    ports, hit = None, False
    for e in r.get("expr", []):
        m = e.get("match")
        if not m:
            continue
        left, right = m.get("left"), m.get("right")
        if isinstance(left, dict) and (left.get("payload") or {}).get("field") == "dport":
            ports = right["set"] if isinstance(right, dict) and "set" in right else [right]
        if right == want:
            hit = True
    if hit and ports is not None:
        print(" ".join(str(p) for p in sorted(ports)))
        break' "$1"
}

# --- The other hosts: network namespaces cg3-X, joined to this host by a
# veth pair (cg3X here, cg3Xn there).
declare -A IDX=([a]=1 [b]=2 [c]=3 [d]=4 [q]=5 [e]=6 [f]=7 [g]=8 [h]=9 [i]=10 [j]=11 [k]=12 [r]=13 [v]=14)
run=0 net4="" net6=""
nets() {
	run=$(cat "$work/run" 2>/dev/null || echo 1)
	net4="198.18.$run"
	net6="fd6a:7e5f:$(printf '%x' "$run")"
}
addr() { echo "$net4.$((4 * IDX[$1] + 2))"; }    # the namespace's address
host_of() { echo "$net4.$((4 * IDX[$1] + 1))"; } # this host's, on the namespace's link
ns_down() {
	ip netns del "cg3-$1" 2>/dev/null || true
	ip link del "cg3$1" 2>/dev/null || true
}
ns_up() {
	local n=cg3-$1
	ns_down "$1"
	ip netns add "$n"
	ip link add "cg3$1" type veth peer name "cg3$1n"
	ip link set "cg3$1n" netns "$n"
	ip addr add "$(host_of "$1")/30" dev "cg3$1"
	ip link set "cg3$1" up
	ip netns exec "$n" ip addr add "$(addr "$1")/30" dev "cg3$1n"
	ip netns exec "$n" ip link set "cg3$1n" up
	ip netns exec "$n" ip link set lo up
}
# ns_down_all: every namespace and link of this script, of any run.
ns_down_all() {
	local n
	for n in $(ip netns list 2>/dev/null | awk '{print $1}' | grep '^cg3-' || true); do ip netns del "$n" 2>/dev/null || true; done
	for n in $(ip -o link show 2>/dev/null | awk -F': ' '{print $2}' | cut -d@ -f1 | grep '^cg3' || true); do ip link del "$n" 2>/dev/null || true; done
}
# reach X SRC DST PORT: what namespace X gets on DST:PORT from SRC:
# "SSH-" (sshd's banner, on the SSH port), "open" (any other port that
# takes the connection), "refused", "blocked" (no answer in 5 s), or the
# error's name.
reach() {
	ip netns exec "cg3-$1" python3 - "$2" "$3" "$4" "$sshport" <<'EOF'
import socket, sys
src, dst, port, ssh = sys.argv[1], sys.argv[2], int(sys.argv[3]), int(sys.argv[4])
s = socket.socket(socket.AF_INET6 if ":" in dst else socket.AF_INET)
s.settimeout(5)
try:
    s.bind((src, 0))
    s.connect((dst, port))
except socket.timeout:
    print("blocked")
except ConnectionRefusedError:
    print("refused")
except OSError as e:
    print(type(e).__name__)
else:
    if port != ssh:
        print("open")
    else:
        # sshd under emulation takes its time to start a session.
        s.settimeout(30)
        try:
            print(s.recv(4).decode(errors="replace") or "closed")
        except OSError:
            print("silent")
EOF
}
# sees X PORT: what namespace X gets on PORT of this host's address on its
# link.
sees() { reach "$1" "$(addr "$1")" "$(host_of "$1")" "$2"; }
# expect X PORT WANT WHAT: namespace X gets WANT on PORT ("reachable":
# anything but "blocked").
expect() {
	local got
	got=$(sees "$1" "$2")
	case "$3" in
		reachable) [ "$got" != blocked ] || fail "$4: port $2 is blocked for $(addr "$1")" ;;
		*) [ "$got" = "$3" ] || fail "$4: port $2 from $(addr "$1"): $got, want $3" ;;
	esac
}
# ns_curl X CURL-ARGS...: curl from namespace X, from its address.
ns_curl() {
	local x=$1
	shift
	ip netns exec "cg3-$x" curl -sk -m 30 --interface "$(addr "$x")" "$@"
}
# ns_enter X JAR: JAR made anew with the entry path's cookie, from X.
ns_enter() {
	rm -f "$2" "$2.key"
	[ -z "$entry" ] || ns_curl "$1" -c "$2" -o /dev/null "https://$(host_of "$1"):$port/$entry" || true
}
# ns_login X JAR USER PASSWORD: a sign-in from X; prints the HTTP status,
# the answer is in JAR.out.
ns_login() {
	ns_curl "$1" -b "$2" -c "$2" -H 'X-Cairn-Request: 1' -H 'Content-Type: application/json' -o "$2.out" -w '%{http_code}' \
		-X POST --data-binary "{\"username\":\"$3\",\"password\":\"$4\"}" "https://$(host_of "$1"):$port/api/v1/auth/login" || true
}
# ns_api X JAR PATH CURL-ARGS...: the API from X with the session in JAR.
ns_api() {
	local x=$1 j=$2 p=$3
	shift 3
	ns_curl "$x" -b "$j" -c "$j" -H "X-Cairn-Session: $(skey "$j")" -H 'X-Cairn-Request: 1' -H 'Content-Type: application/json' \
		"$@" "https://$(host_of "$x"):$port$p"
}

# --- SSH sign-ins from the namespaces. puser has a password and fails
# with wrong ones; kuser signs in with a key.
puser=guardvm ppw=Vm-Guard-Pass-1 kuser=guardkey
askpass=$work/askpass
sshport=22
# ssh_pw X SRC DST USER PASSWORD TRIES: password sign-ins of USER at DST
# from namespace X, TRIES times in one connection (sshd allows six); ssh's
# status.
ssh_pw() {
	GUARD_VM_PW=$5 SSH_ASKPASS=$askpass SSH_ASKPASS_REQUIRE=force DISPLAY=none \
		timeout -k 5 120 ip netns exec "cg3-$1" ssh -n -F /dev/null -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
		-o LogLevel=ERROR -o ConnectTimeout=20 -o ServerAliveInterval=5 -o ServerAliveCountMax=4 -o BindAddress="$2" \
		-o PreferredAuthentications=password -o PubkeyAuthentication=no -o NumberOfPasswordPrompts="$6" \
		-p "$sshport" "$4@$3" true </dev/null
}
# fails X N [USER]: N wrong passwords from namespace X, five at most a
# connection.
fails() {
	local n=$2 k
	while [ "$n" -gt 0 ]; do
		k=$((n > 5 ? 5 : n))
		ssh_pw "$1" "$(addr "$1")" "$(host_of "$1")" "${3:-$puser}" wrong-password "$k" 2>/dev/null || true
		n=$((n - k))
	done
}
# unlock_puser: pam_faillock, where it is on (EL), locks puser after a few
# failures; the correct sign-ins need it unlocked.
unlock_puser() {
	if command -v faillock >/dev/null; then faillock --user "$puser" --reset 2>/dev/null || true; fi
}
# sshd_lines SINCE: sshd's messages since then.
sshd_lines() {
	journalctl --since "@$1" --no-pager -o cat SYSLOG_IDENTIFIER=sshd SYSLOG_IDENTIFIER=sshd-session SYSLOG_IDENTIFIER=sshd-auth 2>/dev/null || true
}
# counted ADDRESS SINCE: sshd's lines since then that count against the
# address (the guard's rules: a failed password or keyboard-interactive
# that is not an unknown user's, an unknown user, a user not allowed;
# "maximum authentication attempts exceeded" does not count).
counted() {
	sshd_lines "$2" | python3 -c '
import re, sys
a = re.escape(sys.argv[1])
pats = [r"^Failed (password|keyboard-interactive(/pam)?) for (?!invalid user ).* from " + a + r" port \d+",
        r"^Invalid user .* from " + a + r" port \d+",
        r"^User .* from " + a + r" not allowed because "]
print(sum(1 for l in sys.stdin if any(re.search(p, l) for p in pats)))' "$1"
}
# wait_counted ADDRESS SINCE N: until sshd logged N such lines.
wait_counted() {
	for _ in $(seq 60); do [ "$(counted "$1" "$2")" -ge "$3" ] && return 0; sleep 1; done
	fail "sshd logged $(counted "$1" "$2") failures from $1, want $3: $(sshd_lines "$2" | grep -F "$1" | tail -10)"
}
# panel_lines ADDRESS SINCE: the panel's failed sign-in lines for ADDRESS.
panel_lines() {
	journalctl -u cairn-web --since "@$2" --no-pager -o cat 2>/dev/null | grep -cF "msg=\"sign-in failed\" remote=$1 reason=" || true
}
wait_panel_lines() {
	for _ in $(seq 30); do [ "$(panel_lines "$1" "$2")" -ge "$3" ] && return 0; sleep 1; done
	fail "the panel logged $(panel_lines "$1" "$2") failed sign-ins from $1, want $3"
}
# The grace after the lines that should not ban are in the journal, before
# no ban is taken for an answer: the guard follows the journal as it is
# written, well within it.
grace=6

# --- What the run changes, kept in files so that a failure, a part after
# the reboot or "cleanup" can put it back.
# put_settings FILE: the guard's settings (enabled, ssh, panel) from FILE.
put_settings() {
	local r
	r=$(api -X PUT "$base/api/v1/guard/settings" -d "$(cat "$1")")
	printf '%s' "$r" | json 'd["enabled"]' >/dev/null 2>&1 || { printf 'the guard settings: %s\n' "$r" >&2; return 1; }
}
# settings_with EXPR: the guard's settings now, with EXPR applied to s.
settings_with() {
	gstat "(lambda s: ($1, json.dumps(s))[1])({'enabled': d['enabled'], 'ssh': d['ssh'], 'panel': d['panel']})"
}
# sshd_reload: sshd reads its configuration again.
sshd_reload() {
	local svc
	svc=$(api "$base/api/v1/ssh" | json 'd["service"]' 2>/dev/null || true)
	systemctl reload "${svc:-ssh}.service" 2>/dev/null || systemctl reload ssh.service 2>/dev/null || systemctl reload sshd.service
}
hook_port=8099
cleanup_all() { # [keep]: "keep" leaves the bans (the part after the reboot checks them)
	set +e
	local keep=${1:-} id body
	if [ -e "$work/basic-on" ]; then cairn basic-auth off -lang en >/dev/null 2>&1 && rm -f "$work/basic-on"; fi
	if [ -e "$work/firewall-off" ]; then
		id=$(start_job POST /api/v1/firewall/enable)
		if [ -n "$id" ] && [ "$(wait_job "$id")" = "succeeded " ]; then
			id=$(api "$base/api/v1/jobs/$id" | json 'd["job"]["params"]["pending"]' 2>/dev/null)
			[ -n "$id" ] && confirm "$id" && rm -f "$work/firewall-off"
		fi
	fi
	if [ -e "$work/guard-off" ] || [ "$(gstat 'd["enabled"]' 2>/dev/null)" = False ]; then
		body=$(settings_with "s.update(enabled=True)")
		[ -n "$body" ] && printf '%s' "$body" >"$work/on.json" && put_settings "$work/on.json" && rm -f "$work/guard-off"
	fi
	if [ -s "$work/settings.json" ]; then put_settings "$work/settings.json" && rm -f "$work/settings.json"; fi
	# The test's entries on the list never banned.
	for a in $(gstat '" ".join(e["address"] for e in d["own"] if e.get("note") == "guard.sh")' 2>/dev/null); do
		api -X DELETE "$base/api/v1/guard/allow?address=$a" >/dev/null
	done
	[ "$keep" = keep ] || cairn guard unban --all -lang en >/dev/null 2>&1
	rm -f /etc/ssh/sshd_config.d/01-cairn-vm-guard.conf
	if [ -s "$work/ssh.json" ]; then
		id=$(start_job PUT /api/v1/ssh/settings "$(cat "$work/ssh.json")")
		[ -n "$id" ] && [ "$(wait_job "$id")" = "succeeded " ] && rm -f "$work/ssh.json"
	fi
	sshd_reload >/dev/null 2>&1
	pkill -u "$puser" 2>/dev/null
	pkill -u "$kuser" 2>/dev/null
	userdel -r "$puser" >/dev/null 2>&1
	userdel -r "$kuser" >/dev/null 2>&1
	if [ -s "$work/channel" ]; then api -X DELETE "$base/api/v1/notify/channels/$(cat "$work/channel")" >/dev/null && rm -f "$work/channel"; fi
	[ ! -s "$work/hook.pid" ] || kill "$(cat "$work/hook.pid")" 2>/dev/null
	rm -f "$work/hook.pid"
	ns_down_all
	rm -rf "$work/keys" "$work"/jar-*
	set -e
}

# A command that fails where nothing checks it ends the script (set -e)
# without a FAIL line: remember which one, and say so on the way out.
set -E
stopped_at=""
trap 'stopped_at="line $LINENO: $BASH_COMMAND"' ERR
on_exit() {
	local st=$?
	trap - ERR
	[ "$st" != 0 ] || return 0
	[ -z "$stopped_at" ] || printf 'FAIL: stopped (exit %s) at %s\n' "$st" "$stopped_at" >&2
	if [ -n "${HOLD_ON_FAIL:-}" ]; then
		printf -- '--- HOLD_ON_FAIL: left as it failed (namespaces: %s); put back with: sudo bash /tmp/guard.sh cleanup\n' \
			"$(ip netns list 2>/dev/null | awk '{print $1}' | grep '^cg3-' | tr '\n' ' ')" >&2
		exit "$st"
	fi
	echo "--- putting back what the test changed" >&2
	cleanup_all >&2 2>&1
	exit "$st"
}
trap on_exit EXIT

# prepare: what every run needs before its sections: the addresses of this
# run, the users, password sign-in and sshd's penalties, a receiver for
# the notifications, the guard's settings as a run starts them.
prepare() {
	local n v r ssh
	n=$(cat "$work/run" 2>/dev/null || echo 0)
	echo $(((n % 255) + 1)) >"$work/run"
	nets
	date +%s >"$work/t0"
	ns_down_all

	# The guard's settings: a run starts with the defaults; what it found
	# goes back at the end (a run that failed before that left them in
	# settings.json: put back first).
	[ ! -s "$work/settings.json" ] || put_settings "$work/settings.json" || fail "the guard's settings of an earlier run"
	settings_with "s" >"$work/settings.json"
	[ "$(gstat 'd["configured"], d["enabled"]')" = "True True" ] || fail "intrusion prevention is not on: $(gstat 'd')"
	for s in ssh panel; do
		[ "$(gstat "tuple(d['$s'][k] for k in ('enabled', 'max_failures', 'window_seconds', 'ban_seconds', 'scope'))")" = "True 5 600 3600 ports" ] ||
			fail "the guard's $s source is not at its defaults (5 in 10 minutes, an hour, its ports): $(gstat "d['$s']")"
	done
	sshport=$(gstat 'd["sshPorts"][0]') || fail "no SSH port: $(gstat 'd')"
	gstat "$port in d['panelPorts']" | grep_q True || fail "the panel's port $port is not among the guard's: $(gstat 'd["panelPorts"]')"

	# The test's users: one with a password, one with a key.
	for u in "$puser" "$kuser"; do
		pkill -u "$u" 2>/dev/null || true
		userdel -r "$u" >/dev/null 2>&1 || true
		useradd -m -s /bin/bash "$u" || fail "useradd $u"
	done
	echo "$puser:$ppw" | chpasswd || fail "chpasswd"
	unlock_puser
	cat >"$askpass" <<'EOF'
#!/bin/sh
printf '%s\n' "$GUARD_VM_PW"
EOF
	chmod 700 "$askpass"

	# Password sign-in through the panel's SSH settings (what it was goes
	# back at the end).
	ssh=$(api "$base/api/v1/ssh")
	if [ "$(printf '%s' "$ssh" | json 'd["passwordAuthentication"]')" != True ]; then
		r=$(printf '%s' "$ssh" | json 'd["permitRootLogin"]')
		[ "$r" != without-password ] || r=prohibit-password
		printf '{"passwordAuthentication":false,"permitRootLogin":"%s"}' "$r" >"$work/ssh.json"
		follow PUT /api/v1/ssh/settings "{\"passwordAuthentication\":true,\"permitRootLogin\":\"$r\"}"
	fi
	# sshd's own penalties (OpenSSH 9.8 and later) spare the test's ranges.
	# (sshd -V prints the version, or before 9.x the usage after it.)
	v=$({ sshd -V 2>&1 || true; } | grep -o 'OpenSSH_[0-9]*\.[0-9]*' | head -1 | cut -d_ -f2 || true)
	[ -n "$v" ] || fail "sshd's version: $(sshd -V 2>&1 | head -2)"
	if [ "${v%%.*}" -gt 9 ] || { [ "${v%%.*}" = 9 ] && [ "${v#*.}" -ge 8 ]; }; then
		printf '# test/vm/guard.sh: the test hosts are not penalised by sshd itself\nPerSourcePenaltyExemptList 198.18.0.0/15,fd6a:7e5f::/32\n' \
			>/etc/ssh/sshd_config.d/01-cairn-vm-guard.conf
		sshd -t 2>&1 || fail "sshd does not take PerSourcePenaltyExemptList (OpenSSH $v)"
		pen="; sshd's penalties (OpenSSH $v) spare 198.18.0.0/15 and fd6a:7e5f::/32"
	fi
	sshd_reload || fail "reloading sshd"
	sshd -T 2>/dev/null | grep_q '^passwordauthentication yes$' || fail "password sign-in is not on: $(sshd -T 2>/dev/null | grep -i '^password')"
	# Five tries a connection, six in section allow: sshd's default.
	[ "$(sshd -T 2>/dev/null | sed -n 's/^maxauthtries //p')" -ge 6 ] || fail "sshd allows fewer than 6 tries a connection: $(sshd -T 2>/dev/null | grep -i '^maxauthtries')"

	# The notifications: a webhook to a receiver on this host that writes
	# down every message.
	cat >"$work/hook.py" <<'EOF'
import http.server
import sys


class Hook(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
        with open(sys.argv[2], "ab") as f:
            f.write(body.replace(b"\n", b" ") + b"\n")
        self.send_response(204)
        self.end_headers()

    def log_message(self, *args):
        pass


http.server.HTTPServer(("127.0.0.1", int(sys.argv[1])), Hook).serve_forever()
EOF
	nohup python3 "$work/hook.py" "$hook_port" "$work/hook.log" >/dev/null 2>&1 &
	echo $! >"$work/hook.pid"
	for _ in $(seq 30); do curl -s -o /dev/null --data-binary '{}' "http://127.0.0.1:$hook_port/" && break; sleep 0.5; done
	: >"$work/hook.log"
	r=$(api -X POST "$base/api/v1/notify/channels" -d "{\"type\":\"webhook\",\"name\":\"vm receiver (guard $run)\",\"locale\":\"en\",\"enabled\":true,\"events\":[\"security.\"],\"minLevel\":\"info\",\"config\":{\"url\":\"http://127.0.0.1:$hook_port/\"}}")
	printf '%s' "$r" | json 'd["channel"]["id"]' >"$work/channel" || fail "notification channel: $r"
	step "run $run: other hosts in $net4.0/24 and $net6::/48; users $puser (password) and $kuser (key); password sign-in on${pen:-}; SSH port $sshport, panel port $port"
}
pen=""
# notified EVENT SECONDS TEXT: a message for the event with the text
# reached the receiver.
notified() {
	for _ in $(seq "$2"); do
		grep -F "\"event\":\"$1\"" "$work/hook.log" 2>/dev/null | grep_q -F -- "$3" && return 0
		sleep 1
	done
	return 1
}
# banned_a: namespace A banned on SSH, as the ssh section leaves it (for a
# section run without it).
banned_a() {
	[ -e /run/netns/cg3-a ] || ns_up a
	in_set ssh4 "$(addr a)" && return 0
	fails a 5
	wait_in ssh4 "$(addr a)" 30 || fail "A is not banned after 5 failures"
}
# no_denials WHAT: on EL, SELinux denied the guard nothing.
no_denials() {
	[ "$selinux" = yes ] || return 0
	local d
	d=$(denials)
	[ -z "$d" ] || fail "SELinux denials ($1): $d"
	step "no SELinux denials for cairn-helper, nft or journalctl ($1)"
}
# guard_errors JOURNALCTL-ARGS...: the errors in cairn-guard.service's
# journal: systemd's about the unit, and the daemon's own (slog's text on
# stderr, which journald takes in at the default priority).
guard_errors() {
	{
		journalctl -u cairn-guard.service "$@" -p err -o cat -q --no-pager 2>/dev/null
		journalctl -u cairn-guard.service "$@" -o cat -q --no-pager 2>/dev/null | grep -F 'level=ERROR'
	} || true
}
# no_errors: none during the run.
no_errors() {
	local e
	e=$(guard_errors --since "@$(cat "$work/t0")")
	[ -z "$e" ] || fail "cairn-guard.service logged errors: $e"
}

# --- install ---------------------------------------------------------------
section_install() {
	local g inv mainpid
	# Polled: something may have flushed the ruleset just before (the
	# install's firewall, a distribution's firewall service); the daemon
	# has its table back within its 10 s check.
	for _ in $(seq 40); do
		g=$(api "$base/api/v1/guard")
		[ "$(printf '%s' "$g" | show 'd["configured"], d["enabled"], d["systemd"], d["active"], d["running"], d["daemon"]["table"]')" = "True True True True True True" ] && break
		sleep 1
	done
	[ "$(printf '%s' "$g" | show 'd["configured"], d["enabled"], d["systemd"], d["active"], d["running"], d["daemon"]["table"]')" = "True True True True True True" ] ||
		fail "intrusion prevention after the install: $g"
	[ "$(systemctl is-enabled cairn-guard.service)" = enabled ] || fail "cairn-guard.service is $(systemctl is-enabled cairn-guard.service)"
	systemctl is-active --quiet cairn-guard.service || fail "cairn-guard.service is not running"
	table || fail "no table inet cairn_guard"
	cairn guard -lang en >"$work/cli.txt" 2>&1 || fail "cairn guard: $(cat "$work/cli.txt")"
	[ "$(head -1 "$work/cli.txt")" = "Intrusion prevention is on and its service is running." ] || fail "cairn guard: $(cat "$work/cli.txt")"
	# This script runs through sudo in an SSH session from 10.0.2.2 (QEMU):
	# no SSH_CONNECTION, the helper found the client in the process tree.
	printf '%s' "$g" | show 'any(e["address"] in ("10.0.2.2", "10.0.2.2/32") and e["origin"] == "install" for e in d["own"])' | grep_q True ||
		fail "10.0.2.2 is not on the list never banned with origin install: $(printf '%s' "$g" | show 'd["own"]')"
	in_set allow4 10.0.2.2 || fail "10.0.2.2 is not in the table's allow4: $(elems allow4)"
	# The sandbox: the capability, and its children at work in it.
	[ "$(systemctl show cairn-guard.service -p CapabilityBoundingSet --value)" = cap_net_admin ] ||
		fail "CapabilityBoundingSet: $(systemctl show cairn-guard.service -p CapabilityBoundingSet --value)"
	[ "$(systemctl show cairn-guard.service -p NoNewPrivileges --value) $(systemctl show cairn-guard.service -p ProtectSystem --value)" = "yes strict" ] ||
		fail "NoNewPrivileges, ProtectSystem: $(systemctl show cairn-guard.service -p NoNewPrivileges -p ProtectSystem)"
	mainpid=$(systemctl show cairn-guard.service -p MainPID --value)
	for _ in $(seq 20); do pgrep -P "$mainpid" -x journalctl >/dev/null && break; sleep 1; done
	pgrep -P "$mainpid" -x journalctl >/dev/null || fail "the daemon ($mainpid) runs no journalctl: $(ps -o pid,ppid,args --ppid "$mainpid" 2>&1)"
	inv=$(systemctl show cairn-guard.service -p InvocationID --value)
	! journalctl _SYSTEMD_INVOCATION_ID="$inv" -o cat --no-pager 2>/dev/null | grep_q 'journalctl ended' ||
		fail "journalctl keeps ending in the sandbox: $(journalctl _SYSTEMD_INVOCATION_ID="$inv" -o cat --no-pager | grep 'journalctl ended' | tail -3)"
	[ -z "$(guard_errors _SYSTEMD_INVOCATION_ID="$inv")" ] || fail "the daemon logged errors: $(guard_errors _SYSTEMD_INVOCATION_ID="$inv" | tail -5)"
	step "after the install: cairn-guard.service enabled and running (CapabilityBoundingSet cap_net_admin, NoNewPrivileges, ProtectSystem strict; journalctl its child, nft loaded the table), cairn guard says on, 10.0.2.2 never banned (origin install), no errors"
}

# --- ssh ---------------------------------------------------------------------
section_ssh() {
	local t a b k got v1 v3 v2 h6 h6b key6
	ns_up a
	ns_up b
	a=$(addr a) b=$(addr b)
	t=$(date +%s)
	# Two unknown users (one each: the connection's "Failed password for
	# invalid user" does not count again), two wrong passwords: four.
	ssh_pw a "$a" "$(host_of a)" "nosuch-$run" wrong-password 1 2>/dev/null || true
	ssh_pw a "$a" "$(host_of a)" "nosuch2-$run" wrong-password 1 2>/dev/null || true
	unlock_puser
	ssh_pw a "$a" "$(host_of a)" "$puser" wrong-password 2 2>/dev/null || true
	wait_counted "$a" "$t" 4
	sleep "$grace"
	! in_set ssh4 "$a" || fail "A banned after 4 failures (the threshold is 5)"
	# A correct sign-in clears nothing.
	unlock_puser
	ssh_pw a "$a" "$(host_of a)" "$puser" "$ppw" 1 || fail "the correct password from A"
	sshd_lines "$t" | grep_q -E "^Accepted password for $puser from $a port" || fail "no Accepted password line for A"
	fails a 1
	wait_in ssh4 "$a" 30 || fail "A not banned after 5 failures with a sign-in among them: $(sshd_lines "$t" | grep -F "$a" | tail -8)"
	expect a "$sshport" blocked "A banned"
	expect a "$port" open "A banned on SSH only"
	expect b "$sshport" SSH- "B next to A"
	expect b "$port" open "B next to A"
	got=$(gstat '(lambda b: b and (b["set"], b["source"], b["reason"], b["user"], b["offence"], b["end"] - b["start"]))(ban(a[0]))' "$a/32")
	[ "$got" = "ssh ssh password $puser 1 3600" ] || fail "A's ban in the status: $got"
	cairn guard -lang en | grep_q -F "  $a: blocked on the SSH ports ($sshport); failed SSH sign-ins;" || fail "A in cairn guard: $(cairn guard -lang en)"
	journalctl -u cairn-guard --since "@$t" -o cat --no-pager | grep -F "$a" | grep_q banned || fail "the guard did not log A's ban"
	notified security.ban 100 "\"address\":\"$a\"" || fail "no security.ban notification for A: $(tail -5 "$work/hook.log")"
	api "$base/api/v1/audit?limit=200" >"$work/audit.json"
	show 'len(d["entries"]) > 0' <"$work/audit.json" | grep_q True || fail "the audit log: $(head -c 300 "$work/audit.json")"
	! grep_q -E "[^0-9.]${a//./\\.}[^0-9]" "$work/audit.json" || fail "the audit log names A: automatic bans are not audited"
	step "SSH from A ($a): 2 unknown users and 2 wrong passwords, no ban; a correct sign-in, 1 more failure: banned on port $sshport only (ssh4, 3600 s, reason password, user $puser), the panel's port open to it; B ($b) reaches both; in cairn guard, notified, not audited"

	# IPv6: banned by /64.
	if [ "$(cat /proc/sys/net/ipv6/conf/all/disable_ipv6 2>/dev/null || echo 1)" != 0 ] || ! ss -Hltn "sport = :$sshport" | grep_q -E '(\[::\]|\*):'; then
		step "SSH over IPv6: skipped, IPv6 is off or sshd does not listen on it here"
		return 0
	fi
	ns_up v
	v1="$net6:1::2" v3="$net6:1::3" v2="$net6:2::2" h6="$net6:1::1" h6b="$net6:2::1"
	ip addr add "$h6/64" dev cg3v nodad
	ip addr add "$h6b/64" dev cg3v nodad
	for k in "$v1" "$v3" "$v2"; do ip netns exec cg3-v ip addr add "$k/64" dev cg3vn nodad; done
	for _ in $(seq 10); do [ "$(reach v "$v1" "$h6" "$sshport")" = SSH- ] && break; sleep 1; done
	[ "$(reach v "$v1" "$h6" "$sshport")" = SSH- ] || fail "SSH over IPv6 from $v1: $(reach v "$v1" "$h6" "$sshport")"
	t=$(date +%s)
	unlock_puser
	ssh_pw v "$v1" "$h6" "$puser" wrong-password 5 2>/dev/null || true
	key6="$net6:1::"
	wait_in ssh6 "$key6" 30 || fail "$v1 not banned after 5 failures: $(sshd_lines "$t" | grep -F "$v1" | tail -6); ssh6: $(elems ssh6)"
	[ "$(reach v "$v1" "$h6" "$sshport")" = blocked ] || fail "$v1 reaches SSH while banned"
	[ "$(reach v "$v3" "$h6" "$sshport")" = blocked ] || fail "$v3, in the same /64, reaches SSH"
	[ "$(reach v "$v2" "$h6b" "$sshport")" = SSH- ] || fail "$v2, in another /64, does not reach SSH"
	got=$(gstat '(lambda b: b and (b["set"], b["source"], b["reason"]))(ban(a[0]))' "$key6/64")
	[ "$got" = "ssh ssh password" ] || fail "the IPv6 ban in the status: $got"
	step "SSH over IPv6 from $v1: banned as $key6/64 (ssh6): $v3 blocked too, $v2 in another /64 not"
}

# --- keys --------------------------------------------------------------------
section_keys() {
	local c t i ks=() many=() n acc seen s
	# The guard is at work: A is banned (section ssh, or now).
	banned_a
	ns_up c
	c=$(addr c)
	rm -rf "$work/keys"
	mkdir -p "$work/keys"
	for i in 1 2 3 4 5 6 7 right; do ssh-keygen -q -t ed25519 -N '' -C "guard-vm-$i" -f "$work/keys/$i" || fail "ssh-keygen"; done
	install -d -m 700 -o "$kuser" -g "$kuser" "/home/$kuser/.ssh"
	install -m 600 -o "$kuser" -g "$kuser" "$work/keys/right.pub" "/home/$kuser/.ssh/authorized_keys"
	if command -v restorecon >/dev/null; then restorecon -R "/home/$kuser/.ssh"; fi
	for i in 1 2 3 4 5; do ks+=(-i "$work/keys/$i"); done
	for i in 1 2 3 4 5 6 7; do many+=(-i "$work/keys/$i"); done
	# keys ARGS...: kuser's sign-in from C offering the keys in this order.
	keys() {
		env -u SSH_AUTH_SOCK timeout -k 5 120 ip netns exec cg3-c ssh -n -F /dev/null -o IdentitiesOnly=yes -o BatchMode=yes \
			-o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=20 \
			-o PreferredAuthentications=publickey -o BindAddress="$c" "$@" -p "$sshport" "$kuser@$(host_of c)" true </dev/null
	}
	t=$(date +%s)
	# Five wrong keys and the right one (sshd allows six attempts): a
	# sign-in each time.
	keys "${ks[@]}" -i "$work/keys/right" || fail "five wrong keys, then the right one: no sign-in"
	keys "${ks[@]}" -i "$work/keys/right" || fail "five wrong keys, then the right one, again: no sign-in"
	for _ in $(seq 30); do
		acc=$(sshd_lines "$t" | grep -cE "^Accepted publickey for $kuser from $c port" || true)
		[ "$acc" -ge 2 ] && break
		sleep 1
	done
	[ "$acc" -ge 2 ] || fail "sshd logged $acc key sign-ins from C, want 2"
	# Wrong keys alone, more connections than it takes to be banned (5 in
	# 10 minutes): five keys, and seven, more than MaxAuthTries (6), which
	# may end the connection with "maximum authentication attempts
	# exceeded", a line the guard does not count. Which lines sshd writes
	# for rejected keys is sshd's business (at its default level none, the
	# runs showed): only that it saw C is checked.
	for _ in 1 2 3; do ! keys "${ks[@]}" 2>/dev/null || fail "five wrong keys signed in"; done
	for _ in 1 2 3; do ! keys "${many[@]}" 2>/dev/null || fail "seven wrong keys signed in"; done
	# Connections: the ports sshd named with C's address, whatever the line.
	seen=$(sshd_lines "$t" | grep -oE "${c//./\\.} port [0-9]+" | sort -u | wc -l)
	[ "$seen" -ge 8 ] || fail "sshd named $seen connections from C, want 8: $(sshd_lines "$t" | grep -F "$c" | tail -10)"
	n=$(sshd_lines "$t" | grep -cE "maximum authentication attempts exceeded for .* from $c port" || true)
	[ "$(counted "$c" "$t")" = 0 ] || fail "lines that count from C: $(sshd_lines "$t" | grep -F "$c")"
	sleep "$grace"
	for s in ssh4 panel4 all4; do ! in_set "$s" "$c" || fail "C is in $s after its keys: $(gstat 'ban(a[0])' "$c/32")"; done
	[ "$(gstat 'bool(ban(a[0]))' "$c/32")" = False ] || fail "the guard reports a ban of C: $(gstat 'ban(a[0])' "$c/32")"
	in_set ssh4 "$(addr a)" || fail "A's ban is gone: the guard is not at work"
	expect c "$sshport" SSH- "C after its keys"
	step "keys from C ($c): two sign-ins after five wrong keys, six connections with five or seven wrong keys alone ($n maximum-attempts lines, not counted; sshd saw $seen connections): in no set, no ban; A still banned"
}

# --- panel -------------------------------------------------------------------
section_panel() {
	local d q t k codes="" got r djar=$work/jar-d qjar=$work/jar-q
	ns_up d
	d=$(addr d)
	ns_enter d "$djar"
	t=$(date +%s)
	for k in 1 2 3 4 5; do codes="$codes $(ns_login d "$djar" g3-d wrong-password)"; done
	wait_in panel4 "$d" 30 || fail "D not banned after 5 failed panel sign-ins (answers:$codes; lines: $(panel_lines "$d" "$t"))"
	[ "$(panel_lines "$d" "$t")" = 5 ] || fail "the panel logged $(panel_lines "$d" "$t") failed sign-ins from D, want 5"
	expect d "$port" blocked "D banned"
	expect d "$sshport" SSH- "D banned from the panel only"
	got=$(gstat '(lambda b: b and (b["set"], b["source"], b["user"], b["offence"], b["end"] - b["start"]))(ban(a[0]))' "$d/32")
	[ "$got" = "panel panel g3-d 1 3600" ] || fail "D's ban in the status: $got"
	r=$(gstat '(lambda b: b and b["reason"])(ban(a[0]))' "$d/32")
	case "$r" in credentials | locked) ;; *) fail "D's ban's reason: $r" ;; esac
	step "panel from D ($d): 5 failed sign-ins through the entry (answers$codes): banned from port $port (panel4, reason $r), SSH open to it"

	# Basic Auth in front of the sign-in page: its failures count the same.
	r=$(api -o "$work/basic.out" -w '%{http_code}' -X PUT "$base/api/v1/settings/basic-auth" -d '{"username":"vm-gate","password":"vm-basic-password-1"}')
	[ "$r" = 200 ] || fail "turning Basic Auth on: $r $(cat "$work/basic.out")"
	touch "$work/basic-on"
	ns_up q
	q=$(addr q)
	ns_enter q "$qjar"
	t=$(date +%s)
	codes=""
	for k in 1 2 3 4 5; do codes="$codes $(ns_curl q -b "$qjar" -u vm-gate:wrong-password -o /dev/null -w '%{http_code}' "https://$(host_of q):$port/" || true)"; done
	wait_in panel4 "$q" 30 || fail "Q not banned after 5 wrong Basic Auth passwords (answers:$codes; lines: $(panel_lines "$q" "$t"))"
	r=$(gstat '(lambda b: b and (b["set"], b["source"], b["reason"]))(ban(a[0]))' "$q/32")
	case "$r" in "panel panel basic" | "panel panel locked") ;; *) fail "Q's ban in the status: $r" ;; esac
	expect q "$port" blocked "Q banned"
	cairn basic-auth off -lang en >/dev/null || fail "cairn basic-auth off"
	rm -f "$work/basic-on"
	for _ in $(seq 30); do
		rm -f "$work/jar-basic"
		enter "$work/jar-basic"
		[ "$(curl -sk -b "$work/jar-basic" -o /dev/null -w '%{http_code}' "$base/login" || true)" = 200 ] && break
		sleep 1
	done
	[ "$(curl -sk -b "$work/jar-basic" -o /dev/null -w '%{http_code}' "$base/login" || true)" = 200 ] || fail "Basic Auth still asked for after cairn basic-auth off"
	[ "$(req -o /dev/null -w '%{http_code}' "$base/api/v1/auth/me")" = 200 ] || fail "the session after Basic Auth"
	step "Basic Auth from Q ($q): 5 wrong passwords (answers$codes): banned from the panel's port (reason ${r##* }); Basic Auth off again"
}

# --- expiry ------------------------------------------------------------------
section_expiry() {
	local a e t te w got before after t1 t2 backend
	banned_a
	a=$(addr a)
	printf '%s' "$(settings_with "s['ssh'].update(ban_seconds=60)")" >"$work/short.json"
	put_settings "$work/short.json" || fail "the SSH source's ban time to 60 s"
	[ "$(gstat 'd["ssh"]["ban_seconds"]')" = 60 ] || fail "the SSH ban time: $(gstat 'd["ssh"]')"
	ns_up e
	e=$(addr e)
	unlock_puser
	fails e 5
	wait_in ssh4 "$e" 30 || fail "E not banned"
	te=$(date +%s)
	got=$(gstat '(lambda b: b and (b["offence"], b["end"] - b["start"]))(ban(a[0]))' "$e/32")
	[ "$got" = "1 60" ] || fail "E's first ban: $got"
	expect e "$sshport" blocked "E banned"

	# Meanwhile A's ban (an hour) comes back after a restart of the
	# daemon, which takes its table along when it stops.
	before=$(left ssh4 "$a")
	t1=$(date +%s)
	systemctl restart cairn-guard.service
	table_with ssh4 "$a" 30 || fail "A's ban not back 30 s after a restart of cairn-guard"
	after=$(left ssh4 "$a")
	t2=$(date +%s)
	[ "$after" -le "$before" ] && [ "$after" -ge $((before - (t2 - t1) - 5)) ] ||
		fail "A's ban after the restart has $after s left, before it $before s ($((t2 - t1)) s between)"
	expect a "$sshport" blocked "A after the restart"
	step "cairn-guard restarted: A's ban back with ${after}s left (${before}s before, $((t2 - t1))s between)"

	backend=$(api "$base/api/v1/firewall" | json 'd["backend"] if d["enabled"] else "off"')
	if [ "$backend" = nftables ]; then
		# nftables.service flushes every table when it starts or reloads.
		# Its restart reaches the guard through cairn-guard-follow.service
		# (wanted by nftables.service, restarted with it), its reload
		# through ReloadPropagatedFrom: the table is back at once either
		# way, not only at the daemon's next check (every 10 s).
		t1=$(date +%s)
		systemctl restart nftables.service || fail "restarting nftables.service"
		table_with ssh4 "$a" 5 || fail "A's ban not back 5 s after a restart of nftables.service (cairn-guard-follow.service: $(systemctl is-active cairn-guard-follow.service))"
		t2=$(date +%s)
		systemctl reload nftables.service || fail "reloading nftables.service"
		table_with ssh4 "$a" 5 || fail "A's ban not back 5 s after a reload of nftables.service (ReloadPropagatedFrom)"
		step "nftables.service restarted (flushing everything): the table back with A in $((t2 - t1))s (cairn-guard-follow.service); reloaded: back within 5s"
	else
		step "nftables.service's restart and reload: the firewall's backend is $backend, nftables.service has no rules to load"
	fi
	t1=$(date +%s)
	# Nothing tells the daemon of this: its check (every 10 s) does.
	nft delete table inet cairn_guard || fail "nft delete table"
	table_with ssh4 "$a" 20 || fail "A's ban not back 20 s after the table was deleted"
	t2=$(date +%s)
	expect a "$sshport" blocked "A after the table was deleted"
	step "the table deleted by hand: back with A's ban after $((t2 - t1))s"

	# E's ban ran out (60 s after it began; the kernel drops the element).
	w=$((te + 90 - $(date +%s)))
	[ "$w" -ge 5 ] || w=5
	wait_out ssh4 "$e" "$w" || fail "E's ban did not expire within 90 s: $(left ssh4 "$e") s left"
	expect e "$sshport" SSH- "E after its ban expired"
	for _ in $(seq 60); do
		api "$base/api/v1/guard/history?limit=100" | show 'any(r["key"] == a[0] and r["end_reason"] == "expired" for r in d["history"])' "$e/32" | grep_q True && break
		sleep 1
	done
	api "$base/api/v1/guard/history?limit=100" | show 'any(r["key"] == a[0] and r["end_reason"] == "expired" for r in d["history"])' "$e/32" | grep_q True ||
		fail "E's ban is not in the history as expired: $(api "$base/api/v1/guard/history?limit=5")"
	! gstat 'ban(a[0])' "$e/32" | grep_q "'key'" || fail "E's ban is still in the status"
	# Again: twice as long.
	t=$(date +%s)
	unlock_puser
	fails e 5
	wait_in ssh4 "$e" 30 || fail "E not banned again"
	got=$(gstat '(lambda b: b and (b["offence"], b["end"] - b["start"]))(ban(a[0]))' "$e/32")
	[ "$got" = "2 120" ] || fail "E's second ban: $got (want offence 2, 120 s)"
	api -X POST "$base/api/v1/guard/unban" -d "{\"address\":\"$e\"}" | json 'len(d["bans"])' | grep_q '^1$' || fail "unbanning E"
	put_settings "$work/settings.json" || fail "the guard's settings back"
	[ "$(gstat 'd["ssh"]["ban_seconds"]')" = 3600 ] || fail "the SSH ban time back: $(gstat 'd["ssh"]')"
	step "ban time 60 s: E ($e) banned 60 s, reached SSH again once it expired (in the history as expired); banned again for 120 s (offence 2); unbanned, ban time back to an hour"
}

# --- allow -------------------------------------------------------------------
section_allow() {
	local f g t r got gjar=$work/jar-g k
	ns_up f
	f=$(addr f)
	r=$(api -X POST "$base/api/v1/guard/allow" -d "{\"address\":\"$f\",\"note\":\"guard.sh\"}")
	printf '%s' "$r" | json 'd["address"]' | grep_q -x -F -e "$f" -e "$f/32" || fail "adding F to the list never banned: $r"
	wait_in allow4 "$f" 20 || fail "F is not in allow4: $(elems allow4)"
	t=$(date +%s)
	unlock_puser
	# Six in one connection: sshd's last attempt adds "maximum
	# authentication attempts exceeded", seven that count.
	ssh_pw f "$f" "$(host_of f)" "$puser" wrong-password 6 2>/dev/null || true
	wait_counted "$f" "$t" 6
	sleep "$grace"
	! in_set ssh4 "$f" || fail "F banned while on the list never banned"
	expect f "$sshport" SSH- "F on the list never banned"
	[ "$(api -o /dev/null -w '%{http_code}' -X DELETE "$base/api/v1/guard/allow?address=$f")" = 204 ] || fail "removing F from the list"
	wait_out allow4 "$f" 20 || fail "F still in allow4"
	step "F ($f) on the list never banned: $(counted "$f" "$t") failures that count, no ban; removed again"

	# The administrator at work in the panel, from G.
	ns_up g
	g=$(addr g)
	ns_enter g "$gjar"
	ns_curl g -b "$gjar" -c "$gjar" -H 'X-Cairn-Request: 1' -H 'Content-Type: application/json' -X POST \
		--data-binary "{\"username\":\"admin\",\"password\":\"$pw\"}" "https://$(host_of g):$port/api/v1/auth/login" | keep_key "$gjar" |
		grep_q '"username":"admin"' || fail "the administrator's sign-in from G"
	# Exempt as the panel learns that the guard is on (it checks every
	# 30 s); each request of the administrator renews it.
	for _ in $(seq 24); do
		gstat 'a[0] in ((d.get("daemon") or {}).get("exempt") or [])' "$g/32" | grep_q True && break
		ns_api g "$gjar" /api/v1/auth/me -o /dev/null || true
		sleep 5
	done
	gstat 'a[0] in ((d.get("daemon") or {}).get("exempt") or [])' "$g/32" | grep_q True || fail "G is not exempt after signing in: $(gstat 'd["daemon"]')"
	in_set exempt4 "$g" || fail "G is not in exempt4: $(elems exempt4)"
	# The failures in a jar of their own (the entry's cookie only): the
	# session stays as it is.
	ns_enter g "$work/jar-g-fail"
	t=$(date +%s)
	for k in 1 2 3 4 5 6 7; do ns_login g "$work/jar-g-fail" g3-g wrong-password >/dev/null; done
	wait_panel_lines "$g" "$t" 7
	sleep "$grace"
	! in_set panel4 "$g" || fail "G banned from the panel while exempt"
	expect g "$port" open "G exempt"
	[ "$(ns_api g "$gjar" /api/v1/auth/me -o /dev/null -w '%{http_code}')" = 200 ] || fail "G's session after its failures"
	t=$(date +%s)
	unlock_puser
	fails g 5
	wait_in ssh4 "$g" 30 || fail "G not banned on SSH: the exemption only opens the panel's ports"
	expect g "$sshport" blocked "G banned on SSH"
	expect g "$port" open "G exempt, banned on SSH"
	expect g 80 reachable "G before a ban on every port"
	r=$(api -X POST "$base/api/v1/guard/ban" -d "{\"address\":\"$g\",\"seconds\":600}")
	printf '%s' "$r" | json 'd["bans"][0]["key"]' | grep_q -x -F "$g/32" || fail "banning G by hand: $r"
	wait_in all4 "$g" 10 || fail "G not in all4"
	expect g 80 blocked "G banned on every port"
	expect g "$port" open "G exempt, banned on every port"
	got=$(api -X POST "$base/api/v1/guard/unban" -d "{\"address\":\"$g\"}" | json 'len(d["bans"])')
	[ "$got" = 2 ] || fail "unbanning G lifted $got bans, want 2 (ssh and all)"
	expect g "$sshport" SSH- "G unbanned"
	step "administrator signed in from G ($g): exempt (exempt4); 7 failed panel sign-ins from it, no ban; 5 SSH failures banned it from SSH, a manual ban from every port (80 blocked), the panel's port stayed open; unbanned"
}

# --- firewall ----------------------------------------------------------------
section_firewall() {
	local a id fw backend want got
	banned_a
	[ -e /run/netns/cg3-b ] || ns_up b
	a=$(addr a)
	fw=$(api "$base/api/v1/firewall")
	backend=$(printf '%s' "$fw" | json 'd["backend"] if d["enabled"] and d["loaded"] else ""')
	[ -n "$backend" ] || fail "the firewall is not on: $fw"
	# bans_hold WHAT: A blocked on SSH, open on the panel's port, B open.
	bans_hold() {
		table_with ssh4 "$a" 45 || fail "A's ban gone: $1"
		expect a "$sshport" blocked "$1"
		expect a "$port" open "$1"
		expect b "$sshport" SSH- "$1"
	}
	# Every time the panel applies or removes the firewall's rules it has
	# the guard load its table again (what the backend starts may flush
	# the ruleset): taken away by hand before each, the table is back
	# within seconds of the job's end.
	nft delete table inet cairn_guard || fail "nft delete table"
	follow POST /api/v1/firewall/disable
	touch "$work/firewall-off"
	table_with ssh4 "$a" 3 || fail "the guard's table not back 3 s after the firewall was switched off"
	api "$base/api/v1/firewall" | json 'not d["enabled"]' | grep_q True || fail "the firewall is still on"
	bans_hold "the firewall off ($backend)"
	nft delete table inet cairn_guard || fail "nft delete table"
	follow POST /api/v1/firewall/enable
	table_with ssh4 "$a" 3 || fail "the guard's table not back 3 s after the firewall was switched on"
	id=$(api "$base/api/v1/jobs/$job" | json 'd["job"]["params"]["pending"]') || fail "switching on left nothing to confirm: $(api "$base/api/v1/jobs/$job")"
	confirm "$id" || fail "the firewall on again: not confirmed"
	rm -f "$work/firewall-off"
	bans_hold "the firewall on again ($backend)"
	# The ports the table closes are the ones the guard reports.
	for s in ssh panel; do
		want=$(gstat "' '.join(map(str, sorted(d['${s}Ports'])))")
		got=$(chain_ports "${s}4")
		[ "$got" = "$want" ] || fail "the table drops ${s}4 on ports '$got', the guard reports '$want': $(nft list chain inet cairn_guard prerouting)"
	done
	step "the firewall ($backend) off and on again (confirmed): A stayed blocked from SSH, B not; the table's ports are the guard's (SSH $(chain_ports ssh4), panel $(chain_ports panel4)). Moving SSH to another port is security.sh's"
}

# --- probes (a guard with the probe source) -----------------------------------
section_probes() {
	local i j kk t n k got codes="" kjar=$work/jar-k
	if ! gstat '"probe" in d and bool(d["probe"]) and d["probe"]["enabled"]' | grep_q True; then
		step "entry probes and refused API tokens: skipped, this guard has no probe source (its status has no \"probe\")"
		return 0
	fi
	n=$(gstat 'd["probe"]["max_failures"]')
	ns_up i
	ns_up j
	i=$(addr i) j=$(addr j)
	t=$(date +%s)
	# The panel writes one probe line per address a second: a request
	# from each, a little over a second apart, a few more than the
	# threshold.
	for k in $(seq $((n + 3))); do
		ns_curl i -m 5 -o /dev/null "https://$(host_of i):$port/wp-login-$k.php" || true
		ns_curl j -m 5 -H 'Sec-Fetch-Site: cross-site' -o /dev/null "https://$(host_of j):$port/wp-login-$k.php" || true
		sleep 1.1
	done
	wait_in panel4 "$i" 30 || fail "I not banned after $((n + 3)) probes: $(journalctl -u cairn-web --since "@$t" -o cat --no-pager | grep -cF "msg=\"entry probe\" remote=$i") lines"
	got=$(gstat '(lambda b: b and (b["set"], b["source"]))(ban(a[0]))' "$i/32")
	[ "$got" = "panel probe" ] || fail "I's ban in the status: $got"
	expect i "$port" blocked "I banned for probes"
	expect i "$sshport" SSH- "I banned from the panel only"
	[ "$(journalctl -u cairn-web --since "@$t" -o cat --no-pager | grep -cE "msg=\"entry probe\" remote=${j//./\\.}\$" || true)" = 0 ] ||
		fail "requests with Sec-Fetch-Site: cross-site were logged as probes"
	sleep "$grace"
	! in_set panel4 "$j" || fail "J banned for requests other pages make browsers send"
	step "probes: I ($i), $((n + 3)) wrong paths a second apart without Sec-Fetch-Site: banned from the panel's port (source probe); J ($j), the same with Sec-Fetch-Site: cross-site: no line, no ban"

	# A refused API token, through the entry (without it the request is a
	# probe): the panel's source, reason token.
	ns_up k
	kk=$(addr k)
	ns_enter k "$kjar"
	for k in 1 2 3 4 5; do
		codes="$codes $(ns_curl k -b "$kjar" -H "Authorization: Bearer cairn_guardvm-not-a-token-$k" -o /dev/null -w '%{http_code}' "https://$(host_of k):$port/api/v1/auth/me" || true)"
	done
	wait_in panel4 "$kk" 30 || fail "K not banned after 5 refused tokens (answers:$codes)"
	got=$(gstat '(lambda b: b and (b["set"], b["source"], b["reason"]))(ban(a[0]))' "$kk/32")
	[ "$got" = "panel panel token" ] || fail "K's ban in the status: $got"
	expect k "$port" blocked "K banned for tokens"
	for x in "$i" "$kk"; do api -X POST "$base/api/v1/guard/unban" -d "{\"address\":\"$x\"}" >/dev/null; done
	step "refused API tokens from K ($kk): 5 (answers$codes), banned from the panel's port (reason token); I and K unbanned"
}

# --- console -----------------------------------------------------------------
section_console() {
	local h r out
	ns_up h
	h=$(addr h)
	r=$(api -X POST "$base/api/v1/guard/ban" -d "{\"address\":\"$h\",\"seconds\":3600}")
	printf '%s' "$r" | show 'd["bans"][0]["set"], d["bans"][0]["source"]' | grep_q -x 'all manual' || fail "banning H by hand: $r"
	wait_in all4 "$h" 10 || fail "H not in all4"
	expect h "$sshport" blocked "H banned on every port"
	expect h "$port" blocked "H banned on every port"
	expect h 80 blocked "H banned on every port"
	cairn guard -lang en | grep_q -F "  $h: blocked on every port; banned by hand;" || fail "H in cairn guard: $(cairn guard -lang en)"
	out=$(cairn guard unban "$h" -lang en) || fail "cairn guard unban $h: $out"
	[ "$out" = "Lifted 1 ban: $h" ] || fail "cairn guard unban: $out"
	! in_set all4 "$h" || fail "H still in all4"
	expect h "$sshport" SSH- "H unbanned from the console"
	expect h "$port" open "H unbanned from the console"
	api "$base/api/v1/audit?action=guard.unban&limit=20" | grep_q -F "\"address\":\"$h\"" || fail "cairn guard unban is not audited"

	out=$(cairn guard off -lang en) || fail "cairn guard off: $out"
	touch "$work/guard-off"
	printf '%s' "$out" | grep_q '^Intrusion prevention is off' || fail "cairn guard off: $out"
	! systemctl is-active --quiet cairn-guard.service || fail "cairn-guard.service still runs after cairn guard off"
	[ "$(systemctl is-enabled cairn-guard.service 2>/dev/null || true)" = disabled ] || fail "cairn-guard.service is $(systemctl is-enabled cairn-guard.service 2>&1) after cairn guard off"
	! table || fail "the table stayed after cairn guard off"
	cairn guard -lang en | grep_q '^Intrusion prevention is off\. Turn it on in the panel' || fail "cairn guard while off: $(cairn guard -lang en)"
	[ "$(gstat 'd["configured"], d["enabled"]')" = "True False" ] || fail "the status while off: $(gstat 'd["configured"], d["enabled"]')"
	printf '%s' "$(settings_with "s.update(enabled=True)")" >"$work/on.json"
	put_settings "$work/on.json" || fail "switching the guard on through the API"
	for _ in $(seq 30); do systemctl is-active --quiet cairn-guard.service && table && break; sleep 1; done
	{ systemctl is-active --quiet cairn-guard.service && table; } || fail "the guard is not back after switching it on in the panel"
	rm -f "$work/guard-off"
	[ "$(systemctl is-enabled cairn-guard.service)" = enabled ] || fail "cairn-guard.service is not enabled again"
	wait_in allow4 10.0.2.2 10 || fail "10.0.2.2 not in allow4 after switching on"
	# Switching it off lifted every ban, A's and the others' from the
	# sections before among them, although the daemon was stopped for it:
	# none of them is back now that it is on again.
	[ "$(gstat 'len(d["daemon"]["bans"])')" = 0 ] || fail "bans from before cairn guard off are back: $(cairn guard -lang en)"
	! in_set ssh4 "$(addr a)" || fail "A is in ssh4 again after cairn guard off and on"
	out=$(cairn guard unban --all -lang en) || fail "cairn guard unban --all with no bans: $out"
	[ "$out" = "No address was banned." ] || fail "cairn guard unban --all: $out"
	step "console: H ($h) banned on every port through the API, lifted by cairn guard unban (audited); cairn guard off stopped and disabled the unit and removed the table; switched on in the panel, back with 10.0.2.2 never banned; cairn guard unban --all with nothing banned: \"$out\""
}

# --- reboot ------------------------------------------------------------------
section_reboot() {
	local r rr
	ns_up r
	rr=$(addr r)
	unlock_puser
	fails r 5
	wait_in ssh4 "$rr" 30 || fail "R not banned"
	r=$(api -X POST "$base/api/v1/guard/ban" -d '{"address":"192.0.2.77","seconds":3600}')
	printf '%s' "$r" | json 'd["bans"][0]["key"]' | grep_q -x -F 192.0.2.77/32 || fail "banning 192.0.2.77: $r"
	wait_in all4 192.0.2.77 10 || fail "192.0.2.77 not in all4"
	printf '%s %s %s\n' "$(date +%s)" "$(left ssh4 "$rr")" "$(left all4 192.0.2.77)" >"$work/before-reboot"
	no_errors
	no_denials "before the reboot"
	cleanup_all keep
	r=""
	for _ in $(seq 30); do
		r=$(api -X POST "$base/api/v1/host/reboot")
		printf '%s' "$r" | grep_q '"at"' && break
		printf '%s' "$r" | grep_q '"host.reboot_busy"' || fail "reboot: $r"
		sleep 2
	done
	printf '%s' "$r" | grep_q '"at"' || fail "reboot: $r"
	step "R ($rr) banned on SSH, 192.0.2.77 by hand on every port; the rest put back; the machine restarts (through the panel)"
	echo "== NEXT reboot booted $(cat /proc/sys/kernel/random/boot_id)"
}

part_booted() {
	local rr was l1 l2 n1 n2 now out
	panel_conf
	nets
	for _ in $(seq 300); do curl -sk -o /dev/null "$base/api/v1/meta" && break; sleep 1; done
	sign_in
	for _ in $(seq 120); do systemctl is-active --quiet cairn-guard.service && table && break; sleep 1; done
	systemctl is-active --quiet cairn-guard.service || fail "cairn-guard.service is not running after the reboot"
	sshport=$(gstat 'd["sshPorts"][0]')
	rr=$(addr r)
	table_with ssh4 "$rr" 30 || fail "R's ban is not in force after the reboot: $(elems ssh4)"
	in_set all4 192.0.2.77 || fail "the manual ban is not in force after the reboot: $(elems all4)"
	read -r was l1 l2 <"$work/before-reboot"
	now=$(date +%s)
	n1=$(left ssh4 "$rr") n2=$(left all4 192.0.2.77)
	[ "$n1" -le $((l1 - (now - was) + 5)) ] && [ "$n2" -le $((l2 - (now - was) + 5)) ] && [ "$n1" -gt 0 ] && [ "$n2" -gt 0 ] ||
		fail "the bans' remaining times after the reboot: R ${n1}s, 192.0.2.77 ${n2}s; before it ${l1}s and ${l2}s, $((now - was))s ago"
	[ "$(gstat 'ban(a[0]) is not None and ban(a[1]) is not None' "$rr/32" 192.0.2.77/32)" = True ] || fail "the bans are not in the status after the reboot"
	ns_up r
	expect r "$sshport" blocked "R after the reboot"
	expect r "$port" open "R after the reboot"
	out=$(cairn guard unban --all -lang en) || fail "cairn guard unban --all: $out"
	printf '%s' "$out" | grep_q '^Lifted 2 bans: ' || fail "cairn guard unban --all after the reboot: $out"
	[ -z "$(elems ssh4)$(elems all4)" ] || fail "bans left after unban --all: $(elems ssh4) $(elems all4)"
	expect r "$sshport" SSH- "R unbanned"
	step "after the reboot ($((now - was))s): cairn-guard.service running, R's ban (${n1}s left, ${l1}s before) and 192.0.2.77's (${n2}s, ${l2}s before) in force, R blocked from SSH, not from the panel; cairn guard unban --all: $out"
	cleanup_all
	no_errors
	no_denials "after the reboot"
	step "cleaned up: no namespaces, users, sshd drop-in or bans of the test; password sign-in and the guard's settings as they were"
	echo "== PASS: ${PRETTY_NAME} (VM, intrusion prevention)"
}

case "${1:-}" in
	booted)
		part_booted
		exit 0
		;;
	cleanup)
		panel_conf
		sign_in
		nets
		cleanup_all
		step "put back"
		exit 0
		;;
esac
sections=("$@")
[ ${#sections[@]} -gt 0 ] || sections=("${SECTIONS[@]}")
for s in "${sections[@]}"; do declare -F "section_$s" >/dev/null || fail "no section $s"; done
setup_panel
prepare
for s in "${sections[@]}"; do
	[ "$s" != reboot ] || continue
	"section_$s"
done
if [[ " ${sections[*]} " == *" reboot "* ]]; then
	# Goes on in the part "booted", which cleans up.
	section_reboot
	exit 0
fi
no_errors
no_denials "the run"
cleanup_all
echo "== PASS: ${PRETTY_NAME} (VM, intrusion prevention: ${sections[*]})"
