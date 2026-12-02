#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
#
# Runs as root inside the test VM (see run.sh), in parts that host.sh runs
# one after the other: port forwards with the distribution's firewall
# backend (nftables on Debian, ufw on Ubuntu, firewalld on EL), reached from
# outside the VM, from a network namespace that stands for a host on
# another network, and across a reboot; with the nftables backend also next
# to Docker (Debian's docker.io: the system's own package).
#
#   SCRIPT=forward.sh bash test/vm/run.sh <target>
#
# The forwards: tcp 8090 to port 8092 of this host (a small web server) and
# tcp 8091 to 10.0.2.2:8080, the release server in the QEMU container, which
# stands for another host. Between the parts host.sh connects to the
# guest's ports 8090, 8091 and 8093 (a container's published port) from
# outside the VM and hands the answers to the next part. The namespace
# (10.99.0.2, fd00:99::2) reaches this host at 10.99.0.1 and fd00:99::1 and
# routes through it.
#
#   (none)   install; both forwards: IPv4 forwarding switched on by the
#            panel, the rules; from the namespace, also over IPv6; its
#            address blocked, then the block rolled back; Docker installed
#            after the forwards (nftables)
#   saved    the forwards from outside; another firewall change saved and
#            Docker's networks after it (nftables)
#   blocked  the namespace's address blocked and confirmed
#   restart  the forwards from outside while it is blocked; a reboot
#            through the panel
#   booted   after the reboot: forwarding, the rules and the block are
#            back; Docker (nftables); firewalld restarted (EL)
#   late     the forwards from outside after the reboot; Docker started
#            before a forward to another host (nftables)
#   finish   that forward answers from outside, past Docker's FORWARD
#            policy (its rule in DOCKER-USER; nftables)
set -euo pipefail
grep_q() { grep "$@" >/dev/null; }
R=http://10.0.2.2:8080/releases
. /etc/os-release
step() { printf '  - %s\n' "$*"; }
part=${1:-}
[ $# -eq 0 ] || shift
# What host.sh got from outside the VM: "<port>=<HTTP code>" (000: no answer).
probes=("$@")
outside() {
	local a
	for a in "${probes[@]}"; do
		[ "${a%%=*}" != "$1" ] || { printf '%s\n' "${a#*=}"; return 0; }
	done
	echo none
}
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
mark=/var/lib/cairn-helper/firewall/ip-forward-on
sysconf=/etc/sysctl.d/60-cairn-forward.conf
backend=$(cat /root/fwd-backend 2>/dev/null || true)
# The table with the forwards' NAT chains and their copy of the blocked
# addresses.
nat=cairn_forward
[ "$backend" != nftables ] || nat=cairn
rules() {
	case "$backend" in
		nftables) nft list table inet cairn ;;
		ufw) ufw status && nft list table inet cairn_forward ;;
		firewalld) firewall-cmd --info-policy=cairn && nft list table inet cairn_forward ;;
	esac 2>&1 || true
}
fail() {
	exec 1>&2
	printf 'FAIL: %s\n' "$*"
	echo "--- ip_forward=$(cat /proc/sys/net/ipv4/ip_forward); the rules ($backend):"
	rules
	if command -v docker >/dev/null; then
		echo "--- iptables FORWARD:"
		iptables -S FORWARD 2>&1 || true
		docker ps -a 2>&1 || true
	fi
	if [ "$selinux" = yes ]; then
		echo "--- AVC denials:"
		avcs | tail -20
	fi
	journalctl -b -u cairn-helper -u cairn-firewall -u cairn-forward -u docker --no-pager -n 60 || true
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
# A change counts once it is confirmed over a connection opened after it:
# confirm as the page does, a second later, then again while the server
# asks to retry (every curl run opens a new connection).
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
# change METHOD PATH BODY WHAT: a firewall change, confirmed; its answer is
# left in $answer.
change() {
	local id
	answer=$(api -X "$1" "$base$2" ${3:+-d "$3"})
	id=$(printf '%s' "$answer" | json 'd["pending"]["id"]') || fail "$4: $answer"
	confirm "$id" "$4"
}

# The host on a network of its own.
ns() { ip netns exec cairn-probe "$@"; }
netns_up() {
	ip netns del cairn-probe 2>/dev/null || true
	ip link del cairn-p0 2>/dev/null || true
	ip netns add cairn-probe
	ip link add cairn-p0 type veth peer name cairn-p1
	ip link set cairn-p1 netns cairn-probe
	ip addr add 10.99.0.1/30 dev cairn-p0
	ip -6 addr add fd00:99::1/64 dev cairn-p0 nodad
	ip link set cairn-p0 up
	ns ip addr add 10.99.0.2/30 dev cairn-p1
	ns ip -6 addr add fd00:99::2/64 dev cairn-p1 nodad
	ns ip link set lo up
	ns ip link set cairn-p1 up
	ns ip route add default via 10.99.0.1
}
# What a URL answers the namespace (nothing when nothing answers).
from_ns() { ns curl -gs -m 5 "$1" 2>/dev/null || true; }
# The target of the forward to this host: a web server on 8092, IPv4 and
# IPv6, in a unit of its own (it is gone after a reboot).
web_up() {
	mkdir -p /root/fwd-www
	echo cairn-local-8092 >/root/fwd-www/index.html
	systemctl stop cairn-vm-web.service 2>/dev/null || true
	systemctl reset-failed cairn-vm-web.service 2>/dev/null || true
	systemd-run --quiet --unit=cairn-vm-web "$(command -v python3)" -m http.server 8092 --bind :: --directory /root/fwd-www ||
		fail "starting the web server on 8092"
	for _ in $(seq 30); do
		[ "$(curl -s -m 2 http://127.0.0.1:8092/ || true)" = cairn-local-8092 ] && return 0
		sleep 1
	done
	fail "the web server on port 8092 did not start: $(journalctl -u cairn-vm-web --no-pager -n 10)"
}
# The forwards' NAT chains: only what is addressed to this host is
# translated, and the blocked addresses are returned before.
nat_rules() {
	local t want
	t=$(nft list table inet "$nat" 2>&1) || fail "no table inet $nat: $t"
	for want in "fib daddr type local tcp dport 8090" "redirect to :8092" "fib daddr type local tcp dport 8091" \
		"dnat ip to 10.0.2.2:8080" "ct status dnat masquerade" "ip saddr @deny4 return"; do
		printf '%s' "$t" | grep_q -F "$want" || fail "table inet $nat lacks \"$want\": $t"
	done
}
# 10.99.0.2 is blocked: in the NAT table's deny4, and neither forward takes
# its connections; its IPv6 address, not blocked, still gets the one to
# this host.
blocked_checks() { # when
	local s
	s=$(nft list set inet "$nat" deny4 2>&1) || fail "no set deny4 in table inet $nat ($1): $s"
	printf '%s' "$s" | grep_q 'elements = { 10.99.0.2 }' || fail "10.99.0.2 is not in deny4 of table inet $nat ($1): $s"
	[ -z "$(from_ns http://10.99.0.1:8090/)" ] || fail "the blocked address still gets the forward to this host ($1)"
	[ -z "$(from_ns http://10.99.0.1:8091/)" ] || fail "the blocked address still gets the forward to another host ($1)"
	[ "$(from_ns 'http://[fd00:99::1]:8090/')" = cairn-local-8092 ] || fail "the namespace's IPv6 address, not blocked, lost the forward ($1)"
}

# Docker (nftables backend). The containers run this host's own programs:
# their image is nothing but the links of a merged /usr, which they mount
# read-only, so no registry is needed.
crun() { docker run -v /usr:/usr:ro -v /etc/ld.so.cache:/etc/ld.so.cache:ro -v /root/fwd-www:/www:ro "$@"; }
docker_up() {
	local r d
	[ -L /bin ] && [ -L /lib ] && [ -L /lib64 ] || fail "/usr is not merged here: the containers' image needs it"
	{ apt-get -o DPkg::Lock::Timeout=900 update && apt-get -o DPkg::Lock::Timeout=900 install -y docker.io; } >/root/docker.log 2>&1 ||
		{ tail -30 /root/docker.log >&2; fail "installing docker.io"; }
	systemctl is-active --quiet docker.service || fail "docker is not running after its installation"
	r=$(mktemp -d)
	mkdir -p "$r/usr" "$r/etc" "$r/tmp" "$r/www"
	for d in bin sbin lib lib64; do ln -s "usr/$d" "$r/$d"; done
	tar -C "$r" -c . | docker import - cairn-vm/probe:1 >/dev/null || fail "docker import"
	rm -rf "$r"
	docker network create cairn-t >/dev/null || fail "docker network create"
	crun -d --name cairn-pub -p 8093:80 cairn-vm/probe:1 python3 -m http.server 80 --directory /www >/dev/null || fail "the container with port 8093"
	crun -d --name cairn-a --network cairn-t cairn-vm/probe:1 python3 -m http.server 80 --directory /www >/dev/null || fail "the container on cairn-t"
	docker_wait
	# Published ports follow the firewall (the guard of the published
	# ports, in force with this change, now that Docker is here): 8093 is
	# let in by a rule.
	change POST /api/v1/firewall/rules '{"action":"allow","protocol":"tcp","ports":["8093"],"note":"vm docker"}' "rule 8093"
	nft list table inet cairn_docker >/dev/null 2>&1 || fail "no guard of the published ports with Docker here"
}
docker_wait() {
	for _ in $(seq 60); do
		[ "$(curl -s -m 2 http://127.0.0.1:8093/ || true)" = cairn-local-8092 ] && return 0
		sleep 1
	done
	fail "the published port 8093 does not answer on this host: $(docker logs cairn-pub 2>&1 | tail -5)"
}
# A container's connection out (to 10.0.2.2:8080, out through the uplink),
# and one container reaching another by name on a user network (a bridge
# of its own); the published port is asked from outside by host.sh.
docker_checks() { # when
	local out
	out=$(crun --rm cairn-vm/probe:1 curl -s -m 10 -o /dev/null -w '%{http_code}' http://10.0.2.2:8080/ 2>/root/docker-run.log || true)
	[ "$out" = 200 ] || fail "a container's connection out to 10.0.2.2:8080 ($1): '$out' $(cat /root/docker-run.log)"
	out=$(crun --rm --network cairn-t cairn-vm/probe:1 curl -s -m 10 --retry 5 --retry-connrefused -o /dev/null -w '%{http_code}' http://cairn-a/ 2>/root/docker-run.log || true)
	[ "$out" = 200 ] || fail "a container to another on the same user network ($1): '$out' $(cat /root/docker-run.log)"
}
forward_policy() { iptables -S FORWARD 2>&1 | sed -n 1p; }

reboot_now() { # the part after the boot
	local r=""
	for _ in $(seq 30); do
		r=$(api -X POST "$base/api/v1/host/reboot")
		printf '%s' "$r" | grep_q '"at"' && break
		printf '%s' "$r" | grep_q '"host.reboot_busy"' || fail "reboot: $r"
		sleep 2
	done
	printf '%s' "$r" | grep_q '"at"' || fail "reboot: $r"
	step "the machine restarts (through the panel)"
	echo "== NEXT reboot $1 $(cat /proc/sys/kernel/random/boot_id)"
}

part_setup() {
	local fw local_id remote_id c want what policy
	echo "== ${PRETTY_NAME} (VM, port forwards)"
	command -v curl >/dev/null || fail "no curl"
	curl -fsSL "$R/latest/download/install.sh" -o /root/install.sh
	sh /root/install.sh --mirror "$R" --lang en --yes >/root/install.log 2>&1 || { tail -30 /root/install.log >&2; fail "install.sh"; }
	# The panel is to switch forwarding on itself: on a fresh image it is off.
	[ "$(cat /proc/sys/net/ipv4/ip_forward)" = 0 ] || fail "IPv4 forwarding is on before any forward (a fresh image has it off)"
	panel
	token=$(grep -o 'token=[A-Za-z0-9_-]*' /root/install.log | head -1 | cut -d= -f2)
	req -X POST "$base/api/v1/setup" -d "{\"token\":\"$token\",\"username\":\"admin\",\"password\":\"$pw\",\"locale\":\"en\"}" | keep_key |
		grep_q '"username":"admin"' || fail "setup"
	sign_in
	fw=$(api "$base/api/v1/firewall")
	backend=$(printf '%s' "$fw" | json 'd["backend"] if d["enabled"] and d["loaded"] else ""')
	case "$backend" in nftables | ufw | firewalld) ;; *) fail "the installer did not switch the firewall on: $fw" ;; esac
	echo "$backend" >/root/fwd-backend
	nat=cairn_forward
	[ "$backend" != nftables ] || nat=cairn
	web_up
	netns_up
	[ -z "$(from_ns http://10.99.0.1:8092/)" ] || fail "port 8092 answers the namespace directly: the firewall should keep it closed"
	step "installed, firewall on ($backend); a web server on port 8092, which the firewall keeps closed to the namespace"

	change POST /api/v1/firewall/forwards '{"protocol":"tcp","port":8090,"toPort":8092,"note":"vm local"}' "forward 8090"
	local_id=$(printf '%s' "$answer" | json 'd["forward"]["id"]') || fail "forward 8090: no id in $answer"
	change POST /api/v1/firewall/forwards '{"protocol":"tcp","port":8091,"toAddress":"10.0.2.2","toPort":8080,"note":"vm remote"}' "forward 8091"
	remote_id=$(printf '%s' "$answer" | json 'd["forward"]["id"]') || fail "forward 8091: no id in $answer"
	printf '%s %s\n' "$local_id" "$remote_id" >/root/fwd-ids
	[ "$(cat /proc/sys/net/ipv4/ip_forward)" = 1 ] || fail "IPv4 forwarding is still off with a forward to another host"
	[ -e "$mark" ] || fail "no $mark: the panel did not record that it switched forwarding on"
	grep_q '^net.ipv4.ip_forward = 1$' "$sysconf" || fail "no $sysconf"
	api "$base/api/v1/firewall" | json 'd["ipForward"] and len(d["forwards"]) == 2' | grep_q True || fail "the firewall page: $(api "$base/api/v1/firewall")"
	nat_rules
	case "$backend" in
		nftables)
			c=$(nft list chain inet cairn forward 2>&1) || fail "no forward chain in table inet cairn although the panel switched forwarding on: $c"
			for want in "hook forward" "ct status dnat accept" "meta nfproto ipv4 drop"; do
				printf '%s' "$c" | grep_q -F "$want" || fail "the forward chain lacks \"$want\": $c"
			done
			what="the forward chain in table inet cairn (forwarded connections and container networks pass, other routing is dropped)"
			;;
		*)
			[ "$(systemctl is-enabled cairn-forward.service)" = enabled ] || fail "cairn-forward.service is not enabled"
			what="table inet cairn_forward, loaded at boot by cairn-forward.service (enabled)"
			;;
	esac
	if [ "$backend" = ufw ]; then
		for want in "-A ufw-before-input -p tcp --dport 8092 -m conntrack --ctstate DNAT -j ACCEPT" \
			"-A ufw-before-forward -p tcp -d 10.0.2.2 --dport 8080 -m conntrack --ctstate DNAT -j ACCEPT"; do
			grep_q -F -- "$want" /etc/ufw/before.rules || fail "/etc/ufw/before.rules lacks \"$want\""
		done
		what="$what; ufw's before.rules lets the translated connections through"
	fi
	if [ "$backend" = firewalld ]; then
		! firewall-cmd --info-policy=cairn | grep -E '^ *forward-ports: *[^ ]' || fail "firewalld's policy cairn has forward ports"
		[ ! -e /etc/firewalld/policies/cairn-forward.xml ] || fail "/etc/firewalld/policies/cairn-forward.xml is there"
		what="$what; no forward ports in firewalld's policy cairn, no cairn-forward.xml"
	fi
	step "forwards 8090 (to 8092 here) and 8091 (to 10.0.2.2:8080) confirmed: IPv4 forwarding switched on (off before), kept on by $sysconf, the panel's mark there; only connections to this host are translated, blocked addresses returned first; $what"

	[ "$(from_ns http://10.99.0.1:8090/)" = cairn-local-8092 ] || fail "the forward to this host does not answer the namespace"
	from_ns http://10.99.0.1:8091/ | grep_q 'Directory listing' || fail "the forward to another host does not answer the namespace"
	[ "$(from_ns 'http://[fd00:99::1]:8090/')" = cairn-local-8092 ] || fail "the forward to this host does not answer over IPv6"
	[ -z "$(from_ns http://10.0.2.2:8091/)" ] || fail "a connection this host routes to port 8091 of another host was translated by the forward"
	step "from the namespace: 8090 answers from 8092 here (IPv4 and IPv6), 8091 from 10.0.2.2:8080; a connection routed through this host to 10.0.2.2:8091 keeps its destination"

	answer=$(api -X POST "$base/api/v1/firewall/addresses" -d '{"address":"10.99.0.2","action":"deny","note":"vm forward"}')
	pending=$(printf '%s' "$answer" | json 'd["pending"]["id"]') || fail "blocking 10.99.0.2: $answer"
	blocked_checks "while the block waits for its confirmation"
	r=$(api -X POST "$base/api/v1/firewall/rollback" -d "{\"id\":\"$pending\"}")
	printf '%s' "$r" | grep_q '^{}' || fail "rolling the block back: $r"
	[ "$(from_ns http://10.99.0.1:8090/)" = cairn-local-8092 ] || fail "after the rollback the forward to this host does not answer the namespace"
	from_ns http://10.99.0.1:8091/ | grep_q 'Directory listing' || fail "after the rollback the forward to another host does not answer the namespace"
	step "10.99.0.2 blocked: in deny4 of table inet $nat, neither forward takes its connections, its IPv6 address still gets 8090; the block rolled back, both answer it again"

	if [ "$backend" = nftables ]; then
		docker_up
		docker_checks "Docker installed after the forwards"
		policy=$(forward_policy)
		step "Docker (docker.io) installed after the forwards, forwarding already on (iptables: $policy): a container reaches 10.0.2.2:8080, a container reaches another by name on a user network, the published port 8093 answers here and is let in by a rule (the guard of the published ports in force)"
		echo "== NEXT probe saved 8090 8091 8093"
	else
		step "Docker next to the forwards: for the nftables backend (Debian), skipped with $backend"
		echo "== NEXT probe saved 8090 8091"
	fi
}

part_saved() {
	panel
	sign_in
	[ "$(outside 8090)" = 200 ] && [ "$(outside 8091)" = 200 ] ||
		fail "from outside the VM 8090 answered $(outside 8090), 8091 $(outside 8091) (want 200)"
	if [ "$backend" != nftables ]; then
		step "from outside the VM: both forwards answer (8090 to this host, 8091 to another host)"
		echo "== NEXT probe blocked 8090 8091"
		return 0
	fi
	[ "$(outside 8093)" = 200 ] || fail "from outside the VM the published port 8093 of a container answered $(outside 8093)"
	step "from outside the VM: both forwards and the container's published port 8093 answer, Docker running next to the forwards"
	change POST /api/v1/firewall/rules '{"action":"allow","protocol":"tcp","ports":["8094"],"note":"vm forward"}' "rule 8094"
	nft list chain inet cairn forward >/dev/null 2>&1 || fail "the forward chain went with the change"
	docker_checks "after another firewall change"
	step "another firewall change saved (rule 8094, the table written again): containers still reach out and reach each other"
	echo "== NEXT probe blocked 8090 8091 8093"
}

part_blocked() {
	panel
	sign_in
	if [ "$backend" = nftables ]; then
		[ "$(outside 8091)" = 200 ] && [ "$(outside 8093)" = 200 ] ||
			fail "from outside the VM after the change 8091 answered $(outside 8091), 8093 $(outside 8093) (want 200)"
		step "from outside the VM after that change: the forward to another host and the published port still answer"
	fi
	change POST /api/v1/firewall/addresses '{"address":"10.99.0.2","action":"deny","note":"vm forward"}' "blocking 10.99.0.2"
	blocked_checks "blocked and confirmed"
	step "10.99.0.2 blocked and confirmed: neither forward takes its connections"
	echo "== NEXT probe restart 8090 8091"
}

part_restart() {
	panel
	sign_in
	[ "$(outside 8090)" = 200 ] && [ "$(outside 8091)" = 200 ] ||
		fail "from outside the VM, with 10.99.0.2 blocked, 8090 answered $(outside 8090), 8091 $(outside 8091) (want 200)"
	step "from outside the VM (an address not blocked): both forwards answer"
	reboot_now booted
}

part_booted() {
	local s what
	panel
	sign_in
	[ "$(sysctl -n net.ipv4.ip_forward)" = 1 ] || fail "after the reboot IPv4 forwarding is off"
	grep_q '^net.ipv4.ip_forward = 1$' "$sysconf" || fail "after the reboot $sysconf is gone"
	[ -e "$mark" ] || fail "after the reboot $mark is gone"
	nat_rules
	case "$backend" in
		nftables)
			nft list chain inet cairn forward >/dev/null 2>&1 || fail "after the reboot there is no forward chain (cairn.nft, loaded by cairn-firewall.service)"
			what="the forward chain loaded with table inet cairn"
			;;
		*)
			s="$(systemctl show cairn-forward.service -p ActiveState --value) ($(systemctl show cairn-forward.service -p SubState --value))"
			[ "$s" = "active (exited)" ] || fail "cairn-forward.service after the reboot: $s"
			[ "$(systemctl is-enabled cairn-forward.service)" = enabled ] || fail "cairn-forward.service is not enabled after the reboot"
			what="cairn-forward.service $s with table inet cairn_forward"
			;;
	esac
	api "$base/api/v1/firewall" | json 'd["pending"] is None and any(a["address"] == "10.99.0.2" and a["action"] == "deny" for a in d["addresses"])' |
		grep_q True || fail "the block is not on record after the reboot: $(api "$base/api/v1/firewall")"
	web_up
	netns_up
	blocked_checks "after the reboot"
	step "after the reboot: IPv4 forwarding on (from $sysconf), $what; 10.99.0.2 in deny4 again and kept from both forwards, which still answer its IPv6 address"
	if [ "$selinux" = yes ]; then
		s=$(avcs | grep -iE 'nft|cairn' || true)
		[ -z "$s" ] || fail "SELinux denials since the boot: $s"
		step "no SELinux denial for nft or Cairn since the boot"
	fi
	case "$backend" in
		nftables)
			docker start cairn-pub cairn-a >/dev/null || fail "starting the containers again"
			docker_wait
			docker_checks "after the reboot"
			step "Docker after the reboot (iptables: $(forward_policy)): containers reach out and reach each other"
			echo "== NEXT probe late 8090 8091 8093"
			;;
		firewalld)
			systemctl restart firewalld.service
			nft list table inet cairn_forward >/dev/null 2>&1 || fail "table inet cairn_forward went with firewalld's restart"
			[ "$(from_ns 'http://[fd00:99::1]:8090/')" = cairn-local-8092 ] || fail "after firewalld restarted the forward to this host does not answer"
			step "firewalld restarted: table inet cairn_forward is still there, the forward answers"
			echo "== NEXT probe late 8090 8091"
			;;
		*) echo "== NEXT probe late 8090 8091" ;;
	esac
}

part_late() {
	local what policy remote_id
	panel
	sign_in
	[ "$(outside 8090)" = 200 ] && [ "$(outside 8091)" = 200 ] ||
		fail "from outside the VM after the reboot 8090 answered $(outside 8090), 8091 $(outside 8091) (want 200)"
	what="both forwards answer"
	if [ "$backend" = nftables ]; then
		[ "$(outside 8093)" = 200 ] || fail "from outside the VM after the reboot the published port 8093 answered $(outside 8093)"
		what="both forwards and the published port answer"
	fi
	[ "$backend" != firewalld ] || what="$what, firewalld restarted"
	step "from outside the VM after the reboot: $what"
	if [ "$backend" != nftables ]; then
		echo "== PASS: ${PRETTY_NAME} (VM, port forwards)"
		return 0
	fi
	# Docker first: it switches forwarding on when it starts with it off,
	# and then drops what it does not know in iptables' FORWARD chain. The
	# panel adds a forward to another host after that.
	read -r _ remote_id </root/fwd-ids
	change DELETE "/api/v1/firewall/forwards/$remote_id" "" "removing forward 8091"
	[ ! -e "$mark" ] || fail "the mark stayed after the last forward to another host went"
	[ ! -e "$sysconf" ] || fail "$sysconf stayed after the last forward to another host went"
	[ "$(cat /proc/sys/net/ipv4/ip_forward)" = 1 ] || fail "the panel switched forwarding off under Docker's bridge"
	! nft list chain inet cairn forward >/dev/null 2>&1 || fail "the forward chain stayed after the last forward to another host went"
	step "forward 8091 removed: the panel let go of IPv4 forwarding (no mark, no $sysconf, no forward chain) and left it on for Docker's bridge"
	systemctl stop docker.socket docker.service
	sysctl -qw net.ipv4.ip_forward=0
	systemctl start docker.service
	[ "$(cat /proc/sys/net/ipv4/ip_forward)" = 1 ] || fail "Docker did not switch IPv4 forwarding on"
	policy=$(forward_policy)
	printf '%s\n' "$policy" >/root/fwd-policy
	change POST /api/v1/firewall/forwards '{"protocol":"tcp","port":8091,"toAddress":"10.0.2.2","toPort":8080,"note":"vm remote"}' "forward 8091 again"
	[ ! -e "$mark" ] || fail "the panel took forwarding as its own although Docker switched it on"
	! nft list chain inet cairn forward >/dev/null 2>&1 || fail "a forward chain although Docker switched forwarding on"
	nat_rules
	# Docker's FORWARD policy would drop the forwarded connections: the
	# panel lets them past it in DOCKER-USER, and has the rule put back
	# whenever Docker starts.
	iptables -S DOCKER-USER 2>&1 | grep -- '--ctorigdstport 8091' | grep_q 'cairn:' ||
		fail "no rule of the forward in DOCKER-USER: $(iptables -S DOCKER-USER 2>&1)"
	[ "$(systemctl is-enabled cairn-docker-forward.service)" = enabled ] || fail "cairn-docker-forward.service is not enabled"
	step "Docker started with forwarding off (it switched it on; iptables: $policy), then a forward to another host: the panel leaves forwarding to Docker (no mark, no forward chain) and lets the forward past Docker's policy in DOCKER-USER (cairn-docker-forward.service enabled)"
	echo "== NEXT probe finish 8090 8091"
}

part_finish() {
	local policy
	[ "$(outside 8090)" = 200 ] || fail "from outside the VM the forward to this host answered $(outside 8090)"
	policy=$(cat /root/fwd-policy)
	[ "$(outside 8091)" = 200 ] || fail "with Docker's \"$policy\" the forward to another host answered $(outside 8091) from outside the VM"
	step "with Docker's \"$policy\" the forward to another host answers from outside the VM (its rule in DOCKER-USER); the forward to this host answers"
	echo "== PASS: ${PRETTY_NAME} (VM, port forwards)"
}

case "$part" in
	"") part_setup ;;
	saved | blocked | restart | booted | late | finish) "part_$part" ;;
	*)
		echo "usage: forward.sh [saved|blocked|restart|booted|late|finish] [<port>=<code>...]" >&2
		exit 2
		;;
esac
