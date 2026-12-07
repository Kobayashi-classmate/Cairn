#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
#
# Runs as root inside the test VM (see run.sh) to check P1 batch 9 with the
# real systemd, firewall and sshd: the secret entry path of a fresh install
# (changed in the panel and from the command line, and turned off and on
# again there) and Basic Auth behind it (on through the API, the update's
# health check passing it, off from the command line); the firewall
# switched on by install.sh
# (run over SSH with nobody at a terminal: the connection it runs in stays
# open), changes confirmed over a new connection, one rolled back by its
# timer, one whose timer was lost taken over the way a boot does, a rollback
# that fails and is tried again (with its notifications), an empty state
# file, a firewall switched off or unloaded outside the panel; the SSH port
# moved in two steps (and back; the old port only closes by itself once the
# new one was reached from outside, and never while the new one does not
# answer; cancelled with its Port line gone, the new port closes in the
# firewall too), ports set on ssh.socket or a Port line outside the panel
# (let through by the panel itself within a minute, only adding, and not
# while the firewall is off; another user's listener named sshd is no SSH
# port), sshd -T's format, keys added and made on the server, the login
# log (and lines forged into it), who is signed in (and ending one of
# them, an SSH tunnel to the panel marked), nobody locked out by a setting or a
# deleted key; host name, time zone, swap, updates (the package manager in
# a unit of its own, which outlives a helper restart, a job waiting for it
# shown queued with what it waits for, can be canceled, and keeps the
# server from restarting), automatic updates (needrestart leaves the unit
# alone), a switch of the system source with its restore; terminals (their
# unit, shells that ignore the hang-up, a site owner kept off TCP ports)
# and scheduled tasks (a site owner's, a URL task's log without the query);
# who may reach the panel (limited in the firewall like SSH, rolled back
# unless confirmed, opened from the console), a move of the panel to
# another port (confirmed from the new address, or back on the old port),
# and the panel listening on this machine only (confirmed through an SSH
# tunnel, or back; back from the console).
#
#   security.sh          the checks; the panel stays installed, with two
#                        listeners (8081 allowed, 8083 not) for run.sh to
#                        probe from outside
#   security.sh purge    removes the panel afterwards
set -euo pipefail
grep_q() { grep "$@" >/dev/null; }
R=http://10.0.2.2:8080/releases
. /etc/os-release
step() { printf '  - %s\n' "$*"; }
fail() {
	printf 'FAIL: %s\n' "$*" >&2
	if command -v getenforce >/dev/null; then
		echo "--- SELinux $(getenforce); contexts:" >&2
		ps -eZ | grep -E 'cairn|firewalld' >&2 || true
		ls -Z /usr/lib/cairn/ /usr/bin/cairn* >&2 || true
		d=$({ ausearch -m AVC,USER_AVC,SELINUX_ERR -ts recent 2>/dev/null; journalctl -b _TRANSPORT=audit --no-pager 2>/dev/null; } | grep -E 'denied|SELINUX_ERR' | tail -30 || true)
		printf -- '--- recent AVC denials:\n%s\n' "${d:-(none)}" >&2
	fi
	tail -30 /root/install.log >&2 2>/dev/null || true
	journalctl -u cairn-web -u cairn-helper -u 'cairn-fw-*' -u 'cairn-ssh-*' -u cairn-pkg -u cairn-guard -u cairn-guard-follow --no-pager -n 80 >&2 || true
	# Why sign-ins were refused of late (reason=locked: the address was
	# made to wait after too many failures).
	echo "--- failed sign-ins, the last 20:" >&2
	journalctl -u cairn-web --no-pager -o cat 2>/dev/null | grep -F 'msg="sign-in failed"' | tail -20 >&2 || true
	exit 1
}
# forget_failures: the sign-in throttle forgets this machine's address. The
# script makes every request from 127.0.0.1, and its refused API tokens and
# wrong passwords add up there: after five the panel makes the address wait
# (a minute, then longer), and a later section's right credentials would be
# refused as "locked". A sign-in that works clears the count, so this signs
# in once in a session of its own and out again; it has to run while the
# address is not yet made to wait, so it is called before each stretch of
# the script that adds failures. (Not through the database: EL 9's python
# sqlite3 cannot read its STRICT tables.)
forget_failures() {
	local jar0=$jar
	jar=/root/jar-forget
	rm -f "$jar" "$jar.key"
	req -X POST "$base/api/v1/auth/login" -d "{\"username\":\"admin\",\"password\":\"$pw\"}" | keep_key | grep_q '"username":"admin"' ||
		{ jar=$jar0; fail "the sign-in that clears the failures counted for 127.0.0.1"; }
	req -o /dev/null -X POST "$base/api/v1/auth/logout" || true
	jar=$jar0
	rm -f /root/jar-forget /root/jar-forget.key
}
# Intrusion prevention's table: guard_table waits up to that many seconds
# for it to be loaded (something may have flushed the ruleset just
# before); guard_reloaded waits a few seconds for the daemon to say it
# loaded its configuration, and with it the table, again since a time
# (asked to: its own check of the table says something else).
guard_table() { # seconds
	for _ in $(seq "$1"); do
		nft -t list table inet cairn_guard >/dev/null 2>&1 && return 0
		sleep 1
	done
	nft -t list table inet cairn_guard >/dev/null 2>&1
}
guard_reloaded() { # since (seconds since the epoch)
	for _ in $(seq 5); do
		journalctl -u cairn-guard.service --since "@$1" --no-pager 2>/dev/null | grep_q 'configuration loaded' && return 0
		sleep 1
	done
	return 1
}
# What a section must put back should the script stop half-way through it
# (tester's key, which host.sh logs in with; sshd's ports; files made
# immutable; a masked reboot.target): set when the section changes it,
# cleared when the section has put it back itself.
undo=""
# A command that fails where nothing checks it ends the script (set -e)
# without a FAIL line: remember which one, and say so on the way out.
set -E
stopped_at=""
trap 'stopped_at="line $LINENO: $BASH_COMMAND"' ERR
on_exit() {
	local st=$? u=$undo
	if [ "$st" != 0 ] && [ -n "$stopped_at" ]; then
		printf 'FAIL: stopped (exit %s) at %s\n' "$st" "$stopped_at" >&2
	fi
	undo=""
	[ -n "$u" ] || return 0
	printf -- '--- putting back: %s\n' "$u" >&2
	eval "$u" >&2 || true
}
trap on_exit EXIT
family=debian
case " $ID ${ID_LIKE:-} " in *" rhel "* | *" fedora "* | *" rocky "* | *" almalinux "*) family=el ;; esac
export DEBIAN_FRONTEND=noninteractive

if [ "${1:-}" = purge ]; then
	pkill -f 'http.server 808' || true
	if [ "$family" = debian ]; then apt-get purge -y cairn >/root/purge.log 2>&1 || fail "purge"; else dnf remove -y cairn >/root/purge.log 2>&1 || fail "remove"; fi
	! nft list table inet cairn >/dev/null 2>&1 || fail "the nftables table survived the purge"
	! nft list table inet cairn_appguard >/dev/null 2>&1 || fail "the port guard's table survived the purge"
	step "panel removed"
	exit 0
fi

echo "== ${PRETTY_NAME} (VM, batch 9)"
command -v curl >/dev/null || fail "no curl"
curl -fsSL "$R/latest/download/install.sh" -o /root/install.sh
sh /root/install.sh --mirror "$R" --lang en --yes >/root/install.log 2>&1 || fail "install.sh"
backend=$(sed -n 's/.*The firewall (\([a-z]*\)) will be switched on.*/\1/p' /root/install.log)
if ! grep_q 'The firewall is on.' /root/install.log; then
	echo "--- install.log ($(wc -c </root/install.log) bytes):" >&2
	cat /root/install.log >&2
	fail "the installer did not switch the firewall on"
fi
case "$ID" in
	debian) want=nftables ;;
	ubuntu) want=ufw ;;
	*) want=firewalld ;;
esac
[ "$backend" = "$want" ] || fail "firewall backend $backend, want $want"
port=$(sed -n 's/^listen = "0.0.0.0:\([0-9]*\)"/\1/p' /etc/cairn/config.toml)
case "$backend" in
	nftables)
		nft list table inet cairn | grep_q "tcp dport { 80, 443 } accept" || fail "nftables: web ports"
		nft list table inet cairn | grep_q "tcp dport $port accept" || fail "nftables: panel port"
		[ "$(systemctl is-enabled cairn-firewall.service)" = enabled ] || fail "cairn-firewall.service not enabled"
		# nftables.service flushes every table; ours follows it, and
		# intrusion prevention (on since the install) loads its own again
		# at once through cairn-guard-follow.service, not only at its
		# next check of the table (every 10 s).
		guard_table 40 || fail "the guard's table is not loaded after the install"
		t0=$(date +%s)
		systemctl restart nftables.service
		sleep 1
		nft list table inet cairn >/dev/null 2>&1 || fail "the table did not come back after nftables restarted"
		guard_table 3 || fail "the guard's table did not come back within 3 s after nftables restarted: $(systemctl status cairn-guard-follow.service --no-pager 2>&1 | tail -5)"
		guard_reloaded "$t0" || fail "the guard was not asked to reload after nftables restarted"
		[ "$(systemctl is-active cairn-guard-follow.service)" = active ] || fail "cairn-guard-follow.service: $(systemctl is-active cairn-guard-follow.service)"
		;;
	ufw)
		ufw status | grep_q "Status: active" || fail "ufw not active"
		ufw status | grep_q "$port/tcp" || fail "ufw: panel port"
		;;
	firewalld)
		firewall-cmd --state | grep_q running || fail "firewalld not running"
		firewall-cmd --info-policy=cairn | grep_q "ports: 22/tcp $port/tcp 80/tcp 443/tcp" || fail "firewalld: policy ports"
		;;
esac
if [ "$family" = el ]; then
	ps -eZ | grep cairn-helper | grep_q unconfined_service_t || fail "the helper does not run as unconfined_service_t: $(ps -eZ | grep cairn-helper)"
fi
# This script runs in an SSH session (through sudo, which drops
# SSH_CONNECTION): the helper finds the session among its ancestors, and its
# port is among the ones that stay open.
plan=$(/usr/lib/cairn/cairn-helper firewall plan) || fail "firewall plan"
printf '%s\n' "$plan" | grep_q '^session=22$' || fail "the helper did not find the SSH session this runs in: $plan"
printf '%s\n' "$plan" | grep -E '^ssh=(.* )?22( .*)?$' >/dev/null || fail "port 22 is not kept open for SSH: $plan"
printf '%s\n' "$plan" | grep_q '^unattended=yes$' || fail "the plan: $plan"
! grep_q 'NOT switched on' /root/install.log || fail "the installer left the firewall off"
[ "$(systemctl is-enabled cairn-firewall-recover.service)" = static ] || fail "cairn-firewall-recover.service: $(systemctl is-enabled cairn-firewall-recover.service)"
systemctl list-dependencies multi-user.target | grep_q cairn-firewall-recover.service || fail "cairn-firewall-recover.service is not started at boot"
step "install.sh switched the firewall on ($backend): SSH, the panel port $port, 80 and 443 open; the SSH session it ran in was found and kept open"

base="https://127.0.0.1:${port}"
for _ in $(seq 120); do curl -sk -o /dev/null "$base/api/v1/meta" && break; sleep 1; done
jar=/root/jar elevated=/root/elevated-at
# A fresh install hides the panel behind a secret entry path: a request
# without the cookie that path sets gets a 404 (enough for the loop
# above, which only waits for an answer). enter visits the path once for a
# jar, and again once the jar was removed for a new sign-in; without an
# entry it does nothing. The entry's own checks below change the path and
# visit the new one themselves (a jar with an old cookie passes the grep).
entry_conf() { sed -n "s/^entry = [\"']\([A-Za-z0-9_-]*\)[\"']\$/\1/p" /etc/cairn/config.toml; }
entry=$(entry_conf)
enter() {
	[ -n "$entry" ] || return 0
	grep -qs cairn_entry "${1:-$jar}" || curl -sk -c "${1:-$jar}" -b "${1:-$jar}" -o /dev/null "$base/$entry" || true
}
# A browser session is the cookie in the jar and the session key that setup
# and sign-in answer with: keep_key saves it next to the jar, and every
# request sends it (the cookie alone is refused).
skey() { cat "${1:-$jar}.key" 2>/dev/null || true; }
keep_key() (
	out=$(cat)
	printf '%s' "$out" | sed -n 's/.*"sessionKey":"\([A-Za-z0-9_-]*\)".*/\1/p' >"${1:-$jar}.key"
	printf '%s\n' "$out"
)
# A body (-d) goes to curl through a file: a configuration file (Redis 8's
# is over 100 KB) does not fit in one command-line argument.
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
pw=vm-test-password-1
token=$(grep -o 'token=[A-Za-z0-9_-]*' /root/install.log | head -1 | cut -d= -f2)
api -X POST "$base/api/v1/setup" -d "{\"token\":\"$token\",\"username\":\"admin\",\"password\":\"$pw\",\"locale\":\"en\"}" | keep_key | grep_q '"username":"admin"' || fail "setup"
rm -f "$elevated"
api -X POST "$base/api/v1/auth/login" -d "{\"username\":\"admin\",\"password\":\"$pw\"}" | keep_key | grep_q '"username":"admin"' || fail "login"
elevate
json() { python3 -c "import json,sys; d=json.load(sys.stdin); print($1)"; }
wait_job() { # job id -> final state, log in /root/job.log
	local state="" offset=0 r
	: >/root/job.log
	for _ in $(seq 240); do
		r=$(api "$base/api/v1/jobs/$1/log?offset=$offset&wait=10")
		printf '%s' "$r" | json 'd["log"]' >>/root/job.log
		offset=$(printf '%s' "$r" | json 'd["offset"]')
		state=$(printf '%s' "$r" | json 'd["job"]["state"]')
		case "$state" in succeeded | failed | canceled | interrupted) break ;; esac
	done
	echo "$state"
}
run_job() { # method path body what
	local r id state
	r=$(api -X "$1" "$base$2" -d "$3")
	id=$(printf '%s' "$r" | json 'd["job"]["id"]' 2>/dev/null) || fail "$4: $r"
	state=$(wait_job "$id")
	[ "$state" = succeeded ] || { cat /root/job.log; api "$base/api/v1/jobs/$id" >&2; fail "$4: job $state"; }
}
# start_job starts a job without waiting for it; try_job waits and tells
# how it ended: "state error-code".
start_job() { # method path [body] -> job id
	local r
	r=$(api -X "$1" "$base$2" ${3:+-d "$3"})
	printf '%s' "$r" | json 'd["job"]["id"]' 2>/dev/null || { printf 'FAIL: %s %s did not start a job: %s\n' "$1" "$2" "$r" >&2; return 1; }
}
job_error() { api "$base/api/v1/jobs/$1" | json '(d["job"].get("error") or {}).get("code", "")'; }
try_job() { # method path [body] -> "state code"
	local id
	id=$(start_job "$@") || return 1
	printf '%s %s\n' "$(wait_job "$id")" "$(job_error "$id")"
}
rules() {
	case "$backend" in
		nftables) nft list table inet cairn ;;
		ufw) ufw status ;;
		firewalld) firewall-cmd --info-policy=cairn ;;
	esac
}
# confirm keeps a pending firewall change as the page does: a second after
# the change, then again while the server asks to retry (every curl run
# opens a new connection, and only one opened from the second after the
# change counts).
confirm() { # pending change id
	local r tries
	sleep 1
	for tries in $(seq 20); do
		r=$(api -X POST "$base/api/v1/firewall/confirm" -d "{\"id\":\"$1\"}")
		printf '%s' "$r" | grep_q '^{}' && return 0
		printf '%s' "$r" | grep_q '"firewall.confirm_retry"' || fail "confirm: $r"
		sleep 1.5
	done
	fail "confirm: still asked to retry after $tries tries: $r"
}
# The helper restarted, answering again; the firewall's state as a file.
restart_helper() {
	systemctl restart cairn-helper.service
	for _ in $(seq 60); do
		api "$base/api/v1/firewall" | json 'd["systemd"]' 2>/dev/null | grep_q True && return 0
		sleep 1
	done
	fail "the helper did not answer after its restart"
}
fwstate=/var/lib/cairn-helper/firewall/state.json
urlq() { python3 -c 'import sys, urllib.parse; print(urllib.parse.quote(sys.argv[1], safe=""))' "$1"; }

# Intrusion prevention in the panel (P2 G2): a fresh install has it on
# (install.sh), its service running and its table loaded; the panel's
# guard module reads it (GET /api/v1/guard), the overview has its row and
# the journal a group for its unit. A manual ban of a documentation
# address shows in the status and is audited; the unban lifts it. (The
# daemon itself, real attacks and the exemption are test/vm/guard.sh's.)
# Polled: whatever flushed the ruleset last (the install's firewall, the
# restart of nftables.service above, a distribution's own firewall
# service), the daemon has its table back within its 10 s check.
for _ in $(seq 40); do
	g=$(api "$base/api/v1/guard")
	printf '%s\n' "$g" | json 'd["configured"] and d["enabled"] and d["running"] and d["daemon"]["table"]' | grep_q True && break
	sleep 1
done
printf '%s\n' "$g" | json 'd["configured"] and d["enabled"] and d["running"] and d["daemon"]["table"]' | grep_q True ||
	fail "intrusion prevention after the install: $g"
nft list table inet cairn_guard >/dev/null 2>&1 || fail "the guard's table is not loaded"
api "$base/api/v1/overview" | grep_q '"code":"guard.on"' || fail "the overview has no intrusion prevention row: $(api "$base/api/v1/overview")"
api "$base/api/v1/logs/units" | json '[g["units"] for g in d["groups"] if g["id"] == "security"][0]' | grep_q cairn-guard.service ||
	fail "no security group in the journal: $(api "$base/api/v1/logs/units")"
elevate
r=$(api -X POST "$base/api/v1/guard/ban" -d '{"address":"203.0.113.250","seconds":600}')
printf '%s\n' "$r" | json 'd["bans"][0]["key"]' | grep_q '^203.0.113.250/32$' || fail "a manual ban: $r"
nft list set inet cairn_guard all4 | grep_q 203.0.113.250 || fail "the manual ban is not in the table: $(nft list table inet cairn_guard)"
api "$base/api/v1/guard" | json '[b["key"] for b in d["daemon"]["bans"]]' | grep_q 203.0.113.250 || fail "the ban is not in the status"
api "$base/api/v1/audit?action=guard.ban&limit=5" | grep_q '"address":"203.0.113.250"' || fail "the manual ban is not audited"
r=$(api -X POST "$base/api/v1/guard/unban" -d '{"address":"203.0.113.250"}')
printf '%s\n' "$r" | json 'len(d["bans"])' | grep_q '^1$' || fail "the unban: $r"
! nft list set inet cairn_guard all4 | grep_q 203.0.113.250 || fail "the unban left the address in the table"
step "intrusion prevention: on after the install (service running, table loaded), read by the panel, a row on the overview, a journal group; a manual ban of 203.0.113.250 in the table, the status and the audit log, lifted by an unban"

# The secret entry path. A fresh install sets a random one: without its
# cookie the pages and the API answer a 404 that does not give the
# panel away; the path sets the cookie and sends the browser on to "/". An
# API token passes without it, a wrong or revoked one gets the same 404.
# Changing the path takes a step-up and turns every older cookie away at
# once; neither the audit nor the journal holds a path. The cookie lets its
# browser in for entry_hours (12 unless set) from the visit or a sign-in;
# ordinary requests do not renew it, a WebSocket handshake at the path gets
# the 404, and the hours change with a step-up or from the command line.
# The command line shows the address, sets a new path or none, and
# cairn-web follows the configuration within seconds, without a restart.
# The checks end behind a new path, with the jar's cookie for it, for the
# rest of the script.
seen=""
# hidden CURL-ARGS...: without the entry's cookie the answer of the
# default style (security.unentered_response): nginx's 404 page (not JSON,
# no word of Cairn), "Server: nginx" and none of the panel's headers, no
# cookie; what came is in $seen.
hidden() {
	local r
	r=$(curl -sk -D /root/gate-hidden.h -o /root/gate.out -w '%{http_code} %{content_type}' "$@" || true)
	seen="$r: $(head -c 200 /root/gate.out) [$(tr -d '\r' </root/gate-hidden.h 2>/dev/null | tr '\n' ' ')]"
	[ "$r" = "404 text/html" ] || return 1
	! grep -qi cairn /root/gate.out && grep -q '<hr><center>nginx</center>' /root/gate.out &&
		! python3 -c 'import json, sys; json.load(open(sys.argv[1]))' /root/gate.out 2>/dev/null &&
		tr -d '\r' </root/gate-hidden.h | grep -qix 'server: nginx' &&
		! tr -d '\r' </root/gate-hidden.h | grep -qiE '^(content-security-policy|strict-transport-security|x-frame-options|referrer-policy|cross-origin-opener-policy|permissions-policy|x-content-type-options|set-cookie|cache-control):'
}
# let_in PATH JAR: PATH answers 303 to "/" and sets the entry's cookie in
# JAR (made anew), with which the API answers; what came is in $seen.
let_in() {
	local r
	rm -f "$2"
	r=$(curl -sk -c "$2" -D /root/gate.h -o /dev/null -w '%{http_code} %{redirect_url}' "$base/$1" || true)
	seen="/$1: $r"
	case "$r" in "303 "*/) ;; *) return 1 ;; esac
	grep -qs cairn_entry "$2" || return 1
	r=$(curl -sk -b "$2" -o /root/gate.out -w '%{http_code}' "$base/api/v1/meta" || true)
	seen="$seen; then /api/v1/meta: $r $(head -c 200 /root/gate.out)"
	[ "$r" = 200 ] && grep_q '"version":"' /root/gate.out
}
# within CHECK...: CHECK holds within 15 seconds (cairn-web reads the
# changed configuration by itself); the seconds it took in $took.
within() {
	local t0
	t0=$(date +%s)
	until "$@"; do
		[ $(($(date +%s) - t0)) -lt 15 ] || return 1
		sleep 0.5
	done
	took=$(($(date +%s) - t0))
}
cookie() { awk -F'\t' '$6 == "__Host-cairn_entry" {print $7}' "$1" 2>/dev/null || true; }
# set_entry HEADERS: the entry cookie an answer set (curl -D), if any.
set_entry() { tr -d '\r' <"$1" | grep -i '^set-cookie: *__Host-cairn_entry=' || true; }
# max_age SECONDS [HEADERS]: the answer set the entry cookie for SECONDS.
max_age() { set_entry "${2:-/root/gate.h}" | grep -qi -- "; *Max-Age=$1\(;\|\$\)"; }
entry_hours_conf() { sed -n 's/^entry_hours = \([0-9]*\)$/\1/p' /etc/cairn/config.toml; }
bearer() { curl -sk -o /root/gate.out -w '%{http_code}' -H "Authorization: Bearer $1" "$base/api/v1/system/overview" || true; }
first=$entry
printf '%s\n' "$first" | grep_q -xE '[abcdefghjkmnpqrstuvwxyz23456789]{12}' || fail "the entry of a fresh install: '$first'"
[ "$(entry_hours_conf)" = 12 ] || fail "the entry hours of a fresh install: $(grep -n entry_hours /etc/cairn/config.toml)"
for p in / /login /api/v1/meta /api/v1/auth/me; do
	hidden "$base$p" || fail "$p without the entry's cookie: $seen"
done
let_in "$first" /root/gate-jar || fail "the entry: $seen"
sc=$(tr -d '\r' </root/gate.h | grep -i '^set-cookie: *__Host-cairn_entry=' || true)
for a in 'Path=/' HttpOnly Secure 'SameSite=Lax' 'Max-Age=43200'; do
	printf '%s\n' "$sc" | grep -qi -- "; *$a\(;\|\$\)" || fail "the entry's cookie without $a: $sc"
done
# An ordinary request does not give it anew; a WebSocket handshake at the
# path (HTTP/1.1, as browsers make it) gets the 404 and no cookie.
curl -sk -b /root/gate-jar -D /root/hours.h -o /dev/null "$base/api/v1/meta" || true
[ -z "$(set_entry /root/hours.h)" ] || fail "an ordinary request renewed the entry cookie: $(set_entry /root/hours.h)"
rm -f /root/ws-jar
hidden --http1.1 -c /root/ws-jar -H 'Connection: Upgrade' -H 'Upgrade: websocket' -H 'Sec-WebSocket-Version: 13' \
	-H 'Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==' "$base/$first" || fail "a WebSocket handshake at the entry: $seen"
! grep -qs cairn_entry /root/ws-jar || fail "a WebSocket handshake at the entry got the cookie"
rm -f /root/ws-jar
# The setup link brings its token through the entry.
r=$(curl -sk -o /dev/null -w '%{http_code} %{redirect_url}' "$base/$first?token=vm-kept" || true)
case "$r" in "303 "*"/?token=vm-kept") ;; *) fail "the entry with a query: $r, want 303 to /?token=vm-kept" ;; esac
r=$(api -X POST "$base/api/v1/me/tokens" -d '{"name":"vm entry","permissions":["system.read"],"expiresInDays":1}')
etok=$(printf '%s' "$r" | json 'd["token"]') || fail "API token: $r"
etid=$(printf '%s' "$r" | json 'd["info"]["id"]')
[ "$(bearer "$etok")" = 200 ] || fail "an API token without the entry's cookie: $(head -c 200 /root/gate.out)"
hidden -H "Authorization: Bearer ${etok}x" "$base/api/v1/system/overview" || fail "a wrong API token: $seen"
hidden -H "Authorization: Bearer vm-not-a-token" "$base/api/v1/system/overview" || fail "a made-up API token: $seen"
hidden -H "Authorization: Bearer $etok" "$base/" || fail "an API token outside the API: $seen"
# Without a step-up: a session of its own, signed in only (through the
# entry: the sign-in gives its cookie anew, for the hours set).
jar0=$jar
jar=/root/jar-plain
rm -f "$jar" "$jar.key"
req -D /root/hours.h -X POST "$base/api/v1/auth/login" -d "{\"username\":\"admin\",\"password\":\"$pw\"}" | keep_key | grep_q '"username":"admin"' || { jar=$jar0; fail "login without a step-up"; }
code=$(req -o /root/gate.out -w '%{http_code}' -X PUT "$base/api/v1/settings/entry" -d '{"entry":"vmentry-plain"}')
hcode=$(req -o /root/gate-hours.out -w '%{http_code}' -X PUT "$base/api/v1/settings/entry-hours" -d '{"hours":5}')
jar=$jar0
rm -f /root/jar-plain /root/jar-plain.key
max_age 43200 /root/hours.h || fail "the sign-in did not give the entry cookie anew: $(set_entry /root/hours.h)"
[ "$code" = 403 ] && grep_q '"auth.step_up_required"' /root/gate.out || fail "changing the entry without a step-up: $code $(cat /root/gate.out)"
[ "$hcode" = 403 ] && grep_q '"auth.step_up_required"' /root/gate-hours.out || fail "changing the entry hours without a step-up: $hcode $(cat /root/gate-hours.out)"
rm -f /root/gate-hours.out
# Bad values: the format (6-64 of A-Z a-z 0-9 _ -) or a page's name in any
# case; "API" is both, either rule will do.
for spec in ab:entry 'has space:entry' settings:entry_reserved Messages:entry_reserved API:any; do
	v=${spec%:*} want=${spec##*:}
	code=$(api -o /root/gate.out -w '%{http_code}' -X PUT "$base/api/v1/settings/entry" -d "{\"entry\":\"$v\"}")
	got=$(json 'd["error"]["code"] + " " + d["error"]["params"]["field"] + " " + d["error"]["params"]["rule"]' </root/gate.out 2>/dev/null || true)
	[ "$want" != any ] || got="${got% *} any"
	[ "$code $got" = "400 validation.invalid entry $want" ] || fail "the entry '$v': $code $(cat /root/gate.out)"
done
[ "$(entry_conf)" = "$first" ] || fail "a refused change reached the configuration"
# With a step-up: the answer brings the new path's cookie, and the old
# path and cookie are turned away at once.
elevate
cp "$jar" /root/jar-old
new=vmentry-Gate_9x
code=$(api -o /root/gate.out -w '%{http_code}' -X PUT "$base/api/v1/settings/entry" -d "{\"entry\":\"$new\"}")
[ "$code" = 200 ] && [ "$(json 'd["entry"]' </root/gate.out)" = "$new" ] || fail "changing the entry: $code $(cat /root/gate.out)"
[ -n "$(cookie "$jar")" ] && [ "$(cookie "$jar")" != "$(cookie /root/jar-old)" ] || fail "the change did not set a new cookie in the jar"
hidden "$base/$first" || fail "the old path after the change: $seen"
hidden -b /root/jar-old "$base/api/v1/meta" || fail "the old cookie after the change: $seen"
entry=$new
[ "$(req -o /root/gate.out -w '%{http_code}' "$base/api/v1/meta")" = 200 ] || fail "the new cookie from the change: $(head -c 200 /root/gate.out)"
[ "$(api "$base/api/v1/settings/entry" | json 'd["entry"]')" = "$new" ] || fail "the entry setting: $(api "$base/api/v1/settings/entry")"
[ "$(entry_conf)" = "$new" ] || fail "the configuration after the change: '$(entry_conf)'"
api "$base/api/v1/audit?action=settings.entry&limit=20" >/root/audit-entry.json
python3 -c '
import json, sys
e = json.load(open(sys.argv[1]))["entries"]
sys.exit(0 if any(x["action"] == "settings.entry" and x["result"] == "ok" and x["params"] == {"enabled": True} for x in e) else 1)' /root/audit-entry.json ||
	fail "the change is not audited as settings.entry {enabled: true}: $(cat /root/audit-entry.json)"
! grep -F -e "$first" -e "$new" /root/audit-entry.json >/dev/null || fail "the audit holds an entry path: $(cat /root/audit-entry.json)"
[ "$(bearer "$etok")" = 200 ] || fail "the API token after the change: $(head -c 200 /root/gate.out)"
api -X DELETE "$base/api/v1/me/tokens/$etid" >/dev/null
hidden -H "Authorization: Bearer $etok" "$base/api/v1/system/overview" || fail "a revoked API token: $seen"
# The hours: out of range refused; 2 written by the helper (the path
# kept), audited without the path, in force at once: the answer brings
# this browser a cookie for 2 hours, and so does the path from now on.
[ "$(api "$base/api/v1/settings/entry" | json 'd["hours"]')" = 12 ] || fail "the entry hours: $(api "$base/api/v1/settings/entry")"
for h in 0 -1 721; do
	code=$(api -o /root/gate.out -w '%{http_code}' -X PUT "$base/api/v1/settings/entry-hours" -d "{\"hours\":$h}")
	got=$(json 'd["error"]["code"] + " " + d["error"]["params"]["field"] + " " + d["error"]["params"]["rule"]' </root/gate.out 2>/dev/null || true)
	[ "$code $got" = "400 validation.invalid hours range" ] || fail "the entry hours $h: $code $(cat /root/gate.out)"
done
[ "$(entry_hours_conf)" = 12 ] || fail "a refused value reached the configuration: $(grep -n entry_hours /etc/cairn/config.toml)"
code=$(api -D /root/hours.h -o /root/gate.out -w '%{http_code}' -X PUT "$base/api/v1/settings/entry-hours" -d '{"hours":2}')
[ "$code" = 200 ] && [ "$(json 'd["hours"]' </root/gate.out)" = 2 ] || fail "changing the entry hours: $code $(cat /root/gate.out)"
max_age 7200 /root/hours.h || fail "the change did not bring a cookie for 2 hours: $(set_entry /root/hours.h)"
[ "$(entry_hours_conf)" = 2 ] && [ "$(entry_conf)" = "$new" ] || fail "the configuration after the hours: $(grep -n entry /etc/cairn/config.toml)"
[ "$(api "$base/api/v1/settings/entry" | json 'd["hours"]')" = 2 ] || fail "the entry hours after the change: $(api "$base/api/v1/settings/entry")"
let_in "$new" /root/gate-jar && max_age 7200 || fail "the entry after the hours changed: $seen $(set_entry /root/gate.h)"
api "$base/api/v1/audit?action=settings.entry_hours&limit=20" >/root/audit-entry.json
python3 -c '
import json, sys
e = json.load(open(sys.argv[1]))["entries"]
sys.exit(0 if any(x["action"] == "settings.entry_hours" and x["result"] == "ok" and x["params"] == {"hours": 2} for x in e) else 1)' /root/audit-entry.json ||
	fail "the hours are not audited as settings.entry_hours {hours: 2}: $(cat /root/audit-entry.json)"
! grep -F -e "$first" -e "$new" /root/audit-entry.json >/dev/null || fail "the audit holds an entry path: $(cat /root/audit-entry.json)"
# The command line.
cairn panel-url -lang en >/root/panel-url.txt 2>&1 || fail "cairn panel-url: $(cat /root/panel-url.txt)"
grep_q -E "https://[^ ]+:$port/$new\$" /root/panel-url.txt || fail "cairn panel-url: $(cat /root/panel-url.txt)"
grep_q "keeps access for 2 hours" /root/panel-url.txt || fail "cairn panel-url does not tell the hours: $(cat /root/panel-url.txt)"
# The hours from the command line: out of range refused, 12 again through
# the helper, audited (source cli), and followed by cairn-web.
! cairn entry-hours -hours 0 >/root/entry-hours.txt 2>&1 || fail "cairn entry-hours -hours 0 succeeded: $(cat /root/entry-hours.txt)"
[ "$(entry_hours_conf)" = 2 ] || fail "a refused value reached the configuration: $(grep -n entry_hours /etc/cairn/config.toml)"
cairn entry-hours -hours 12 >/root/entry-hours.txt 2>&1 || fail "cairn entry-hours: $(cat /root/entry-hours.txt)"
[ "$(entry_hours_conf)" = 12 ] && [ "$(entry_conf)" = "$new" ] || fail "the configuration after cairn entry-hours: $(grep -n entry /etc/cairn/config.toml)"
api "$base/api/v1/audit?action=settings.entry_hours&limit=20" | python3 -c '
import json, sys
e = json.load(sys.stdin)["entries"]
sys.exit(0 if any(x["source"] == "cli" and x["result"] == "ok" and x["params"] == {"hours": 12} for x in e) else 1)' ||
	fail "cairn entry-hours is not audited: $(api "$base/api/v1/audit?action=settings.entry_hours&limit=20")"
hours_followed() { let_in "$new" /root/gate-jar && max_age 43200; }
within hours_followed || fail "cairn-web did not follow cairn entry-hours within 15 s: $seen $(set_entry /root/gate.h)"
t0=$took
cairn reset-entry >/root/reset-entry.txt 2>&1 || fail "cairn reset-entry: $(cat /root/reset-entry.txt)"
e2=$(entry_conf)
[ -n "$e2" ] && [ "$e2" != "$new" ] || fail "cairn reset-entry wrote '$e2'"
grep_q -F "/$e2" /root/reset-entry.txt || fail "cairn reset-entry did not print the new address: $(cat /root/reset-entry.txt)"
moved() { hidden "$base/$1" && let_in "$2" /root/gate-jar; }
within moved "$new" "$e2" || fail "cairn-web did not follow cairn reset-entry within 15 s: $seen"
t1=$took
cairn reset-entry --off >/root/reset-entry.txt 2>&1 || fail "cairn reset-entry --off: $(cat /root/reset-entry.txt)"
[ -z "$(entry_conf)" ] || fail "cairn reset-entry --off left '$(entry_conf)'"
open_meta() { [ "$(curl -sk -o /root/gate.out -w '%{http_code}' "$base/api/v1/meta" || true)" = 200 ]; }
within open_meta || fail "the API without a cookie 15 s after cairn reset-entry --off: $(head -c 200 /root/gate.out)"
t2=$took
api "$base/api/v1/overview" | grep_q '"code":"panel.entry_off"' || fail "the overview does not warn of the panel without an entry: $(api "$base/api/v1/overview")"
# Behind a new path again. The jar's cookie is the path set before (the
# grep in enter would take it): the new path is visited with it.
cairn reset-entry >/root/reset-entry.txt 2>&1 || fail "cairn reset-entry after --off: $(cat /root/reset-entry.txt)"
entry=$(entry_conf)
[ -n "$entry" ] || fail "cairn reset-entry after --off set no entry"
gated() { hidden "$base/api/v1/meta" && let_in "$entry" /root/gate-jar; }
within gated || fail "cairn-web not behind the new entry 15 s after cairn reset-entry: $seen"
t3=$took
curl -sk -c "$jar" -b "$jar" -o /dev/null "$base/$entry" || true
[ "$(req -o /root/gate.out -w '%{http_code}' "$base/api/v1/auth/me")" = 200 ] || fail "the session behind the new entry: $(head -c 200 /root/gate.out)"
api "$base/api/v1/overview" | json '"panel.entry_off" not in [n["code"] for n in d.get("notices") or []]' | grep_q True ||
	fail "the overview still warns of the panel without an entry: $(api "$base/api/v1/overview")"
journalctl -u cairn-web -u cairn-helper --no-pager >/root/gate-journal.txt 2>&1 || true
! grep -F -e "$first" -e "$new" -e "$e2" -e "$entry" /root/gate-journal.txt >/dev/null ||
	fail "the journal holds an entry path: $(grep -F -e "$first" -e "$new" -e "$e2" -e "$entry" /root/gate-journal.txt | head -5)"
rm -f /root/gate-jar /root/jar-old /root/gate-journal.txt /root/hours.h /root/entry-hours.txt
step "secret entry: a fresh install's (12 characters, 12 hours); without its cookie /, /login and the API a 404 (an API token passes, a wrong, made-up or revoked one does not); the path: 303 to / (the query kept) with a __Host- cookie, HttpOnly, Secure, SameSite=Lax, Max-Age 12 h, given anew by a sign-in but not by other requests, none for a WebSocket handshake; changed only with a step-up (bad and reserved values refused), the old path and cookie turned away at once, audited without the path; the hours changed only with a step-up (out of range refused), the answer's and the path's cookie for 2 h, audited; cairn panel-url (with the hours), entry-hours (followed in ${t0}s), reset-entry (${t1}s), --off (${t2}s, the overview warns) and on again (${t3}s); no path in the journal"

# Entry probes and the guard behind a trusted proxy (plan P2 4.5, S3).
# The harness's address (10.0.2.2) is on the never-block list and every
# request here comes from this machine, so nothing can ban the harness:
# the clients are documentation addresses named by this machine as a
# trusted proxy (127.0.0.1, X-Forwarded-For). A burst of 25 requests to
# wrong paths writes "entry probe" lines with the client's address and
# nothing else, at most one a second; the panel tells the helper its
# trusted proxy, which the guard then never bans; a client banned by hand
# gets the unentered answer through the proxy on every path, the entry
# included, another client does not; the unban lets it in again.
r=$(api -o /root/s3.out -w '%{http_code}' -X PUT "$base/api/v1/settings/security" -d '{"values":{"security.trusted_proxies":["127.0.0.1"]}}')
[ "$r" = 200 ] || fail "trusting 127.0.0.1: $r $(head -c 300 /root/s3.out)"
since=$(date '+%Y-%m-%d %H:%M:%S')
t0=$(date +%s)
for i in $(seq 1 25); do
	curl -sk -o /dev/null -H 'X-Forwarded-For: 198.51.100.77' "$base/vm-probe-$i" || true
done
sleep 2
spent=$(($(date +%s) - t0))
journalctl -u cairn-web --since "$since" --no-pager -o cat >/root/s3-journal.txt 2>&1 || true
n=$(grep -c 'msg="entry probe" remote=198.51.100.77$' /root/s3-journal.txt || true)
[ "$n" -ge 1 ] && [ "$n" -le $((spent + 1)) ] || fail "entry probe lines for 25 requests in ${spent}s: $n: $(grep 'entry probe' /root/s3-journal.txt | tail -5)"
! grep -E 'entry probe.*(vm-probe|path=|user)' /root/s3-journal.txt >/dev/null || fail "an entry probe line holds more than the address: $(grep 'entry probe' /root/s3-journal.txt | head -3)"
! grep 'entry probe' /root/s3-journal.txt | grep -v 'remote=198.51.100.77$' >/dev/null || fail "entry probe lines of other addresses: $(grep 'entry probe' /root/s3-journal.txt | grep -v 198.51.100.77 | head -3)"
proxied() { api "$base/api/v1/guard" | json '[a["address"] for a in d["allow"] if a["from"] == "proxy"]' | grep_q "'127.0.0.1'"; }
within proxied || fail "the trusted proxy is not among the addresses never banned: $(api "$base/api/v1/guard" | json 'd["allow"]')"
r=$(api -X POST "$base/api/v1/guard/ban" -d '{"address":"198.51.100.78","seconds":600}')
printf '%s\n' "$r" | json 'd["bans"][0]["key"]' | grep_q '^198.51.100.78/32$' || fail "a manual ban of 198.51.100.78: $r"
# The status the page reads brings the ban to the panel's own enforcement.
api "$base/api/v1/guard" >/dev/null
for p in "$entry" api/v1/meta login; do
	hidden -H 'X-Forwarded-For: 198.51.100.78' "$base/$p" || fail "a banned client behind the proxy at /$p: $seen"
done
r=$(api -X POST "$base/api/v1/me/tokens" -d '{"name":"vm s3","permissions":["system.read"],"expiresInDays":1}')
s3tok=$(printf '%s' "$r" | json 'd["token"]') && s3tid=$(printf '%s' "$r" | json 'd["info"]["id"]') || fail "API token: $r"
[ "$(curl -sk -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $s3tok" -H 'X-Forwarded-For: 198.51.100.79' "$base/api/v1/system/overview")" = 200 ] ||
	fail "the token from a client that is not banned"
hidden -H 'X-Forwarded-For: 198.51.100.78' -H "Authorization: Bearer $s3tok" "$base/api/v1/system/overview" ||
	fail "a banned client behind the proxy with a valid token: $seen"
api -X DELETE "$base/api/v1/me/tokens/$s3tid" >/dev/null
[ "$(curl -sk -o /dev/null -w '%{http_code}' -H 'X-Forwarded-For: 198.51.100.79' "$base/$entry")" = 303 ] || fail "another client behind the proxy was refused"
api -X POST "$base/api/v1/guard/unban" -d '{"address":"198.51.100.78"}' >/dev/null
[ "$(curl -sk -o /dev/null -w '%{http_code}' -H 'X-Forwarded-For: 198.51.100.78' "$base/$entry")" = 303 ] || fail "the unbanned client is still refused"
r=$(api -o /root/s3.out -w '%{http_code}' -X PUT "$base/api/v1/settings/security" -d '{"values":{"security.trusted_proxies":null}}')
[ "$r" = 200 ] || fail "trusting no proxy again: $r $(head -c 300 /root/s3.out)"
rm -f /root/s3.out /root/s3-journal.txt
step "entry probes: 25 wrong paths in ${spent}s wrote $n line(s) of the client's address only; behind a trusted proxy (never banned) a client banned by hand gets the 404 on every path (the entry, a valid token), another does not, the unban lets it in"

# The answer without the entry is a security setting
# (security.unentered_response, settings > Security), followed from the
# next request on without a restart: nginx's 404 by default, byte for byte
# but the date (HTTP/1.1, the connection closed after it), the same over
# HTTP/2 (curl's default) with the names in lower case; "plain" Go's own
# 404 text, byte for byte too (HEAD: the head alone); "close" nothing
# (HTTP/1.1 closed, HTTP/2 reset). Past the entry the panel keeps its
# headers. Plain HTTP to the panel's port is
# closed without a byte, and the self-signed certificate of this fresh
# install covers the host name alone (no localhost, no loopback address).
# unentered STYLE REQUEST: the panel's answer to REQUEST (\r\n written
# out) over TLS (HTTP/1.1) is that of STYLE; "ok", or what came. For
# plain, the request asks to close the connection (Go keeps it open).
unentered() {
	python3 -c '
import codecs, re, socket, ssl, sys
style, req = sys.argv[1], codecs.decode(sys.argv[2], "unicode_escape")
if style == "plain":
    first, rest = req.split("\r\n", 1)
    req = first + "\r\nConnection: close\r\n" + rest
ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
ctx.check_hostname = False
ctx.verify_mode = ssl.CERT_NONE
ctx.set_alpn_protocols(["http/1.1"])
s = ctx.wrap_socket(socket.create_connection(("127.0.0.1", int(sys.argv[3])), timeout=10))
s.sendall(req.encode())
out = b""
try:
    while True:
        b = s.recv(65536)
        if not b:
            break
        out += b
except (ConnectionError, ssl.SSLError):
    pass
out = re.sub(rb"\r\nDate: (Mon|Tue|Wed|Thu|Fri|Sat|Sun), \d\d [A-Z][a-z]{2} \d{4} \d\d:\d\d:\d\d GMT\r\n", b"\r\nDate: *\r\n", out)
page = (b"<html>\r\n<head><title>404 Not Found</title></head>\r\n<body>\r\n"
        b"<center><h1>404 Not Found</h1></center>\r\n<hr><center>nginx</center>\r\n</body>\r\n</html>\r\n")
head = (b"HTTP/1.1 404 Not Found\r\nServer: nginx\r\nDate: *\r\nContent-Type: text/html\r\n"
        b"Content-Length: 146\r\nConnection: close\r\n\r\n")
# Go writes the plain answer: its headers in its own order, Content-Length
# also for HEAD (the head of the GET answer, as with nginx), "Connection:
# close" because the request asked (internal/entry/unentered_test.go,
# TestUnenteredOverHTTP1, pins the same bytes).
plain = (b"HTTP/1.1 404 Not Found\r\nCache-Control: no-store\r\nContent-Type: text/plain; charset=utf-8\r\n"
         b"Date: *\r\nContent-Length: 19\r\nConnection: close\r\n\r\n")
head_only = req.startswith("HEAD ")
want = {"nginx": head + (b"" if head_only else page), "plain": plain + (b"" if head_only else b"404 page not found\n"), "close": b""}[style]
print("ok" if out == want else repr(out))
' "$1" "$2" "$port"
}
set_unentered() {
	elevate
	[ "$(api -o /root/un.out -w '%{http_code}' -X PUT "$base/api/v1/settings/security" -d "{\"values\":{\"security.unentered_response\":$1}}")" = 200 ] ||
		fail "setting the answer without the entry to $1: $(cat /root/un.out)"
}
# The loop below sends a refused API token once per style.
forget_failures
asks="GET / HTTP/1.1\r\nHost: x\r\n\r\n|HEAD /login HTTP/1.1\r\nHost: x\r\n\r\n|POST /api/v1/auth/login HTTP/1.1\r\nHost: x\r\nContent-Length: 2\r\n\r\n{}|GET /api/v1/system/overview HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer vm-not-a-token\r\n\r\n|GET /assets/index.js HTTP/1.1\r\nHost: x\r\n\r\n"
IFS='|' read -r -a asks <<<"$asks"
for style in nginx plain close; do
	[ "$style" = nginx ] || set_unentered "\"$style\""
	for ask in "${asks[@]}"; do
		got=$(unentered "$style" "$ask")
		[ "$got" = ok ] || fail "$style answer to ${ask%%\\r*}: $got"
	done
done
# HTTP/2 (curl's default with ALPN): "close" resets the stream, nothing
# comes; the panel past the entry answers with its headers.
rc=0
rm -f /root/un.out
out=$(curl -sk --http2 -o /root/un.out -w '%{http_code}' "$base/" 2>&1) || rc=$?
[ "$rc" -ne 0 ] && [ ! -s /root/un.out ] || fail "close over HTTP/2: rc $rc, $out $(head -c 200 /root/un.out)"
code=$(api -D /root/un.h -o /dev/null -w '%{http_code}' "$base/api/v1/auth/me")
[ "$code" = 200 ] && tr -d '\r' </root/un.h | grep -qi '^content-security-policy:' && tr -d '\r' </root/un.h | grep -qi '^strict-transport-security:' ||
	fail "the panel past the entry without its headers: $code $(cat /root/un.h)"
set_unentered null
hidden --http2 "$base/api/v1/meta" || fail "the default again, over HTTP/2: $seen"
hidden --http1.1 "$base/api/v1/meta" || fail "the default again, over HTTP/1.1: $seen"
# Plain HTTP to the TLS port: no byte, the connection closed (curl: "Empty
# reply from server").
rc=0
rm -f /root/un.out
curl -s -m 10 -o /root/un.out "http://127.0.0.1:$port/" || rc=$?
[ "$rc" = 52 ] && [ ! -s /root/un.out ] || fail "plain HTTP to the panel's port: rc $rc, $(head -c 200 /root/un.out)"
san=$(timeout 30 openssl s_client -connect "127.0.0.1:$port" </dev/null 2>/dev/null | openssl x509 -noout -ext subjectAltName 2>/dev/null | tr -d ' ' | tail -n +2)
# Only the name the certificate was made for, here the host name. A host
# called localhost (some cloud images) is the one name that also covers the
# loopback addresses: it is the address of a panel reached through a tunnel.
want="DNS:$(hostname | tr '[:upper:]' '[:lower:]')"
[ "$want" != DNS:localhost ] || want="DNS:localhost,IPAddress:127.0.0.1,IPAddress:0:0:0:0:0:0:0:1"
[ "$san" = "$want" ] || fail "the self-signed certificate's names: '$san', want '$want' (host $(hostname))"
rm -f /root/un.out /root/un.h
step "the answer without the entry: nginx's 404 byte for byte by default (GET, HEAD, POST, an invalid token, an asset), Go's 404 text byte for byte with plain (HEAD the head alone), nothing with close (HTTP/2 reset), each at once without a restart, back to the default; the panel past the entry keeps its headers; plain HTTP to the port closed without a byte; the self-signed certificate covers the host name alone ($san)"

forget_failures
# Basic Auth behind the entry: turned on through the API with a step-up
# (the helper writes the user name and an argon2id hash, never the
# password; the answer brings this jar its cookie). A browser past the
# entry is asked (401, WWW-Authenticate with a realm that names nothing),
# one without the entry's cookie still gets the 404 and no
# WWW-Authenticate; wrong credentials are asked again and logged for
# fail2ban, the right ones pass with a cookie of their own. An API token
# passes without them, and so do the update's health check's requests
# (the entry, then the metadata over the loopback), and nothing else on
# the loopback. cairn basic-auth tells it, cairn panel-url mentions it,
# cairn basic-auth off turns it off (audited, source cli) and cairn-web
# follows within seconds. Neither the password nor the hash reach the
# journal or the audit log.
basic_user=vm-gate basic_pw=vm-basic-password-1
basic_conf() { sed -n "s/^basic_auth_$1 = [\"']\(.*\)[\"']\$/\1/p" /etc/cairn/config.toml; }
# asked CURL-ARGS...: Basic Auth's 401; what came is in $seen.
asked() {
	local r
	r=$(curl -sk -D /root/basic.h -o /root/basic.out -w '%{http_code}' "$@" || true)
	seen="$r: $(head -c 200 /root/basic.out)"
	[ "$r" = 401 ] && [ "$(cat /root/basic.out)" = "401 Unauthorized" ] &&
		tr -d '\r' </root/basic.h | grep_q -ix 'www-authenticate: Basic realm="Restricted", charset="UTF-8"'
}
elevate
code=$(api -D /root/basic.h -o /root/basic.out -w '%{http_code}' -X PUT "$base/api/v1/settings/basic-auth" -d "{\"username\":\"$basic_user\",\"password\":\"$basic_pw\"}")
[ "$code" = 200 ] && [ "$(json 'd["enabled"] and d["username"]' </root/basic.out)" = "$basic_user" ] || fail "turning Basic Auth on: $code $(cat /root/basic.out)"
undo="cairn basic-auth off"
sc=$(tr -d '\r' </root/basic.h | grep -i '^set-cookie: *__Host-cairn_basic=' || true)
for a in 'Path=/' HttpOnly Secure 'SameSite=Lax' 'Max-Age=43200'; do
	printf '%s\n' "$sc" | grep -qi -- "; *$a\(;\|\$\)" || fail "Basic Auth's cookie without $a: $sc"
done
[ "$(basic_conf user)" = "$basic_user" ] || fail "the configuration's user name: $(grep -n basic_auth /etc/cairn/config.toml)"
basic_conf hash | grep_q '^\$argon2id\$' || fail "the configuration's hash: $(grep -c basic_auth_hash /etc/cairn/config.toml) line(s)"
! grep -qF "$basic_pw" /etc/cairn/config.toml || fail "the configuration holds the Basic Auth password"
[ "$(req -o /root/basic.out -w '%{http_code}' "$base/api/v1/auth/me")" = 200 ] || fail "this jar after turning Basic Auth on: $(head -c 200 /root/basic.out)"
rm -f /root/basic-jar
curl -sk -c /root/basic-jar -o /dev/null "$base/$entry" || true
for p in / /login /api/v1/auth/me /api/v1/settings; do
	asked -b /root/basic-jar "$base$p" || fail "$p past the entry without Basic Auth: $seen"
done
! grep -qi cairn /root/basic.out /root/basic.h || fail "Basic Auth's answer names the panel: $(cat /root/basic.h /root/basic.out)"
hidden "$base/" || fail "/ without the entry's cookie, Basic Auth on: $seen"
hidden -u "$basic_user:$basic_pw" "$base/api/v1/auth/me" || fail "the credentials without the entry's cookie: $seen"
! curl -sk -D - -o /dev/null "$base/login" | grep_q -i '^www-authenticate' || fail "a WWW-Authenticate header without the entry's cookie"
asked -b /root/basic-jar -u "$basic_user:not-the-password" "$base/" || fail "a wrong Basic Auth password: $seen"
r=$(curl -sk -b /root/basic-jar -c /root/basic-jar -u "$basic_user:$basic_pw" -o /dev/null -w '%{http_code}' "$base/" || true)
[ "$r" = 200 ] && grep -qs cairn_basic /root/basic-jar || fail "the right Basic Auth credentials: $r"
[ "$(curl -sk -b /root/basic-jar -o /dev/null -w '%{http_code}' "$base/login" || true)" = 200 ] || fail "Basic Auth's cookie alone"
journalctl -u cairn-web --no-pager >/root/basic-journal.txt 2>&1 || true
grep_q "msg=\"sign-in failed\" remote=127.0.0.1 reason=basic user=$basic_user" /root/basic-journal.txt ||
	fail "no fail2ban line for the wrong Basic Auth password: $(grep 'sign-in failed' /root/basic-journal.txt | tail -3)"
r=$(api -X POST "$base/api/v1/me/tokens" -d '{"name":"vm basic","permissions":["system.read"],"expiresInDays":1}')
btok=$(printf '%s' "$r" | json 'd["token"]') || fail "API token: $r"
btid=$(printf '%s' "$r" | json 'd["info"]["id"]')
[ "$(bearer "$btok")" = 200 ] || fail "an API token with Basic Auth on, no cookie: $(head -c 200 /root/gate.out)"
rm -f /root/basic-entry-jar
curl -sk -c /root/basic-entry-jar -o /dev/null "$base/$entry" || true
[ "$(curl -sk -b /root/basic-entry-jar -o /root/gate.out -w '%{http_code}' -H "Authorization: Bearer $btok" "$base/api/v1/system/overview" || true)" = 200 ] ||
	fail "an API token with Basic Auth on, the entry's cookie: $(head -c 200 /root/gate.out)"
api -X DELETE "$base/api/v1/me/tokens/$btid" >/dev/null
# The update's health check, as the helper makes it: a new jar, the entry
# (its redirect not followed), then the metadata over the loopback, under
# the probe's own User-Agent. Only that exact request passes Basic Auth:
# the same one under another User-Agent, or with a proxy's header (a
# reverse proxy on this host reaches the panel over the loopback too), is
# asked for the credentials.
rm -f /root/probe-jar
r=$(curl -sk -c /root/probe-jar -o /dev/null -w '%{http_code}' "https://127.0.0.1:$port/$entry" || true)
[ "$r" = 303 ] || fail "the health check's entry with Basic Auth on: $r"
r=$(curl -sk -A cairn-update-check -b /root/probe-jar -o /root/basic.out -w '%{http_code}' "https://127.0.0.1:$port/api/v1/meta" || true)
[ "$r" = 200 ] && grep_q '"version":"' /root/basic.out || fail "the health check's metadata with Basic Auth on: $r $(head -c 200 /root/basic.out)"
asked -b /root/probe-jar "https://127.0.0.1:$port/api/v1/meta" || fail "the metadata over the loopback without the probe's User-Agent: $seen"
asked -A cairn-update-check -b /root/probe-jar -H 'X-Forwarded-For: 203.0.113.7' "https://127.0.0.1:$port/api/v1/meta" ||
	fail "the metadata over the loopback with a proxy's header: $seen"
asked -b /root/probe-jar "https://127.0.0.1:$port/api/v1/auth/me" || fail "the loopback beyond the metadata: $seen"
asked -b /root/probe-jar -X POST "https://127.0.0.1:$port/api/v1/meta" || fail "a POST of the metadata over the loopback: $seen"
# The command line.
cairn basic-auth -lang en >/root/basic-auth.txt 2>&1 || fail "cairn basic-auth: $(cat /root/basic-auth.txt)"
grep_q "Basic Auth is on" /root/basic-auth.txt && grep_q -F "$basic_user" /root/basic-auth.txt || fail "cairn basic-auth: $(cat /root/basic-auth.txt)"
cairn panel-url -lang en >/root/panel-url.txt 2>&1 || fail "cairn panel-url: $(cat /root/panel-url.txt)"
grep_q "cairn basic-auth off" /root/panel-url.txt || fail "cairn panel-url does not mention Basic Auth: $(cat /root/panel-url.txt)"
! cairn basic-auth on >/root/basic-auth.txt 2>&1 || fail "cairn basic-auth on succeeded: $(cat /root/basic-auth.txt)"
cairn basic-auth off -lang en >/root/basic-auth.txt 2>&1 || fail "cairn basic-auth off: $(cat /root/basic-auth.txt)"
grep_q "Basic Auth is off" /root/basic-auth.txt || fail "cairn basic-auth off: $(cat /root/basic-auth.txt)"
! grep_q basic_auth /etc/cairn/config.toml || fail "cairn basic-auth off left $(grep -n basic_auth /etc/cairn/config.toml | cut -c1-40)"
[ "$(entry_conf)" = "$entry" ] || fail "cairn basic-auth off changed the entry"
undo=""
basic_off() {
	rm -f /root/basic-jar
	curl -sk -c /root/basic-jar -o /dev/null "$base/$entry" || true
	[ "$(curl -sk -b /root/basic-jar -o /dev/null -w '%{http_code}' "$base/login" || true)" = 200 ]
}
within basic_off || fail "cairn-web still asks for Basic Auth 15 s after cairn basic-auth off"
t0=$took
cairn basic-auth -lang en | grep_q "Basic Auth is off" || fail "cairn basic-auth after off: $(cairn basic-auth -lang en 2>&1)"
api "$base/api/v1/audit?action=settings.basic_auth&limit=20" >/root/audit-basic.json
python3 -c '
import json, sys
e = json.load(open(sys.argv[1]))["entries"]
on = any(x["source"] == "web" and x["result"] == "ok" and x["params"] == {"enabled": True} for x in e)
off = any(x["source"] == "cli" and x["result"] == "ok" and x["params"] == {"enabled": False} for x in e)
sys.exit(0 if on and off else 1)' /root/audit-basic.json || fail "Basic Auth is not audited as settings.basic_auth: $(cat /root/audit-basic.json)"
! grep -F -e "$basic_user" -e "$basic_pw" -e argon2id /root/audit-basic.json >/dev/null || fail "the audit holds Basic Auth's credentials: $(cat /root/audit-basic.json)"
journalctl -u cairn-web -u cairn-helper --no-pager >/root/basic-journal.txt 2>&1 || true
! grep -F -e "$basic_pw" -e argon2id /root/basic-journal.txt >/dev/null || fail "the journal holds Basic Auth's password or hash"
rm -f /root/basic.h /root/basic.out /root/basic-jar /root/basic-entry-jar /root/probe-jar /root/basic-auth.txt /root/basic-journal.txt /root/audit-basic.json
step "Basic Auth: on with a step-up (a hash in the configuration, never the password; the answer's __Host- cookie, HttpOnly, Secure, SameSite=Lax, 12 h); past the entry /, /login and the API asked (401 with a realm that names nothing), without the entry's cookie still the 404 and no WWW-Authenticate; a wrong password asked again and logged for fail2ban, the right one passes with a cookie; an API token passes with and without the entry's cookie; the health check's entry and metadata over the loopback pass, nothing else there; cairn basic-auth and panel-url tell it, cairn basic-auth off turns it off (followed in ${t0}s), audited without the credentials; neither password nor hash in the journal"

# Firewall: a change is kept when confirmed over a new connection, and
# rolled back by its timer when not. Every time the panel applies the
# firewall's rules, intrusion prevention is asked to load its table again
# (what the backend starts may flush the ruleset): taken away by hand just
# before, the table is back within seconds, and not by the daemon's own
# check of it (which does not reload the configuration).
guard_table 40 || fail "the guard's table is not loaded before the firewall's changes"
nft delete table inet cairn_guard
t0=$(date +%s)
r=$(api -X POST "$base/api/v1/firewall/rules" -d '{"action":"allow","protocol":"tcp","ports":["8081"],"note":"vm"}')
pending=$(printf '%s' "$r" | json 'd["pending"]["id"]') || fail "rule: $r"
guard_table 3 || fail "the guard's table is not back within 3 s after a change of the firewall"
guard_reloaded "$t0" || fail "the guard was not asked to load its table again after a change of the firewall: $(journalctl -u cairn-guard.service --since "@$t0" --no-pager)"
systemctl list-timers --all | grep_q "cairn-fw-rollback-$pending" || fail "no rollback timer"
confirm "$pending"
rules | grep_q 8081 || fail "rule 8081 missing"
! systemctl list-timers --all | grep_q "cairn-fw-rollback-$pending" || fail "rollback timer left after the confirmation"
r=$(api -X POST "$base/api/v1/firewall/rules" -d '{"action":"allow","protocol":"tcp","ports":["8083"]}')
printf '%s' "$r" | json 'd["pending"]["id"]' >/dev/null || fail "rule 8083: $r"
rules | grep_q 8083 || fail "rule 8083 not applied"
sleep 70
api "$base/api/v1/firewall" | json 'd["pending"] is None and d["lastRollback"]["kind"] == "rule.add"' | grep_q True || fail "not rolled back: $(api "$base/api/v1/firewall")"
! rules | grep_q 8083 || fail "rule 8083 still there after the rollback"
api -X POST "$base/api/v1/firewall/addresses" -d '{"address":"127.0.0.1","action":"deny"}' | grep_q firewall.self_block || fail "own address blocked"
step "firewall: rule 8081 confirmed over a new connection; rule 8083 rolled back by its timer after 60 s; own address refused; the guard's table, deleted by hand, back within 3 s of the change (the helper asked)"

# A pending change that lost its timer (what a reboot leaves behind: the
# timer is a transient unit, the rules are on disk) is taken over by the
# unit that runs at boot: with time left it gets its timer back, past its
# time it is rolled back at once.
r=$(api -X POST "$base/api/v1/firewall/rules" -d '{"action":"allow","protocol":"tcp","ports":["8084"]}')
pending=$(printf '%s' "$r" | json 'd["pending"]["id"]') || fail "rule 8084: $r"
systemctl stop "cairn-fw-rollback-$pending.timer"
systemctl start cairn-firewall-recover.service
for _ in $(seq 20); do systemctl list-timers --all | grep_q "cairn-fw-rollback-$pending" && break; sleep 1; done
systemctl list-timers --all | grep_q "cairn-fw-rollback-$pending" || fail "the pending change did not get its timer back"
systemctl stop "cairn-fw-rollback-$pending.timer"
sleep 62
rules | grep_q 8084 || fail "rule 8084 went away although its timer was stopped"
api -X POST "$base/api/v1/firewall/rules" -d '{"action":"allow","protocol":"tcp","ports":["8087"]}' | grep_q '"firewall.pending"' || fail "a change was accepted while another is pending"
systemctl start cairn-firewall-recover.service
for _ in $(seq 60); do
	api "$base/api/v1/firewall" | json 'd["pending"] is None' | grep_q True && break
	sleep 1
done
api "$base/api/v1/firewall" | json "d[\"pending\"] is None and d[\"lastRollback\"][\"id\"] == \"$pending\"" | grep_q True ||
	fail "the expired change was not taken over: $(api "$base/api/v1/firewall")"
! rules | grep_q 8084 || fail "rule 8084 still there after the takeover"
step "firewall: a pending change without its timer got the timer back; past its time it was rolled back by cairn-firewall-recover.service"

# A rollback that fails is not recorded as done: the change stays pending
# with the failure, the overview shows it, and the next try ends it. The
# backend is made to fail by making its files immutable.
case "$backend" in
	nftables) locked="/etc/cairn-firewall" ;;
	ufw) locked="/etc/ufw/user.rules /etc/ufw/user6.rules" ;;
	firewalld) locked="/etc/firewalld/policies" ;;
esac
r=$(api -X POST "$base/api/v1/firewall/rules" -d '{"action":"allow","protocol":"tcp","ports":["8086"]}')
pending=$(printf '%s' "$r" | json 'd["pending"]["id"]') || fail "rule 8086: $r"
# shellcheck disable=SC2086 # a list of files
chattr +i $locked || fail "chattr +i $locked"
# shellcheck disable=SC2086
unlock() { chattr -i $locked; }
undo=unlock
r=$(api -X POST "$base/api/v1/firewall/rollback" -d "{\"id\":\"$pending\"}")
printf '%s' "$r" | grep_q '"firewall.rollback_failed"' || { unlock; fail "a rollback that cannot work answered: $r"; }
api "$base/api/v1/firewall" | json "d[\"pending\"][\"id\"] == \"$pending\" and d[\"pending\"][\"rollbackFailed\"][\"attempts\"] >= 1 and (d[\"lastRollback\"] or {}).get(\"id\") != \"$pending\"" |
	grep_q True || { unlock; fail "the failed rollback is not on record: $(api "$base/api/v1/firewall")"; }
rules | grep_q 8086 || { unlock; fail "rule 8086 is gone although its rollback failed"; }
# The overview gives each module 8 seconds, and under emulation firewalld
# takes about that long to tell its state: asked again while the firewall
# is listed as not having answered.
for _ in 1 2 3 4 5 6 7 8 9 10; do
	ov=$(api "$base/api/v1/overview")
	printf '%s' "$ov" | json '"firewall" in d["unavailable"]' | grep_q True || break
done
printf '%s' "$ov" | grep_q '"firewall.rollback_failed"' || { unlock; fail "the overview does not show the failed rollback: $ov"; }
unlock
undo=""
# (Its own timer may have got there first once the files could be written.)
api -X POST "$base/api/v1/firewall/rollback" -d "{\"id\":\"$pending\"}" | grep -E '^\{\}|"firewall.no_pending"' >/dev/null || fail "the second rollback: $(api "$base/api/v1/firewall")"
api "$base/api/v1/firewall" | json "d[\"pending\"] is None and d[\"lastRollback\"][\"id\"] == \"$pending\"" | grep_q True || fail "after the second rollback: $(api "$base/api/v1/firewall")"
! rules | grep_q 8086 || fail "rule 8086 still there after the second rollback"
step "firewall: a rollback that failed stayed pending with the failure on record (overview: firewall.rollback_failed); the retry rolled it back"

# The same failure left to the change's own timer, with a notification
# channel (ACC-045): a webhook to a receiver on this host that writes down
# every message, subscribed to the firewall's and SSH's events (the SSH
# login checks below use it too). Nobody rolls the change back this time:
# the timer tries three times, 10 and 30 seconds apart, and gives up with
# the unit failed and three attempts on record; the panel sends a critical
# firewall.rollback_failed. Once the files can be written again,
# cairn-firewall-recover.service (what runs at boot) rolls the change back,
# and firewall.rolled_back goes out.
hooklog=/root/hook.log
cat >/root/cairn-vm-hook.py <<'EOF'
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
nohup python3 /root/cairn-vm-hook.py 8095 "$hooklog" >/dev/null 2>&1 &
hookpid=$!
for _ in $(seq 30); do curl -s -o /dev/null --data-binary '{}' http://127.0.0.1:8095/ && break; sleep 0.5; done
: >"$hooklog"
r=$(api -X POST "$base/api/v1/notify/channels" -d '{"type":"webhook","name":"vm receiver","locale":"en","enabled":true,"events":["firewall.","ssh."],"minLevel":"info","config":{"url":"http://127.0.0.1:8095/"}}')
channel=$(printf '%s' "$r" | json 'd["channel"]["id"]') || fail "notification channel: $r"
code=$(api -o /root/notify-test.json -w '%{http_code}' -X POST "$base/api/v1/notify/channels/$channel/test")
[ "$code" = 204 ] || fail "test message: $code $(cat /root/notify-test.json)"
for _ in $(seq 20); do [ -s "$hooklog" ] && break; sleep 0.5; done
[ -s "$hooklog" ] || fail "the test message did not reach the receiver"
notified() { # event seconds [text]: a message for the event (with the text) reached the receiver
	for _ in $(seq "$2"); do
		grep -F "\"event\":\"$1\"" "$hooklog" | grep_q -F -- "${3:-}" && return 0
		sleep 1
	done
	return 1
}
levels() { api "$base/api/v1/notify/deliveries?limit=100" | json "' '.join(x['level'] for x in d['deliveries'] if x['event'] == '$1')"; }
r=$(api -X POST "$base/api/v1/firewall/rules" -d '{"action":"allow","protocol":"tcp","ports":["8092"]}')
pending=$(printf '%s' "$r" | json 'd["pending"]["id"]') || fail "rule 8092: $r"
# shellcheck disable=SC2086
chattr +i $locked || fail "chattr +i $locked"
undo=unlock
attempts=0
for _ in $(seq 240); do
	attempts=$(api "$base/api/v1/firewall" | json '((d["pending"] or {}).get("rollbackFailed") or {}).get("attempts", 0)' 2>/dev/null) || attempts=0
	[ "$attempts" -ge 3 ] && break
	sleep 1
done
[ "$attempts" = 3 ] || { unlock; fail "the timer's tries: $attempts attempts on record, want 3: $(api "$base/api/v1/firewall")"; }
for _ in $(seq 60); do systemctl is-active --quiet "cairn-fw-rollback-$pending.service" || break; sleep 1; done
journalctl -u "cairn-fw-rollback-$pending.service" -o short-unix --no-pager >/root/rollback-unit.log 2>&1 || true
[ "$(grep -c 'undoing a firewall change failed' /root/rollback-unit.log || true)" = 3 ] ||
	{ unlock; cat /root/rollback-unit.log >&2; fail "the rollback unit did not log three failed tries"; }
grep -E "Failed with result|status=1/FAILURE" /root/rollback-unit.log >/dev/null || { unlock; cat /root/rollback-unit.log >&2; fail "the rollback unit did not end as failed"; }
read -r gap1 gap2 <<<"$(awk '/undoing a firewall change failed/ { t[++n] = $1 } END { printf "%d %d\n", t[2] - t[1], t[3] - t[2] }' /root/rollback-unit.log)"
[ "$gap1" -ge 9 ] && [ "$gap2" -ge 29 ] || { unlock; cat /root/rollback-unit.log >&2; fail "the tries were ${gap1}s and ${gap2}s apart, want 10 s and 30 s at least"; }
rules | grep_q 8092 || { unlock; fail "rule 8092 is gone although its rollback failed"; }
notified firewall.rollback_failed 100 || { unlock; cat "$hooklog" >&2; fail "no firewall.rollback_failed notification: $(api "$base/api/v1/notify/deliveries")"; }
levels firewall.rollback_failed | grep_q critical || { unlock; fail "firewall.rollback_failed is not critical: $(api "$base/api/v1/notify/deliveries")"; }
unlock
undo=""
# The unit is Type=simple: systemctl start does not wait for the rollback.
systemctl start cairn-firewall-recover.service
recovered=""
for _ in $(seq 60); do
	recovered=$(api "$base/api/v1/firewall" | json "d[\"pending\"] is None and d[\"lastRollback\"][\"id\"] == \"$pending\" and not d[\"lastRollback\"].get(\"requested\")" 2>/dev/null || true)
	[ "$recovered" = True ] && break
	sleep 1
done
[ "$recovered" = True ] || fail "cairn-firewall-recover.service did not roll the change back within 60s: $(api "$base/api/v1/firewall"); $(journalctl -u cairn-firewall-recover.service --no-pager -n 20)"
! rules | grep_q 8092 || fail "rule 8092 still there after the recovery"
notified firewall.rolled_back 100 || { cat "$hooklog" >&2; fail "no firewall.rolled_back notification: $(api "$base/api/v1/notify/deliveries")"; }
step "firewall: the timer of a change it could not undo tried 3 times (${gap1}s, ${gap2}s apart) and failed; a critical firewall.rollback_failed and, after cairn-firewall-recover.service rolled it back, firewall.rolled_back reached a webhook"

# An empty state file, as a write cut short by a power cut used to leave
# (ACC-048): the firewall page still loads, the helper says so once (the
# warning of the process started on it, however often it reads the file),
# a rule is accepted and the file is valid JSON again. A firewall that runs
# on its own (ufw, firewalld) applies the rule as a change, which is
# rolled back; then the real state is put back and the helper's start
# brings the rules in place up to it.
cp -a "$fwstate" /root/fw-state.json
undo="cp -a /root/fw-state.json $fwstate; systemctl restart cairn-helper.service"
t0=$(date +%s)
: >"$fwstate"
restart_helper
for _ in 1 2 3; do
	code=$(api -o /root/fw.json -w '%{http_code}' "$base/api/v1/firewall")
	[ "$code" = 200 ] || fail "the firewall page on an empty state file: $code $(cat /root/fw.json)"
done
pid=$(systemctl show -p MainPID --value cairn-helper.service)
n=0
for _ in $(seq 20); do
	n=$(journalctl _PID="$pid" --since "@$t0" --no-pager | grep -c "state file is empty" || true)
	[ "$n" -ge 1 ] && break
	sleep 1
done
[ "$n" = 1 ] || fail "the helper said $n times that the state file is empty, want once"
r=$(api -X POST "$base/api/v1/firewall/rules" -d '{"action":"allow","protocol":"tcp","ports":["8091"]}')
printf '%s' "$r" | json '"pending" in d' | grep_q True || fail "a rule on the empty state file: $r"
python3 -c 'import json, sys; d = json.load(open(sys.argv[1])); sys.exit(0 if any(r["ports"] == ["8091"] for r in d.get("rules") or []) else 1)' "$fwstate" ||
	fail "the state file after the rule: $(cat "$fwstate")"
p=$(printf '%s' "$r" | json '(d["pending"] or {}).get("id", "")')
if [ -n "$p" ]; then
	api -X POST "$base/api/v1/firewall/rollback" -d "{\"id\":\"$p\"}" | grep_q '^{}' || fail "rolling back the rule on the empty state"
fi
cp -a /root/fw-state.json "$fwstate"
restart_helper
undo=""
for _ in $(seq 60); do rules | grep_q 8081 && break; sleep 1; done
rules | grep_q 8081 || fail "rule 8081 not back in place after the state was put back"
api "$base/api/v1/firewall" | json 'd["enabled"] and d["loaded"] and d["pending"] is None' | grep_q True || fail "after the state was put back: $(api "$base/api/v1/firewall")"
step "firewall: an empty state file: the page loads, the helper warned once, a rule was accepted$([ -n "$p" ] && echo ' (as a change, rolled back)') and the file is valid JSON; the real state put back"

# Cairn's nftables table removed outside the panel (ACC-047): the helper's
# start does not put it back (its rules deny by default, and nobody asked
# for them), the page tells the firewall is on with its rules not in
# force, a change of the SSH port (which updates the firewall) leaves the
# table out too, and starting cairn-firewall.service brings it back.
if [ "$backend" = nftables ]; then
	systemctl stop cairn-firewall.service
	undo="systemctl start cairn-firewall.service"
	! nft list table inet cairn >/dev/null 2>&1 || fail "the table is still there after cairn-firewall.service stopped"
	t0=$(date +%s)
	restart_helper
	sleep 5
	! nft list table inet cairn >/dev/null 2>&1 || fail "the helper put the table back at its start"
	! journalctl -u cairn-helper.service --since "@$t0" --no-pager | grep_q "rewritten in this version's form" || fail "the helper rewrote the rules of a table that is gone"
	[ "$(api "$base/api/v1/firewall" | json '(d["enabled"], d["loaded"])')" = "(True, False)" ] || fail "the page: $(api "$base/api/v1/firewall")"
	run_job POST /api/v1/ssh/port '{"port":2222,"closeAfterMinutes":5}' "ssh port 2222 while the table is gone"
	! nft list table inet cairn >/dev/null 2>&1 || fail "the SSH port change put the table back"
	run_job POST /api/v1/ssh/port/cancel '' "ssh port cancel while the table is gone"
	! nft list table inet cairn >/dev/null 2>&1 || fail "the SSH port cancel put the table back"
	systemctl start cairn-firewall.service
	undo=""
	rules | grep_q 8081 || fail "the table came back without rule 8081"
	api "$base/api/v1/firewall" | json 'd["enabled"] and d["loaded"]' | grep_q True || fail "after cairn-firewall.service started: $(api "$base/api/v1/firewall")"
	step "firewall: the nftables table removed outside the panel stayed out after a helper restart and an SSH port change (page: on, rules not in force); cairn-firewall.service brought it back"
else
	step "firewall: the nftables table removed outside the panel: the backend is $backend, skipped"
fi

# ufw switched off outside the panel (ACC-046, Ubuntu; Debian 13 with ufw
# installed is a manual check): the helper's start records the firewall as
# off and says so, nothing switches Cairn's own nftables table on in its
# place, and a rule is only stored. Switched on again from the panel, as a
# change confirmed like any other, with the rules on record.
if [ "$backend" = ufw ]; then
	ufw disable >/dev/null
	undo="ufw --force enable >/dev/null"
	t0=$(date +%s)
	restart_helper
	off=""
	for _ in $(seq 30); do
		off=$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["enabled"])' "$fwstate" 2>/dev/null) || off=""
		[ "$off" = False ] && break
		sleep 1
	done
	[ "$off" = False ] || fail "the state file still says the firewall is on: $(cat "$fwstate")"
	! nft list table inet cairn >/dev/null 2>&1 || fail "Cairn's nftables table was switched on in place of ufw"
	[ "$(systemctl is-enabled cairn-firewall.service 2>/dev/null || true)" != enabled ] || fail "cairn-firewall.service was enabled"
	journalctl -u cairn-helper.service --since "@$t0" --no-pager | grep_q 'the firewall was switched off outside the panel' || fail "the helper did not say the firewall was switched off"
	api "$base/api/v1/firewall" | json 'not d["enabled"]' | grep_q True || fail "the page shows the firewall on: $(api "$base/api/v1/firewall")"
	r=$(api -X POST "$base/api/v1/firewall/rules" -d '{"action":"allow","protocol":"tcp","ports":["8089"]}')
	printf '%s' "$r" | json 'd["pending"] is None' | grep_q True || fail "a rule while the firewall is off waits for confirmation: $r"
	rid=$(api "$base/api/v1/firewall" | json '[x["id"] for x in d["rules"] if x["ports"] == ["8089"]][0]') || fail "rule 8089 not stored"
	# The firewall's own table (the port guard's, cairn_appguard, is there
	# whatever the firewall).
	! nft list ruleset | grep -q -E '^table inet cairn \{' || fail "Cairn's nftables table appeared with the rule"
	ufw status | grep_q 'Status: inactive' || fail "ufw was switched on by the rule"
	api -X DELETE "$base/api/v1/firewall/rules/$rid" | json 'd["pending"] is None' | grep_q True || fail "deleting rule 8089"
	id=$(start_job POST /api/v1/firewall/enable) || exit 1
	[ "$(wait_job "$id")" = succeeded ] || { cat /root/job.log; fail "switching the firewall on again"; }
	p=$(api "$base/api/v1/jobs/$id" | json 'd["job"]["params"]["pending"]') || fail "no pending change from switching on: $(api "$base/api/v1/jobs/$id")"
	confirm "$p"
	undo=""
	ufw status | grep_q 'Status: active' || fail "ufw not active after switching on"
	rules | grep_q 8081 || fail "rule 8081 not back after switching on"
	step "firewall: ufw switched off outside the panel: recorded as off (no nftables table instead), a rule only stored; switched on again from the panel and confirmed"
else
	step "firewall: ufw switched off outside the panel: the backend is $backend, skipped (Debian 13 with ufw installed: manual)"
fi

# SSH: a second port next to 22, then back; then moved and back again.
ssh_ports() { ss -Htln | awk '{print $4}' | grep -oE ':(22|2222)$' | sort -u | tr '\n' ' '; }
# Another host: a network namespace of its own, whose address is not one of
# this host's.
netns_up() {
	ip netns add cairn-probe
	ip link add cairn-p0 type veth peer name cairn-p1
	ip link set cairn-p1 netns cairn-probe
	ip addr add 10.99.0.1/30 dev cairn-p0
	ip link set cairn-p0 up
	ip netns exec cairn-probe ip addr add 10.99.0.2/30 dev cairn-p1
	ip netns exec cairn-probe ip link set cairn-p1 up
}
netns_down() {
	ip netns del cairn-probe 2>/dev/null || true
	ip link del cairn-p0 2>/dev/null || true
}
run_job POST /api/v1/ssh/port '{"port":2222,"closeAfterMinutes":5}' "ssh port 2222"
[ "$(ssh_ports)" = ":22 :2222 " ] || fail "sshd ports: $(ssh_ports)"
rules | grep_q 2222 || fail "firewall does not allow 2222"
api "$base/api/v1/ssh" | json 'd["pending"]["newPort"]' | grep_q 2222 || fail "no pending port change"
systemctl list-timers --all | grep_q cairn-ssh-port-close || fail "no timer to close the old port"
if [ "$family" = el ]; then semanage port -l | grep -E '^ssh_port_t' | grep_q 2222 || fail "SELinux label for 2222"; fi
run_job POST /api/v1/ssh/port/cancel '' "ssh port cancel"
[ "$(ssh_ports)" = ":22 " ] || fail "after cancel: $(ssh_ports)"
! rules | grep_q 2222 || fail "2222 still open after cancel"
run_job POST /api/v1/ssh/port '{"port":2222,"closeAfterMinutes":5}' "ssh port 2222 again"
# The timer's own service, as it would run after 5 minutes. Nobody has
# connected to 2222 from another host (a security group in front of the
# server could still block it): the old port stays, the move waits.
systemctl start cairn-ssh-port-close.service 2>/dev/null || true
for _ in $(seq 30); do api "$base/api/v1/ssh" | json '(d["pending"] or {}).get("held")' | grep_q unreached && break; sleep 1; done
api "$base/api/v1/ssh" | json 'd["pending"]["held"]' | grep_q unreached || { journalctl -u cairn-ssh-port-close.service --no-pager >&2; fail "the move is not held: $(api "$base/api/v1/ssh")"; }
[ "$(ssh_ports)" = ":22 :2222 " ] || fail "the old port was closed although nobody reached the new one: $(ssh_ports)"
rules | grep -E '(^|[^0-9])22([^0-9]|$)' >/dev/null || fail "the firewall closed port 22"
run_job POST /api/v1/ssh/port/cancel '' "ssh port cancel while held"
[ "$(ssh_ports)" = ":22 " ] || fail "after the cancel: $(ssh_ports)"
# Again, this time with a connection to 2222 from another host.
run_job POST /api/v1/ssh/port '{"port":2222,"closeAfterMinutes":5}' "ssh port 2222 a third time"
netns_up
ip netns exec cairn-probe timeout 40 bash -c 'exec 3<>/dev/tcp/10.99.0.1/2222 && head -c 4 <&3 && sleep 30' >/root/probe.log 2>&1 &
for _ in $(seq 30); do api "$base/api/v1/ssh" | json '(d["pending"] or {}).get("reachedAt", 0) > 0' | grep_q True && break; sleep 1; done
api "$base/api/v1/ssh" | json 'd["pending"]["reachedAt"] > 0' | grep_q True || { cat /root/probe.log >&2; fail "the connection from outside was not seen: $(api "$base/api/v1/ssh")"; }
systemctl start cairn-ssh-port-close.service
for _ in $(seq 30); do [ "$(ssh_ports)" = ":2222 " ] && break; sleep 1; done
[ "$(ssh_ports)" = ":2222 " ] || { journalctl -u cairn-ssh-port-close.service --no-pager >&2; fail "after the timer: $(ssh_ports)"; }
netns_down
run_job POST /api/v1/ssh/port '{"port":22,"closeAfterMinutes":5}' "ssh port back to 22"
run_job POST /api/v1/ssh/port/finish '' "ssh port finish"
[ "$(ssh_ports)" = ":22 " ] || fail "back on 22: $(ssh_ports)"
sshd -T | grep_q '^port 22$' || fail "sshd -T"
step "SSH: 2222 added next to 22 (firewall$( [ "$family" = el ] && echo ', SELinux')), cancelled; the timer's service kept 22 while nobody had reached 2222 from outside, and closed it once someone had; moved back to 22"

# The new port does not answer (ACC-057): sshd stopped listening on it
# behind the panel's back (its Port line taken out of the drop-in, sshd
# reloaded). The timer's service keeps the old port and records why
# ("not_listening"), and closing the old port by hand is refused too
# (ssh.not_listening). The move is then cancelled with the drop-in left as
# it is (ACC-F6): sshd's configuration no longer has 2222, the change on
# record does, and the firewall stops letting 2222 through with the cancel
# (without a restart of the helper, which would make the rules anew).
sshsvc=$(api "$base/api/v1/ssh" | json 'd["service"]')
sshd_reload() {
	if systemctl is-active --quiet ssh.socket; then
		systemctl daemon-reload
		systemctl restart ssh.socket
	else
		systemctl reload "$sshsvc"
	fi
}
dropin=/etc/ssh/sshd_config.d/00-cairn.conf
run_job POST /api/v1/ssh/port '{"port":2222,"closeAfterMinutes":5}' "ssh port 2222 (to stop answering)"
cp -a "$dropin" /root/00-cairn.conf.saved
undo="cp -a /root/00-cairn.conf.saved $dropin"
sed -i '/^Port 2222$/d' "$dropin"
sshd_reload
for _ in $(seq 30); do [ "$(ssh_ports)" = ":22 " ] && break; sleep 1; done
[ "$(ssh_ports)" = ":22 " ] || fail "sshd still listens on 2222 without its Port line: $(ssh_ports)"
systemctl start cairn-ssh-port-close.service 2>/dev/null || true
for _ in $(seq 60); do api "$base/api/v1/ssh" | json '(d["pending"] or {}).get("held")' | grep_q not_listening && break; sleep 1; done
api "$base/api/v1/ssh" | json 'd["pending"]["held"]' | grep_q not_listening || { journalctl -u cairn-ssh-port-close.service --no-pager >&2; fail "the move is not held as not_listening: $(api "$base/api/v1/ssh")"; }
[ "$(ssh_ports)" = ":22 " ] || fail "the old port was closed: $(ssh_ports)"
rules | grep -E '(^|[^0-9])22([^0-9]|$)' >/dev/null || fail "the firewall closed port 22"
read -r st code <<<"$(try_job POST /api/v1/ssh/port/finish)"
[ "$st $code" = "failed ssh.not_listening" ] || fail "closing the old port while the new one does not answer: $st $code"
[ "$(ssh_ports)" = ":22 " ] || fail "after the refused finish: $(ssh_ports)"
rules | grep -E '(^|[^0-9])2222([^0-9]|$)' >/dev/null || fail "2222 is not let through before the cancel, which proves nothing: $(rules)"
run_job POST /api/v1/ssh/port/cancel '' "ssh port cancel (not answering, its Port line gone)"
undo=""
rm -f /root/00-cairn.conf.saved
[ "$(ssh_ports)" = ":22 " ] || fail "after the cancel: $(ssh_ports)"
! rules | grep -E '(^|[^0-9])2222([^0-9]|$)' >/dev/null || fail "2222 still let through after the cancel: $(rules)"
rules | grep -E '(^|[^0-9])22([^0-9]|$)' >/dev/null || fail "the cancel closed 22: $(rules)"
grep_q '^Port 22$' "$dropin" && ! grep_q '^Port 2222$' "$dropin" || fail "the drop-in after the cancel: $(cat "$dropin")"
api "$base/api/v1/ssh" | json 'd["pending"] is None' | grep_q True || fail "the move is still pending: $(api "$base/api/v1/ssh")"
step "SSH: a new port sshd does not answer on: the timer's service kept 22 (held: not_listening), finishing by hand refused (ssh.not_listening); cancelled with its Port line still gone, and the firewall stopped letting 2222 through with the cancel (no helper restart), 22 kept"

# SSH moved outside the panel (ACC-F5): the panel lets the new port through
# by itself, without a restart of the helper, keeping every port let through
# before, and records it in the audit log as the system's. Its check runs
# every minute; under emulation the backend takes a while more to apply
# (ufw runs a command per rule), hence $syncwait. Until then the firewall
# page says the port is not let through yet. Only an SSH server that runs as
# root counts: a listener that nobody started under the name sshd is no SSH
# port, also when the rules are made for the new port.
syncwait=100
fakeport=40404
has_port() { rules | grep -E "(^|[^0-9])$1([^0-9]|$)" >/dev/null; }
listening() { ss -Htln | awk '{print $4}' | grep_q ":$1\$"; }
# shows_missing PORT: the firewall page says PORT is not let through yet (or
# the panel's check got there first).
shows_missing() {
	api "$base/api/v1/firewall" | json "$1 in (d.get('sshMissing') or [])" | grep_q True || has_port "$1"
}
# auto_open PORT: waits for the panel to let PORT through; prints how many
# seconds it took.
auto_open() {
	local t0 now
	t0=$(date +%s)
	now=$t0
	while [ $((now - t0)) -le "$syncwait" ]; do
		has_port "$1" && { echo $((now - t0)); return 0; }
		sleep 1
		now=$(date +%s)
	done
	fail "SSH on $1 (changed outside the panel) was not let through within ${syncwait}s: $(rules); missing: $(api "$base/api/v1/firewall" | json 'd.get("sshMissing")')"
}
# ssh_audited SINCE PORT: the system recorded letting PORT through.
ssh_audited() {
	api "$base/api/v1/audit?action=firewall.ssh_ports&since=$1&limit=50" | python3 -c '
import json, sys
port = sys.argv[1]
sys.exit(0 if any(e["source"] == "system" and e["result"] == "ok" and port in [p.strip() for p in str(e["params"].get("ports", "")).split(",")]
                  for e in json.load(sys.stdin)["entries"]) else 1)' "$2"
}
# after_open PORT SINCE: let through as the system's own change: 22 kept,
# nothing missing or pending, an audit entry and the helper's log line.
# (The panel writes the entry once the helper has answered, a moment after
# the rule is in place.)
after_open() {
	for _ in $(seq 30); do ssh_audited "$2" "$1" && break; sleep 1; done
	has_port 22 || fail "22 was closed when $1 was let through: $(rules)"
	api "$base/api/v1/firewall" | json 'd["enabled"] and not d.get("sshMissing") and d["pending"] is None' | grep_q True ||
		fail "the firewall after $1 was let through: $(api "$base/api/v1/firewall")"
	ssh_audited "$2" "$1" || fail "no audit entry of the system for $1: $(api "$base/api/v1/audit?action=firewall.ssh_ports&limit=10")"
	journalctl -u cairn-helper.service --since "@$2" --no-pager | grep_q "SSH uses ports the firewall's rules did not let through" ||
		fail "the helper did not log letting $1 through"
}
# real_sshd_root: the SSH servers listening on 22 run as root; prints how
# many there are (none where only the socket unit holds the port).
real_sshd_root() {
	local p n=0
	for p in $(ss -Htlnp sport = :22 | grep -o 'pid=[0-9]*' | cut -d= -f2 | sort -u); do
		case "$(cat "/proc/$p/comm" 2>/dev/null)" in sshd | dropbear) ;; *) continue ;; esac
		[ "$(awk '/^Uid:/ {print $2, $3}' "/proc/$p/status")" = "0 0" ] || fail "the SSH server $p does not run as root: $(grep '^Uid:' "/proc/$p/status")"
		n=$((n + 1))
	done
	echo "$n"
}
# fake_sshd_up: nobody listens on $fakeport under the name sshd.
fake_sshd_up() {
	local p=""
	runuser -u nobody -- python3 -c '
import ctypes, socket, sys, time
ctypes.CDLL("libc.so.6").prctl(15, b"sshd", 0, 0, 0)
s = socket.socket()
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("0.0.0.0", int(sys.argv[1])))
s.listen()
time.sleep(900)' "$fakeport" cairn-vm-fake-sshd >/dev/null 2>&1 &
	for _ in $(seq 40); do
		p=$(pgrep -u nobody -f cairn-vm-fake-sshd | head -1 || true)
		[ -n "$p" ] && [ "$(cat "/proc/$p/comm" 2>/dev/null)" = sshd ] && listening "$fakeport" && return 0
		sleep 0.5
	done
	fail "nobody's listener named sshd did not start: pid ${p:-none}; $(ss -Htln)"
}
# fake_sshd_checked: once the rules were made for a new SSH port, nobody's
# listener is not among the SSH ports nor let through; then it stops.
fake_sshd_checked() {
	api "$base/api/v1/firewall" | json "$fakeport not in d['sshPorts']" | grep_q True ||
		fail "nobody's listener named sshd counts as SSH: $(api "$base/api/v1/firewall" | json 'd["sshPorts"]')"
	api "$base/api/v1/ssh" | json "$fakeport not in d['ports']" | grep_q True || fail "the SSH page lists nobody's listener named sshd"
	! has_port "$fakeport" || fail "nobody's listener named sshd ($fakeport) was let through: $(rules)"
	pkill -u nobody -f cairn-vm-fake-sshd || true
}
probe_from_outside() { # port: answers SSH from another host
	netns_up
	ip netns exec cairn-probe timeout 20 bash -c "exec 3<>/dev/tcp/10.99.0.1/$1 && head -c 4 <&3" >/root/probe.log 2>&1 || true
	netns_down
	[ "$(cat /root/probe.log)" = SSH- ] || fail "$1 does not answer from another host: $(cat /root/probe.log)"
}

# With socket activation the ports are the socket unit's: one set there
# (as "systemctl edit ssh.socket" does) is kept open like the others,
# although sshd's own configuration does not know it.
if systemctl is-active --quiet ssh.socket; then
	# (The panel's check may let 2223 through already while it is set here.)
	t5=$(date +%s)
	mkdir -p /etc/systemd/system/ssh.socket.d
	# Ubuntu's ssh.socket listens on 0.0.0.0 and [::] apart (BindIPv6Only=
	# ipv6-only): a port alone would be IPv6's only.
	printf '[Socket]\nListenStream=0.0.0.0:2223\nListenStream=[::]:2223\n' >/etc/systemd/system/ssh.socket.d/cairn-test.conf
	socket_back() {
		rm -f /etc/systemd/system/ssh.socket.d/cairn-test.conf
		rmdir /etc/systemd/system/ssh.socket.d 2>/dev/null || true
		systemctl daemon-reload
		systemctl restart ssh.socket
	}
	undo=socket_back
	systemctl daemon-reload
	systemctl restart ssh.socket
	api "$base/api/v1/firewall" | json '2223 in d["sshPorts"] and 22 in d["sshPorts"]' | grep_q True || fail "the port of ssh.socket is not kept open: $(api "$base/api/v1/firewall" | json 'd["sshPorts"]')"
	api "$base/api/v1/ssh" | json '2223 in d["ports"]' | grep_q True || fail "the SSH page does not list the port of ssh.socket"
	socket_back
	undo=""
	api "$base/api/v1/firewall" | json '2223 not in d["sshPorts"]' | grep_q True || fail "port 2223 stayed after the drop-in went"
	step "SSH: a port set on ssh.socket (2223) shows on the firewall and SSH pages"

	# The way the report did it (ACC-059): the socket's own list emptied and
	# only 2223 left, so that sshd listens there alone. The ports kept open
	# are sshd -T's (22) and the socket's (2223), and the panel lets 2223
	# through by itself (ACC-F5), while nobody's listener named sshd stays
	# out; 2223 answers from another host. Then SSH moves to 2224 next to
	# 22: 2224 is let through and 2223 stays (the panel only adds). With ufw
	# switched off outside the panel, a new port (2225) is left alone and
	# ufw stays off. Port 22 comes back with the drop-in gone, and the
	# helper's start makes the rules for the ports SSH uses again.
	nreal=$(real_sshd_root) || exit 1
	fake_sshd_up
	undo="pkill -u nobody -f cairn-vm-fake-sshd; socket_back"
	mkdir -p /etc/systemd/system/ssh.socket.d
	printf '[Socket]\nListenStream=\nListenStream=0.0.0.0:2223\nListenStream=[::]:2223\n' >/etc/systemd/system/ssh.socket.d/cairn-test.conf
	systemctl daemon-reload
	systemctl restart ssh.socket
	for _ in $(seq 20); do listening 2223 && break; sleep 0.5; done
	api "$base/api/v1/firewall" | json '2223 in d["sshPorts"] and 22 in d["sshPorts"]' | grep_q True || fail "with the socket on 2223 alone: $(api "$base/api/v1/firewall" | json 'd["sshPorts"]')"
	shows_missing 2223 || fail "the firewall page does not say 2223 is not let through yet: $(api "$base/api/v1/firewall")"
	took=$(auto_open 2223) || exit 1
	after_open 2223 "$t5"
	probe_from_outside 2223

	t6=$(date +%s)
	printf '[Socket]\nListenStream=0.0.0.0:2224\nListenStream=[::]:2224\n' >/etc/systemd/system/ssh.socket.d/cairn-test.conf
	systemctl daemon-reload
	systemctl restart ssh.socket
	for _ in $(seq 20); do listening 2224 && listening 22 && break; sleep 0.5; done
	listening 2224 && listening 22 && ! listening 2223 || fail "ssh.socket on 22 and 2224: $(ss -Htln)"
	took2=$(auto_open 2224) || exit 1
	after_open 2224 "$t6"
	has_port 2223 || fail "2223 was closed when 2224 was let through (the panel only adds): $(rules)"
	# (2224's rules were made while nobody's listener ran.)
	fake_sshd_checked
	undo=socket_back

	off=""
	if [ "$backend" = ufw ]; then
		t7=$(date +%s)
		ufw disable >/dev/null
		undo="socket_back; ufw --force enable >/dev/null"
		printf '[Socket]\nListenStream=0.0.0.0:2224\nListenStream=[::]:2224\nListenStream=0.0.0.0:2225\nListenStream=[::]:2225\n' >/etc/systemd/system/ssh.socket.d/cairn-test.conf
		systemctl daemon-reload
		systemctl restart ssh.socket
		for _ in $(seq 20); do listening 2225 && break; sleep 0.5; done
		api "$base/api/v1/firewall" | json '2225 in d["sshPorts"] and not d["enabled"] and not d.get("sshMissing")' | grep_q True ||
			fail "with ufw switched off outside the panel: $(api "$base/api/v1/firewall")"
		# One check of the panel's at least.
		sleep 65
		ufw status | grep_q 'Status: inactive' || fail "ufw was switched on again: $(ufw status)"
		! grep -E '(^|[^0-9])2225([^0-9]|$)' /etc/ufw/user.rules /etc/ufw/user6.rules >/dev/null || fail "2225 went into ufw's rules while ufw was off"
		[ "$(api "$base/api/v1/audit?action=firewall.ssh_ports&since=$t7&limit=10" | json 'len(d["entries"])')" = 0 ] ||
			fail "the panel let SSH through while the firewall was off: $(api "$base/api/v1/audit?action=firewall.ssh_ports&since=$t7")"
		socket_back
		ufw --force enable >/dev/null
		undo=""
		ufw status | grep_q 'Status: active' && has_port 8081 && has_port 22 || fail "ufw switched on again outside the panel: $(ufw status)"
		off="; with ufw switched off outside the panel, 2225 left alone (65 s) and ufw left off"
	else
		socket_back
		undo=""
	fi
	for _ in $(seq 20); do listening 22 && break; sleep 0.5; done
	listening 22 || fail "port 22 did not come back with the drop-in gone"
	restart_helper
	for _ in $(seq 30); do has_port 2223 || has_port 2224 || break; sleep 1; done
	! has_port 2223 && ! has_port 2224 || fail "2223 or 2224 still let through with the drop-in gone, after the helper's start: $(rules)"
	step "SSH: ssh.socket on 2223 alone: 22 (sshd -T) and 2223 kept open; the page said 2223 was not let through yet and the panel let it through in ${took}s, without a helper restart (22 kept, audit firewall.ssh_ports by the system), nobody's listener named sshd ($fakeport) not taken for SSH, 2223 answered from another host; 2224 next to 22 let through in ${took2}s with 2223 kept$off; 22 back without the drop-in, 2223 and 2224 gone after the helper's start; root SSH servers on 22: $nreal"
else
	step "SSH: ssh.socket is not active here: the ports of the socket unit skipped"
	# SSH moved outside the panel without socket activation (ACC-F5): a Port
	# line of its own adds 2224 next to 22, sshd reloaded, as an
	# administrator would do it (on EL, SELinux's ssh_port_t for 2224
	# first). The panel lets 2224 through by itself, without a restart of
	# the helper, while nobody's listener named sshd stays out, and 2224
	# answers from another host. With the line gone, 2224 stays let through
	# (the panel only adds) until the rules are made again, here by the
	# helper's start.
	nreal=$(real_sshd_root) || exit 1
	[ "$nreal" -ge 1 ] || fail "no SSH server found listening on 22: $(ss -Htlnp sport = :22)"
	pf=/etc/ssh/sshd_config.d/10-cairn-vm-port.conf
	labeled=no
	port_back() {
		pkill -u nobody -f cairn-vm-fake-sshd || true
		rm -f "$pf"
		sshd_reload
		[ "$labeled" = no ] || semanage port -d -t ssh_port_t -p tcp 2224 2>/dev/null || true
	}
	t5=$(date +%s)
	fake_sshd_up
	undo=port_back
	if [ "$family" = el ] && ! semanage port -l | grep -E '^ssh_port_t' | grep -E '(^|[^0-9])2224([^0-9]|$)' >/dev/null; then
		semanage port -a -t ssh_port_t -p tcp 2224 || fail "semanage port -a -t ssh_port_t -p tcp 2224"
		labeled=yes
	fi
	printf 'Port 2224\n' >"$pf"
	sshd_reload
	for _ in $(seq 30); do listening 2224 && break; sleep 0.5; done
	listening 2224 && listening 22 || { journalctl -u "$sshsvc" --no-pager -n 20 >&2; fail "sshd on 22 and 2224 with a Port line of its own: $(ss -Htln)"; }
	api "$base/api/v1/firewall" | json '2224 in d["sshPorts"] and 22 in d["sshPorts"]' | grep_q True || fail "the Port line's 2224 is not among the SSH ports: $(api "$base/api/v1/firewall" | json 'd["sshPorts"]')"
	shows_missing 2224 || fail "the firewall page does not say 2224 is not let through yet: $(api "$base/api/v1/firewall")"
	took=$(auto_open 2224) || exit 1
	after_open 2224 "$t5"
	fake_sshd_checked
	probe_from_outside 2224
	port_back
	undo=""
	for _ in $(seq 30); do listening 2224 || break; sleep 0.5; done
	! listening 2224 && listening 22 || fail "sshd after the Port line went: $(ss -Htln)"
	has_port 2224 || fail "2224 was closed by itself once SSH left it (the panel only adds): $(rules)"
	restart_helper
	for _ in $(seq 30); do has_port 2224 || break; sleep 1; done
	! has_port 2224 || fail "2224 still let through after the helper's start: $(rules)"
	step "SSH: Port 2224 set outside the panel (sshd reloaded$([ "$labeled" = yes ] && echo ', ssh_port_t')): the page said it was not let through yet and the panel let it through in ${took}s, without a helper restart (22 kept, audit firewall.ssh_ports by the system), nobody's listener named sshd ($fakeport) not taken for SSH, 2224 answered from another host; with the line gone 2224 stayed until the helper's start; root SSH servers on 22: $nreal"
fi

# SSH: a random port to move to, and who may reach SSH through the firewall
# (the SSH page's "Access from other hosts"). Other hosts are a network
# namespace with two addresses, 10.99.0.2 and 10.99.1.2, connecting to
# 10.99.0.1. Limited to 10.99.0.2, only it gets in; closed, neither does,
# while the panel still answers from there and SSH from this host itself.
# Every change is confirmed over a new connection like any firewall change
# and announced once kept; one left unconfirmed goes back to the setting
# before it. While SSH is closed, a port SSH moves to outside the panel is
# not let through by the panel's check, which runs every minute. On ufw a
# rule of the administrator's own that lets SSH in refuses the limit; on
# firewalld the zone's ssh service is overridden. ssh-open, from the
# console, opens SSH at once. Should the section stop half-way, ssh-open
# lets host.sh in again.
for _ in 1 2 3 4 5; do
	rp=$(api "$base/api/v1/ssh/port/random" | json 'd["port"]') || fail "random port: $(api "$base/api/v1/ssh/port/random")"
	[ "$rp" -ge 10000 ] && [ "$rp" -le 19999 ] || fail "random port $rp outside 10000-19999"
	! listening "$rp" || fail "random port $rp is in use: $(ss -Htlnp sport = :"$rp")"
	[ "$rp" != "$port" ] || fail "random port $rp is the panel's"
	rps="${rps:+$rps }$rp"
done
step "SSH: random ports $rps: in 10000-19999, none in use or the panel's"

access_up() {
	netns_up
	ip addr add 10.99.1.1/24 dev cairn-p0
	ip netns exec cairn-probe ip addr add 10.99.1.2/24 dev cairn-p1
}
# reach SOURCE PORT: what another host gets on PORT from SOURCE ("SSH-" when
# sshd answers).
reach() {
	ip netns exec cairn-probe python3 - "$1" "$2" <<'EOF'
import socket, sys
s = socket.socket()
s.settimeout(6)
try:
    s.bind((sys.argv[1], 0))
    s.connect(("10.99.0.1", int(sys.argv[2])))
    print(s.recv(4).decode(errors="replace") or "closed")
except OSError as e:
    print(type(e).__name__)
EOF
}
# reaches FROM...: these sources get in on 22, every other one of the two
# does not.
reaches() {
	local src got want
	for src in 10.99.0.2 10.99.1.2; do
		got=$(reach "$src" 22)
		want=blocked
		case " $* " in *" $src "*) want=SSH- ;; esac
		if [ "$want" = SSH- ]; then
			[ "$got" = SSH- ] || fail "SSH from $src: $got, want an answer; access $(api "$base/api/v1/firewall" | json 'd["sshAccess"]'); $(rules)"
		else
			[ "$got" != SSH- ] || fail "SSH from $src answered, want it blocked; access $(api "$base/api/v1/firewall" | json 'd["sshAccess"]'); $(rules)"
		fi
	done
}
# access MODE [SOURCES_JSON]: asks for the setting; prints the pending change.
access() {
	local r
	r=$(api -X PUT "$base/api/v1/firewall/ssh-access" -d "{\"mode\":\"$1\"${2:+,\"sources\":$2}}")
	printf '%s' "$r" | json 'd["pending"]["id"]' 2>/dev/null || fail "SSH access $1: $r"
}
access_is() { # MODE [SOURCES]: the firewall page and the SSH page say so
	api "$base/api/v1/firewall" | json "d['sshAccess']['mode'] == '$1' and ' '.join(d['sshAccess'].get('sources') or []) == '${2:-}'" | grep_q True ||
		fail "the firewall page: $(api "$base/api/v1/firewall" | json 'd["sshAccess"]'), want $1 ${2:-}"
	api "$base/api/v1/ssh" | json "d['access']['mode'] == '$1'" | grep_q True || fail "the SSH page: $(api "$base/api/v1/ssh" | json 'd["access"]')"
}
# lets_through PORT: Cairn's rules allow PORT (lines that drop it aside).
lets_through() { rules | grep -v -i -E 'drop|deny|reject' | grep -E "(^|[^0-9])$1([^0-9]|$)" >/dev/null; }
undo="/usr/lib/cairn/cairn-helper firewall ssh-open; netns_down"
access_up
reaches 10.99.0.2 10.99.1.2

# (A rule of ufw's own for another source than Cairn's rules: ufw would
# take an identical one for Cairn's, without its comment.)
elsewhere=""
if [ "$backend" = ufw ]; then
	own="proto tcp from 10.99.1.2 to any port 22"
	# shellcheck disable=SC2086 # a ufw rule
	ufw allow $own >/dev/null || fail "ufw allow $own"
	r=$(api -X PUT "$base/api/v1/firewall/ssh-access" -d '{"mode":"closed"}')
	printf '%s' "$r" | grep_q '"firewall.ssh_elsewhere"' && printf '%s' "$r" | grep_q 'allow tcp 22 from 10.99.1.2' || fail "closing SSH with ufw's own rule for 22: $r"
	# shellcheck disable=SC2086
	ufw delete allow $own >/dev/null || fail "ufw delete allow $own"
	access_is open
	reaches 10.99.0.2 10.99.1.2
	elsewhere=", refused while ufw had a rule of its own for 22 (firewall.ssh_elsewhere)"
fi

pending=$(access sources '["10.99.0.2"]') || exit 1
confirm "$pending"
access_is sources 10.99.0.2
reaches 10.99.0.2
notified firewall.ssh_limited 60 '10.99.0.2' || { cat "$hooklog" >&2; fail "no firewall.ssh_limited notification"; }

# Not confirmed: back to the sources after its minute.
access closed >/dev/null || exit 1
reaches
sleep 70
api "$base/api/v1/firewall" | json 'd["pending"] is None and d["lastRollback"]["kind"] == "ssh.access"' | grep_q True ||
	fail "the unconfirmed change was not rolled back: $(api "$base/api/v1/firewall")"
access_is sources 10.99.0.2
reaches 10.99.0.2

pending=$(access closed) || exit 1
confirm "$pending"
access_is closed
reaches
# Through the entry, in a jar of its own: the jar's cookie is 127.0.0.1's.
rm -f /root/probe-jar
[ -z "$entry" ] || ip netns exec cairn-probe curl -sk -m 10 -c /root/probe-jar -o /dev/null "https://10.99.0.1:$port/$entry" || true
[ "$(ip netns exec cairn-probe curl -sk -m 10 -b /root/probe-jar -o /dev/null -w '%{http_code}' "https://10.99.0.1:$port/api/v1/meta")" = 200 ] ||
	fail "the panel does not answer from another host with SSH closed"
rm -f /root/probe-jar
[ "$(timeout 10 bash -c 'exec 3<>/dev/tcp/127.0.0.1/22 && head -c 4 <&3')" = SSH- ] || fail "SSH from this host itself with SSH closed"
api "$base/api/v1/firewall" | json '"ssh" not in [r.get("owner") for r in d["rules"]]' | grep_q True || fail "the SSH rule is still listed"
notified firewall.ssh_closed 60 || { cat "$hooklog" >&2; fail "no firewall.ssh_closed notification"; }

# SSH moved outside the panel while closed: not let through, past the
# panel's minute check.
t6=$(date +%s)
moved_back() {
	if [ -f /etc/systemd/system/ssh.socket.d/cairn-test.conf ]; then
		socket_back
	else
		rm -f /etc/ssh/sshd_config.d/10-cairn-vm-port.conf
		sshd_reload
		[ "${labeled6:-no}" = no ] || semanage port -d -t ssh_port_t -p tcp 2224 2>/dev/null || true
	fi
}
undo="moved_back; $undo"
if systemctl is-active --quiet ssh.socket; then
	mkdir -p /etc/systemd/system/ssh.socket.d
	printf '[Socket]\nListenStream=0.0.0.0:2224\nListenStream=[::]:2224\n' >/etc/systemd/system/ssh.socket.d/cairn-test.conf
	systemctl daemon-reload
	systemctl restart ssh.socket
else
	labeled6=no
	if [ "$family" = el ] && ! semanage port -l | grep -E '^ssh_port_t' | grep -E '(^|[^0-9])2224([^0-9]|$)' >/dev/null; then
		semanage port -a -t ssh_port_t -p tcp 2224 || fail "semanage port -a -t ssh_port_t -p tcp 2224"
		labeled6=yes
	fi
	printf 'Port 2224\n' >/etc/ssh/sshd_config.d/10-cairn-vm-port.conf
	sshd_reload
fi
for _ in $(seq 30); do listening 2224 && break; sleep 0.5; done
listening 2224 && listening 22 || fail "sshd on 22 and 2224: $(ss -Htln)"
api "$base/api/v1/firewall" | json '2224 in d["sshPorts"] and not d.get("sshMissing")' | grep_q True ||
	fail "with SSH closed, 2224: $(api "$base/api/v1/firewall" | json '(d["sshPorts"], d.get("sshMissing"))')"
while [ $(($(date +%s) - t6)) -le "$syncwait" ]; do
	! lets_through 2224 || fail "2224 was let through while SSH is closed: $(rules)"
	sleep 5
done
[ "$(reach 10.99.0.2 2224)" != SSH- ] || fail "2224 answers from another host while SSH is closed"
! ssh_audited "$t6" 2224 || fail "the panel's check let 2224 through while SSH is closed"
moved_back
undo="/usr/lib/cairn/cairn-helper firewall ssh-open; netns_down"
for _ in $(seq 30); do listening 2224 || break; sleep 0.5; done
! listening 2224 || fail "sshd still on 2224"
reaches

pending=$(access open) || exit 1
confirm "$pending"
access_is open
reaches 10.99.0.2 10.99.1.2
notified firewall.ssh_opened 60 || { cat "$hooklog" >&2; fail "no firewall.ssh_opened notification"; }

# From the console: closed again, then opened at once.
pending=$(access closed) || exit 1
confirm "$pending"
reaches
/usr/lib/cairn/cairn-helper firewall ssh-open >/root/ssh-open.log 2>&1 || { cat /root/ssh-open.log >&2; fail "cairn-helper firewall ssh-open"; }
access_is open
reaches 10.99.0.2 10.99.1.2
api "$base/api/v1/audit?action=firewall.ssh_access&since=$t6&limit=50" | json 'sorted(set(e["params"]["mode"] for e in d["entries"] if e["result"] == "ok"))' | grep_q "\['closed', 'open'\]" ||
	fail "audit of firewall.ssh_access: $(api "$base/api/v1/audit?action=firewall.ssh_access&limit=10")"
netns_down
undo=""
step "SSH access: every host, then only 10.99.0.2 (the other source blocked$elsewhere), an unconfirmed close rolled back to it after 60 s; closed: no other host, the panel and SSH from this host still answer, 2224 set outside the panel not let through in ${syncwait}s; open again from the panel and from the console (ssh-open); notified and audited"

# Panel access (R3-2, Q-014): who may reach the panel's port, the way SSH
# access limits SSH. Whoever reaches the panel gets an HTTP answer (behind
# the secret entry a 404 without its cookie); "000" is no connection.
# panel_from SOURCE [PORT]: the HTTP status another host gets from the panel
# ("000" when it cannot connect).
panel_from() {
	ip netns exec cairn-probe curl -sk -m 6 --interface "$1" -o /dev/null -w '%{http_code}' "https://10.99.0.1:${2:-$port}/api/v1/meta" 2>/dev/null || true
}
# panel_reaches FROM...: these sources reach the panel, every other one of the
# two does not; this host itself always does.
panel_reaches() {
	local src got
	for src in 10.99.0.2 10.99.1.2; do
		got=$(panel_from "$src")
		case " $* " in
			*" $src "*) [ "$got" != 000 ] || fail "the panel from $src: no answer, want one; access $(api "$base/api/v1/firewall" | json 'd["panelAccess"]'); $(rules)" ;;
			*) [ "$got" = 000 ] || fail "the panel answered $src ($got), want it blocked; access $(api "$base/api/v1/firewall" | json 'd["panelAccess"]'); $(rules)" ;;
		esac
	done
	[ "$(curl -sk -m 6 -o /dev/null -w '%{http_code}' "$base/api/v1/meta" || true)" != 000 ] || fail "the panel does not answer this host itself"
}
# panel_access MODE [SOURCES_JSON]: asks for the setting; prints the pending change.
panel_access() {
	local r
	r=$(api -X PUT "$base/api/v1/firewall/panel-access" -d "{\"mode\":\"$1\"${2:+,\"sources\":$2}}")
	printf '%s' "$r" | json 'd["pending"]["id"]' 2>/dev/null || fail "panel access $1: $r"
}
panel_access_is() { # MODE [SOURCES]: the firewall page says so
	api "$base/api/v1/firewall" | json "d['panelAccess']['mode'] == '$1' and ' '.join(d['panelAccess'].get('sources') or []) == '${2:-}'" | grep_q True ||
		fail "the firewall page: $(api "$base/api/v1/firewall" | json 'd["panelAccess"]'), want $1 ${2:-}"
}
# ns_req SOURCE curl-args...: a browser on another host, with a session of its own
# (it passes the secret entry first, as that browser would).
pjar=/root/jar-probe
ns_req() {
	local src=$1
	shift
	[ -z "$entry" ] || grep -qs cairn_entry "$pjar" ||
		ip netns exec cairn-probe curl -sk -m 10 --interface "$src" -c "$pjar" -b "$pjar" -o /dev/null "https://10.99.0.1:$port/$entry" || true
	ip netns exec cairn-probe curl -sk -m 30 --interface "$src" -c "$pjar" -b "$pjar" -H "X-Cairn-Session: $(skey "$pjar")" \
		-H 'X-Cairn-Request: 1' -H 'Content-Type: application/json' "$@"
}
t7=$(date +%s)
undo="/usr/lib/cairn/cairn-helper firewall panel-open; netns_down"
access_up
panel_reaches 10.99.0.2 10.99.1.2

panel_elsewhere=""
if [ "$backend" = ufw ]; then
	own="proto tcp from 10.99.1.2 to any port $port"
	# shellcheck disable=SC2086 # a ufw rule
	ufw allow $own >/dev/null || fail "ufw allow $own"
	r=$(api -X PUT "$base/api/v1/firewall/panel-access" -d '{"mode":"closed"}')
	printf '%s' "$r" | grep_q '"firewall.panel_elsewhere"' && printf '%s' "$r" | grep_q "allow tcp $port from 10.99.1.2" ||
		fail "closing the panel with ufw's own rule for $port: $r"
	# shellcheck disable=SC2086
	ufw delete allow $own >/dev/null || fail "ufw delete allow $own"
	panel_access_is open
	panel_elsewhere=", refused while ufw had a rule of its own for $port (firewall.panel_elsewhere)"
fi

# From another host, a setting that would keep that very host out is refused.
rm -f "$pjar" "$pjar.key"
ns_req 10.99.1.2 -X POST "https://10.99.0.1:$port/api/v1/auth/login" -d "{\"username\":\"admin\",\"password\":\"$pw\"}" | keep_key "$pjar" |
	grep_q '"username":"admin"' || fail "signing in from another host"
ns_req 10.99.1.2 -X POST "https://10.99.0.1:$port/api/v1/auth/elevate" -d "{\"password\":\"$pw\"}" | grep_q '"elevatedUntil"' ||
	fail "re-authenticating from another host"
r=$(ns_req 10.99.1.2 -X PUT "https://10.99.0.1:$port/api/v1/firewall/panel-access" -d '{"mode":"sources","sources":["10.99.0.2"]}')
printf '%s' "$r" | grep_q '"firewall.panel_self_block"' && printf '%s' "$r" | grep_q '10.99.1.2' ||
	fail "limiting the panel to another address from 10.99.1.2: $r"
panel_access_is open
rm -f "$pjar" "$pjar.key"

pending=$(panel_access sources '["10.99.0.2"]') || exit 1
confirm "$pending"
panel_access_is sources 10.99.0.2
panel_reaches 10.99.0.2
notified firewall.panel_limited 60 '10.99.0.2' || { cat "$hooklog" >&2; fail "no firewall.panel_limited notification"; }

# Not confirmed: back to the sources after its minute.
panel_access closed >/dev/null || exit 1
panel_reaches
sleep 70
api "$base/api/v1/firewall" | json 'd["pending"] is None and d["lastRollback"]["kind"] == "panel.access"' | grep_q True ||
	fail "the unconfirmed change was not rolled back: $(api "$base/api/v1/firewall")"
panel_access_is sources 10.99.0.2
panel_reaches 10.99.0.2

# Closed and kept: only this host reaches the panel; SSH is not affected.
pending=$(panel_access closed) || exit 1
confirm "$pending"
panel_access_is closed
panel_reaches
[ "$(reach 10.99.0.2 22)" = SSH- ] || fail "SSH from another host with the panel closed"
api "$base/api/v1/firewall" | json '"panel" not in [r.get("owner") for r in d["rules"]]' | grep_q True || fail "the panel's rule is still listed"
notified firewall.panel_closed 60 || { cat "$hooklog" >&2; fail "no firewall.panel_closed notification"; }

# From the console: opened at once.
/usr/lib/cairn/cairn-helper firewall panel-open >/root/panel-open.log 2>&1 || { cat /root/panel-open.log >&2; fail "cairn-helper firewall panel-open"; }
panel_access_is open
panel_reaches 10.99.0.2 10.99.1.2
api "$base/api/v1/audit?action=firewall.panel_access&since=$t7&limit=50" | json 'sorted(set(e["params"]["mode"] for e in d["entries"] if e["result"] == "ok"))' |
	grep_q "\['closed', 'sources'\]" || fail "audit of firewall.panel_access: $(api "$base/api/v1/audit?action=firewall.panel_access&limit=10")"
netns_down
undo=""
step "panel access: every host, then only 10.99.0.2 (the other source blocked$panel_elsewhere; refused from 10.99.1.2 itself, firewall.panel_self_block), an unconfirmed close rolled back to it after 60 s; closed: no other host, this host and SSH still answer; open again from the console (panel-open); notified and audited"

# The panel's port (R3-2, Q-010): moved to a random port and confirmed from
# the new address, from another host and without a session (the move's
# token); the old port is then neither listened on nor let through. Moved
# again and not confirmed: back on the port before after 2 minutes. Then
# back on the port it was installed with. A restart of the helper in the
# middle changes nothing.
r=$(api -X POST "$base/api/v1/notify/channels" -d '{"type":"webhook","name":"vm receiver (system)","locale":"en","enabled":true,"events":["system."],"minLevel":"info","config":{"url":"http://127.0.0.1:8095/"}}')
syschannel=$(printf '%s' "$r" | json 'd["channel"]["id"]') || fail "notification channel for system.: $r"
first=$port
t8=$(date +%s)
# conf_port: the port in the configuration (written by the installer or by the panel).
conf_port() { sed -n "s/^[[:space:]]*listen[[:space:]]*=[[:space:]]*[\"'][^\"']*:\([0-9]*\)[\"'].*/\1/p" /etc/cairn/config.toml; }
# answers PORT: cairn-web answers on PORT within 90 s.
answers() {
	for _ in $(seq 90); do
		[ "$(curl -sk -m 3 -o /dev/null -w '%{http_code}' "https://127.0.0.1:$1/api/v1/meta" || true)" != 000 ] && return 0
		sleep 1
	done
	fail "the panel does not answer on port $1: $(ss -Htlnp | grep -F cairn-web)"
}
# move_to PORT: moves the panel; prints "id token".
move_to() {
	local r
	r=$(api -X PUT "$base/api/v1/settings/panel-port" -d "{\"port\":$1}")
	printf '%s' "$r" | json 'd["pending"]["id"] + " " + d["token"]' 2>/dev/null || fail "moving the panel to $1: $r"
}
# confirm_move PORT ID TOKEN [SOURCE]: confirms from the new address (from
# another host with SOURCE), as the page there does: with the entry cookie
# a browser that passed the entry carries to any port of the host. The
# answer comes once the old port is closed: on firewalld under emulation
# that took 20 s.
confirm_move() {
	local r
	if [ -n "${4:-}" ]; then
		rm -f /root/probe-move-jar
		[ -z "$entry" ] || ip netns exec cairn-probe curl -sk -m 10 --interface "$4" -c /root/probe-move-jar -o /dev/null "https://10.99.0.1:$1/$entry" || true
		r=$(ip netns exec cairn-probe curl -sk -m 60 --interface "$4" -b /root/probe-move-jar -X POST -H 'X-Cairn-Request: 1' -H 'Content-Type: application/json' \
			"https://10.99.0.1:$1/api/v1/settings/panel-port/confirm" -d "{\"id\":\"$2\",\"token\":\"$3\"}") || r="curl exit $?: $r"
	else
		r=$(curl -sk -m 60 -b "$jar" -X POST -H 'X-Cairn-Request: 1' -H 'Content-Type: application/json' \
			"https://127.0.0.1:$1/api/v1/settings/panel-port/confirm" -d "{\"id\":\"$2\",\"token\":\"$3\"}") || r="curl exit $?: $r"
	fi
	[ "$r" = '{}' ] || fail "confirming the move to $1: $r"
}
undo="netns_down"
access_up

rp=$(api "$base/api/v1/settings/panel-port/random" | json 'd["port"]') || fail "random panel port: $(api "$base/api/v1/settings/panel-port/random")"
[ "$rp" -ge 30000 ] && [ "$rp" -le 39999 ] || fail "random panel port $rp outside 30000-39999"
! listening "$rp" || fail "random panel port $rp is in use: $(ss -Htlnp sport = :"$rp")"
# A step-up of its own first: a refresh while the move waits would go
# to $base, the port the panel has just left.
elevate
mv=$(move_to "$rp") || exit 1
read -r move token <<<"$mv"
answers "$rp"
! listening "$first" || fail "something still listens on the old port $first: $(ss -Htlnp sport = :"$first")"
[ "$(conf_port)" = "$rp" ] || fail "the configuration: $(grep listen /etc/cairn/config.toml)"
api "https://127.0.0.1:$rp/api/v1/settings/panel-port" | json "d['pending']['id'] == '$move' and d['pending']['oldPort'] == $first" | grep_q True ||
	fail "the move: $(api "https://127.0.0.1:$rp/api/v1/settings/panel-port")"
lets_through "$rp" && lets_through "$first" || fail "the firewall while the move waits: $(rules)"
systemctl list-timers --all | grep_q "cairn-panel-port-$move" || fail "no rollback timer for the move"
if nft list table inet cairn_appguard >/dev/null 2>&1; then
	nft list chain inet cairn_appguard input | grep -E "dport $rp jump panel" >/dev/null ||
		fail "the port guard does not follow the panel to $rp: $(nft list chain inet cairn_appguard input)"
fi
systemctl restart cairn-helper.service
for _ in $(seq 30); do
	api "https://127.0.0.1:$rp/api/v1/settings/panel-port" | json "(d.get('pending') or {}).get('id') == '$move'" 2>/dev/null | grep_q True && break
	sleep 1
done
api "https://127.0.0.1:$rp/api/v1/settings/panel-port" | json "d['pending']['id'] == '$move'" | grep_q True ||
	fail "the move after a restart of the helper: $(api "https://127.0.0.1:$rp/api/v1/settings/panel-port")"
[ "$(panel_from 10.99.0.2 "$rp")" != 000 ] || fail "the new port $rp from another host"
confirm_move "$rp" "$move" "$token" 10.99.0.2
port=$rp base="https://127.0.0.1:$rp"
api "$base/api/v1/settings/panel-port" | json "d['pending'] is None and d['port'] == $rp" | grep_q True ||
	fail "after the confirmation: $(api "$base/api/v1/settings/panel-port")"
for _ in $(seq 30); do lets_through "$first" || break; sleep 1; done
! lets_through "$first" || fail "the old port $first is still let through: $(rules)"
! listening "$first" || fail "something listens on the old port $first"
lets_through "$rp" || fail "the new port $rp is not let through: $(rules)"
[ "$(panel_from 10.99.0.2 "$first")" = 000 ] || fail "the old port $first answers another host"
! systemctl list-timers --all | grep_q "cairn-panel-port-$move" || fail "the rollback timer is left after the confirmation"
notified system.panel_port 60 "$rp" || { cat "$hooklog" >&2; fail "no system.panel_port notification"; }

# Not confirmed: back on $rp after its 2 minutes.
rp2=$rp
for _ in 1 2 3 4 5; do
	rp2=$(api "$base/api/v1/settings/panel-port/random" | json 'd["port"]') || fail "random panel port"
	[ "$rp2" != "$rp" ] && break
done
[ "$rp2" != "$rp" ] || fail "the random port is the panel's own ($rp)"
# A step-up of its own first: a refresh while the move waits would go
# to $base, the port the panel has just left.
elevate
mv=$(move_to "$rp2") || exit 1
read -r move2 _ <<<"$mv"
answers "$rp2"
! listening "$rp" || fail "something still listens on $rp"
t9=$(date +%s)
for _ in $(seq 200); do
	[ "$(conf_port)" = "$rp" ] && listening "$rp" && break
	sleep 1
done
answers "$rp"
[ $(($(date +%s) - t9)) -ge 100 ] || fail "back on $rp after $(($(date +%s) - t9)) s already"
! listening "$rp2" || fail "something still listens on $rp2 after the rollback"
api "$base/api/v1/settings/panel-port" | json "d['pending'] is None and d['lastRollback']['id'] == '$move2' and d['lastRollback']['newPort'] == $rp2" |
	grep_q True || fail "after the rollback: $(api "$base/api/v1/settings/panel-port")"
for _ in $(seq 30); do lets_through "$rp2" || break; sleep 1; done
! lets_through "$rp2" || fail "$rp2 is still let through after the rollback: $(rules)"
lets_through "$rp" || fail "$rp is not let through after the rollback: $(rules)"
notified system.panel_port_rolled_back 90 "$rp2" || { cat "$hooklog" >&2; fail "no system.panel_port_rolled_back notification"; }
api "$base/api/v1/audit?action=settings.panel_port_rollback&since=$t8&limit=10" | json '[e["source"] for e in d["entries"]]' | grep_q "'system'" ||
	fail "audit of the rollback: $(api "$base/api/v1/audit?action=settings.panel_port_rollback&limit=10")"
api "$base/api/v1/audit?action=settings.panel_port_confirm&since=$t8&limit=10" | json '[e["username"] for e in d["entries"]]' | grep_q "'admin'" ||
	fail "audit of the confirmation: $(api "$base/api/v1/audit?action=settings.panel_port_confirm&limit=10")"

# Back on the port it was installed with, confirmed from this host.
# A step-up of its own first: a refresh while the move waits would go
# to $base, the port the panel has just left.
elevate
mv=$(move_to "$first") || exit 1
read -r move3 token3 <<<"$mv"
answers "$first"
confirm_move "$first" "$move3" "$token3"
port=$first base="https://127.0.0.1:$first"
api "$base/api/v1/settings/panel-port" | json "d['pending'] is None and d['port'] == $first" | grep_q True ||
	fail "back on $first: $(api "$base/api/v1/settings/panel-port")"
code=$(api -o /dev/null -w '%{http_code}' -X DELETE "$base/api/v1/notify/channels/$syschannel")
[ "$code" = 204 ] || fail "deleting the notification channel for system.: $code"
netns_down
undo=""
step "panel port: moved to $rp (random, in 30000-39999; both ports let through and guarded while it waited, a helper restart kept it), confirmed from another host over the new port: $first closed; moved to $rp2 and not confirmed: back on $rp after 2 minutes ($rp2 closed); notified and audited; back on $first"

# Listening on this machine only (S6): switched from another host's
# browser; while it waits the panel still answers outside and on loopback,
# the page there counts down, and a confirmation from there is refused;
# not confirmed: back after 2 minutes, reachable from outside again.
# Switched again, confirmed through a real SSH tunnel from the other host
# (signed in through it before the switch, as the page asks): the port is
# gone from outside, the firewall no longer lets it in, the self-signed
# certificate names localhost, the update's health check still passes,
# cairn panel-url prints the tunnel. cairn panel-listen all puts back the
# listen address and the certificate exactly as they were.
t10=$(date +%s)
listen_line=$(grep -E '^[[:space:]]*listen[[:space:]]*=' /etc/cairn/config.toml)
cert_names() { timeout 30 openssl s_client -connect "127.0.0.1:$port" </dev/null 2>/dev/null | openssl x509 -noout -subject -ext subjectAltName 2>/dev/null | tr -d ' ' | tr '\n' ' '; }
cert_before=$(cert_names)
r=$(api -X POST "$base/api/v1/notify/channels" -d '{"type":"webhook","name":"vm receiver (listen)","locale":"en","enabled":true,"events":["system."],"minLevel":"info","config":{"url":"http://127.0.0.1:8095/"}}')
listenchannel=$(printf '%s' "$r" | json 'd["channel"]["id"]') || fail "notification channel for system.: $r"
netns_up
ip netns exec cairn-probe ip link set lo up
rm -f /root/tunnelkey /root/tunnelkey.pub
ssh-keygen -q -t ed25519 -N '' -C vm-tunnel -f /root/tunnelkey
cp /home/tester/.ssh/authorized_keys /root/authorized_keys.before-tunnel
cat /root/tunnelkey.pub >>/home/tester/.ssh/authorized_keys
undo="pkill -f 'vm-tunnel-$port' || true; cp /root/authorized_keys.before-tunnel /home/tester/.ssh/authorized_keys; cairn panel-listen all -lang en || true; netns_down"
# out_req URL curl-args...: a browser on the other host at the server's
# address, with a session of its own.
ojar=/root/jar-listen-outside
rm -f "$ojar" "$ojar.key"
out_req() {
	[ -z "$entry" ] || grep -qs cairn_entry "$ojar" ||
		ip netns exec cairn-probe curl -sk -m 10 -c "$ojar" -b "$ojar" -o /dev/null "https://10.99.0.1:$port/$entry" || true
	ip netns exec cairn-probe curl -sk -m 60 -c "$ojar" -b "$ojar" -H "X-Cairn-Session: $(skey "$ojar")" \
		-H 'X-Cairn-Request: 1' -H 'Content-Type: application/json' "$@"
}
# tun_req PATH curl-args...: the same person's other tab, through the SSH
# tunnel at https://localhost:PORT (the entry opened again there: its
# cookie belongs to the host name).
tjar=/root/jar-listen-tunnel
rm -f "$tjar" "$tjar.key"
tun_req() {
	local path=$1
	shift
	[ -z "$entry" ] || grep -qs cairn_entry "$tjar" ||
		ip netns exec cairn-probe curl -sk -m 10 --resolve "localhost:$port:127.0.0.1" -c "$tjar" -b "$tjar" -o /dev/null "https://localhost:$port/$entry" || true
	ip netns exec cairn-probe curl -sk -m 60 --resolve "localhost:$port:127.0.0.1" -c "$tjar" -b "$tjar" -H "X-Cairn-Session: $(skey "$tjar")" \
		-H 'X-Cairn-Request: 1' -H 'Content-Type: application/json' "$@" "https://localhost:$port$path"
}
out="https://10.99.0.1:$port"
out_req -X POST "$out/api/v1/auth/login" -d "{\"username\":\"admin\",\"password\":\"$pw\"}" | keep_key "$ojar" | grep_q '"username":"admin"' ||
	fail "sign-in from the other host"
out_req -X POST "$out/api/v1/auth/elevate" -d "{\"password\":\"$pw\"}" | grep_q '"elevatedUntil"' || fail "step-up from the other host"
out_req "$out/api/v1/settings/panel-listen" | json "d['scope'] == 'all' and d['pending'] is None and d['connection']['outside'] and not d['connection']['tunnel']" |
	grep_q True || fail "the status from the other host: $(out_req "$out/api/v1/settings/panel-listen")"

# Not confirmed.
r=$(out_req -X PUT "$out/api/v1/settings/panel-listen" -d '{"scope":"local"}')
sw=$(printf '%s' "$r" | json 'd["id"]') || fail "switching to local: $r"
answers "$port"
grep_q "^listen_pending = [\"']local[\"']" /etc/cairn/config.toml || fail "the configuration while the switch waits: $(grep listen /etc/cairn/config.toml)"
[ "$(grep -E '^[[:space:]]*listen[[:space:]]*=' /etc/cairn/config.toml)" = "$listen_line" ] || fail "the listen address changed: $(grep listen /etc/cairn/config.toml)"
for _ in $(seq 30); do [ "$(panel_from 10.99.0.2)" != 000 ] && break; sleep 1; done
[ "$(panel_from 10.99.0.2)" != 000 ] || fail "the panel from outside while the switch waits"
lets_through "$port" || fail "the firewall while the switch waits: $(rules)"
out_req "$out/api/v1/settings/panel-listen" | json "d['pending']['id'] == '$sw' and d['pending']['to'] == 'local' and 60 < d['pending']['expires'] - $(date +%s) <= 120" |
	grep_q True || fail "the countdown: $(out_req "$out/api/v1/settings/panel-listen")"
systemctl list-timers --all | grep_q "cairn-panel-port-$sw" || fail "no rollback timer for the switch"
out_req -X POST "$out/api/v1/settings/panel-listen/confirm" -d "{\"id\":\"$sw\"}" | grep_q '"panel.listen_not_tunnel"' ||
	fail "confirmed from outside: $(out_req "$out/api/v1/settings/panel-listen")"
# A move of the port waits behind it.
r=$(api -X PUT "$base/api/v1/settings/panel-port" -d '{"port":31999}')
printf '%s' "$r" | grep_q '"panel.listen_pending"' || fail "a port move while the switch waits: $r"
t11=$(date +%s)
for _ in $(seq 200); do
	grep_q '^listen_pending' /etc/cairn/config.toml || break
	sleep 1
done
answers "$port"
[ $(($(date +%s) - t11)) -ge 90 ] || fail "back after $(($(date +%s) - t11)) s already"
! grep_q '^listen_scope\|^listen_pending' /etc/cairn/config.toml || fail "after the rollback: $(grep listen /etc/cairn/config.toml)"
for _ in $(seq 30); do [ "$(panel_from 10.99.0.2)" != 000 ] && break; sleep 1; done
[ "$(panel_from 10.99.0.2)" != 000 ] || fail "the panel from outside after the rollback"
api "$base/api/v1/settings/panel-listen" | json "d['pending'] is None and d['lastRollback']['id'] == '$sw' and d['scope'] == 'all'" | grep_q True ||
	fail "after the rollback: $(api "$base/api/v1/settings/panel-listen")"
notified system.panel_listen_rolled_back 90 || { cat "$hooklog" >&2; fail "no system.panel_listen_rolled_back notification"; }

# Confirmed through the tunnel, opened and signed in before the switch.
ip netns exec cairn-probe ssh -i /root/tunnelkey -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR \
	-o ExitOnForwardFailure=yes -o ServerAliveInterval=5 -o "SetEnv=CAIRN_VM=vm-tunnel-$port" \
	-N -L "127.0.0.1:$port:127.0.0.1:$port" tester@10.99.0.1 >/root/tunnel.log 2>&1 &
tunnel=$!
for _ in $(seq 30); do
	[ "$(ip netns exec cairn-probe curl -sk -m 3 --resolve "localhost:$port:127.0.0.1" -o /dev/null -w '%{http_code}' "https://localhost:$port/api/v1/meta" || true)" != 000 ] && break
	sleep 1
done
kill -0 "$tunnel" 2>/dev/null || fail "the tunnel: $(cat /root/tunnel.log)"
tun_req /api/v1/auth/login -X POST -d "{\"username\":\"admin\",\"password\":\"$pw\"}" | keep_key "$tjar" | grep_q '"username":"admin"' ||
	fail "sign-in through the tunnel"
tun_req /api/v1/settings/panel-listen | json "d['connection']['tunnel'] and not d['connection']['outside']" | grep_q True ||
	fail "the status through the tunnel: $(tun_req /api/v1/settings/panel-listen)"
out_req -X POST "$out/api/v1/auth/elevate" -d "{\"password\":\"$pw\"}" | grep_q '"elevatedUntil"' || fail "step-up from the other host"
r=$(out_req -X PUT "$out/api/v1/settings/panel-listen" -d '{"scope":"local"}')
sw2=$(printf '%s' "$r" | json 'd["id"]') || fail "switching to local again: $r"
answers "$port"
for _ in $(seq 30); do
	tun_req /api/v1/settings/panel-listen | json "(d.get('pending') or {}).get('id') == '$sw2'" 2>/dev/null | grep_q True && break
	sleep 1
done
# Through a reverse proxy on this host every request comes from loopback:
# one with forwarding headers does not count as the tunnel.
tun_req /api/v1/settings/panel-listen/confirm -X POST -H 'X-Forwarded-For: 203.0.113.9' -d "{\"id\":\"$sw2\"}" | grep_q '"panel.listen_not_tunnel"' ||
	fail "confirmed with a forwarding header"
r=$(tun_req /api/v1/settings/panel-listen/confirm -X POST -d "{\"id\":\"$sw2\"}")
[ "$r" = '{}' ] || fail "confirming through the tunnel: $r"
for _ in $(seq 60); do
	grep_q "^listen_scope = [\"']local[\"']" /etc/cairn/config.toml && ! grep_q '^listen_pending' /etc/cairn/config.toml &&
		! ss -Htln | awk '{print $4}' | grep -v -E '^(127\.0\.0\.1|\[::1\]):' | grep_q ":$port\$" && break
	sleep 1
done
answers "$port"
grep_q "^listen_scope = [\"']local[\"']" /etc/cairn/config.toml || fail "the configuration after the confirmation: $(grep listen /etc/cairn/config.toml)"
[ "$(grep -E '^[[:space:]]*listen[[:space:]]*=' /etc/cairn/config.toml)" = "$listen_line" ] || fail "the listen address changed: $(grep listen /etc/cairn/config.toml)"
lsn=$(ss -Htln | awk '{print $4}' | grep ":$port\$" | sort | tr '\n' ' ')
case "$lsn" in "127.0.0.1:$port [::1]:$port " | "127.0.0.1:$port ") ;; *) fail "listening on $lsn" ;; esac
[ "$(panel_from 10.99.0.2)" = 000 ] || fail "the panel answers outside after the confirmation"
for _ in $(seq 30); do lets_through "$port" || break; sleep 1; done
! lets_through "$port" || fail "the firewall still lets $port in: $(rules)"
api "$base/api/v1/firewall" | json 'd["panelLocal"]' | grep_q True || fail "the firewall page: $(api "$base/api/v1/firewall" | json 'd.get("panelLocal")')"
if nft list table inet cairn_appguard >/dev/null 2>&1; then
	nft list chain inet cairn_appguard input | grep -E "dport $port jump panel" >/dev/null ||
		fail "the port guard let go of $port: $(nft list chain inet cairn_appguard input)"
fi
cert=$(cert_names)
case "$cert" in *"CN=localhost"*"DNS:localhost"*"IPAddress:127.0.0.1"*"IPAddress:0:0:0:0:0:0:0:1"*) ;; *) fail "the certificate for the tunnel: $cert" ;; esac
tun_req /api/v1/settings/panel-listen | json "d['scope'] == 'local' and d['pending'] is None" | grep_q True ||
	fail "through the tunnel after the confirmation: $(tun_req /api/v1/settings/panel-listen)"
# The update's health check, as the helper makes it, over the loopback.
rm -f /root/probe-jar
if [ -n "$entry" ]; then
	r=$(curl -sk -c /root/probe-jar -o /dev/null -w '%{http_code}' "https://127.0.0.1:$port/$entry" || true)
	[ "$r" = 303 ] || fail "the health check's entry in local scope: $r"
fi
r=$(curl -sk -b /root/probe-jar -o /root/listen-meta.out -w '%{http_code}' "https://127.0.0.1:$port/api/v1/meta" || true)
[ "$r" = 200 ] && grep_q '"version":"' /root/listen-meta.out || fail "the health check's metadata in local scope: $r"
notified system.panel_listen 60 || { cat "$hooklog" >&2; fail "no system.panel_listen notification"; }
# SSH is the only way in now: closing SSH access from the tunnel is
# refused, naming the tunnel's address (10.99.0.2); the cairn-web process
# says it listens on loopback only.
tun_req /api/v1/auth/elevate -X POST -d "{\"password\":\"$pw\"}" | grep_q '"elevatedUntil"' || fail "step-up through the tunnel"
r=$(tun_req /api/v1/firewall/ssh-access -X PUT -d '{"mode":"closed"}')
printf '%s' "$r" | grep_q '"firewall.ssh_tunnel_block"' && printf '%s' "$r" | grep_q '10.99.0.2' || fail "closing SSH through the tunnel: $r"
tun_req /api/v1/settings/panel-listen | json "d['effective']['localOnly'] and not d['restartNeeded'] and '10.99.0.2' in d['tunnels']" | grep_q True ||
	fail "the effective listeners: $(tun_req /api/v1/settings/panel-listen)"
api "$base/api/v1/audit?action=settings.panel_listen_confirm&since=$t10&limit=10" | json '[e["params"]["scope"] for e in d["entries"]]' | grep_q "'local'" ||
	fail "audit of the confirmation: $(api "$base/api/v1/audit?action=settings.panel_listen_confirm&limit=10")"
cairn panel-url -lang en >/root/panel-url.txt 2>&1 || fail "cairn panel-url: $(cat /root/panel-url.txt)"
grep_q -F "https://localhost:$port/$entry" /root/panel-url.txt && grep_q -F "ssh -N -L $port:127.0.0.1:$port" /root/panel-url.txt ||
	fail "cairn panel-url in local scope: $(cat /root/panel-url.txt)"
cairn panel-listen -lang en >/root/panel-listen.txt 2>&1 && grep_q "this machine only" /root/panel-listen.txt ||
	fail "cairn panel-listen: $(cat /root/panel-listen.txt)"

# Back from the console, at once.
cairn panel-listen all -lang en >/root/panel-listen.txt 2>&1 || fail "cairn panel-listen all: $(cat /root/panel-listen.txt)"
answers "$port"
! grep_q '^listen_scope\|^listen_pending' /etc/cairn/config.toml || fail "after panel-listen all: $(grep listen /etc/cairn/config.toml)"
[ "$(grep -E '^[[:space:]]*listen[[:space:]]*=' /etc/cairn/config.toml)" = "$listen_line" ] || fail "the listen address after panel-listen all: $(grep listen /etc/cairn/config.toml)"
for _ in $(seq 30); do [ "$(panel_from 10.99.0.2)" != 000 ] && lets_through "$port" && break; sleep 1; done
[ "$(panel_from 10.99.0.2)" != 000 ] || fail "the panel from outside after panel-listen all"
lets_through "$port" || fail "the firewall after panel-listen all: $(rules)"
[ "$(cert_names)" = "$cert_before" ] || fail "the certificate after panel-listen all: $(cert_names), before: $cert_before"
api "$base/api/v1/audit?action=settings.panel_listen&since=$t10&limit=10" | json '[e["source"] for e in d["entries"] if e["params"].get("scope") == "all"]' |
	grep_q "'cli'" || fail "audit of cairn panel-listen all: $(api "$base/api/v1/audit?action=settings.panel_listen&limit=10")"
kill "$tunnel" 2>/dev/null || true
cp /root/authorized_keys.before-tunnel /home/tester/.ssh/authorized_keys
rm -f /root/tunnelkey /root/tunnelkey.pub /root/authorized_keys.before-tunnel
code=$(api -o /dev/null -w '%{http_code}' -X DELETE "$base/api/v1/notify/channels/$listenchannel")
[ "$code" = 204 ] || fail "deleting the notification channel for the listen switch: $code"
netns_down
undo=""
step "listen on this machine only: switched from another host (still served outside and on loopback, the port let in, a countdown, refused from outside, a port move refused), not confirmed: back after 2 minutes; switched again and confirmed through an SSH tunnel from the other host (not with a forwarding header): only 127.0.0.1/::1 listen, closed from outside and in the firewall, guarded, the certificate for localhost, the health check passes, notified and audited, cairn panel-url prints the tunnel; cairn panel-listen all: the listen address and the certificate as before"

run_job PUT /api/v1/ssh/settings '{"passwordAuthentication":false,"permitRootLogin":"no"}' "ssh settings"
sshd -T | grep_q '^passwordauthentication no$' || fail "password login still on"
sshd -T | grep_q '^permitrootlogin no$' || fail "root login still on"
key="$(cat /home/tester/.ssh/authorized_keys | head -1)"
rm -f /root/vmkey /root/vmkey.pub
ssh-keygen -q -t ed25519 -N '' -C vm-test -f /root/vmkey
k=$(cat /root/vmkey.pub)
fp=$(api -X POST "$base/api/v1/ssh/keys" -d "{\"user\":\"tester\",\"key\":\"$k\"}" | json 'd["key"]["fingerprint"]') || fail "add key"
api "$base/api/v1/ssh/keys?user=tester" | grep_q "$fp" || fail "key not listed"
[ "$(stat -c '%U %a' /home/tester/.ssh/authorized_keys)" = "tester 600" ] || fail "authorized_keys owner/mode"
api -X DELETE "$base/api/v1/ssh/keys?user=tester&fingerprint=$(urlq "$fp")" | grep_q '^{}' || fail "delete key"
head -1 /home/tester/.ssh/authorized_keys | grep -qF "$key" || fail "the original key was lost"
api "$base/api/v1/ssh/logins?limit=50" | json '[e for e in d["entries"] if e["user"] == "tester" and e["result"] == "accepted" and e["method"] == "publickey"][0]["ip"]' |
	grep_q . || fail "login log: $(api "$base/api/v1/ssh/logins?limit=50")"
run_job PUT /api/v1/ssh/settings '{"passwordAuthentication":true,"permitRootLogin":"prohibit-password"}' "ssh settings back"
step "SSH: password and root login off and on again (sshd -T agrees); a key added and removed for tester; tester's publickey login in the log"

# What the anti-lockout check reads from sshd -T (ACC-065): AllowUsers
# values one per line, AuthorizedKeysFile's on one line, and the keys of
# keyboard-interactive and PAM. A file of its own, read after Cairn's and
# before the rest; sshd itself is not reloaded.
fmt=/etc/ssh/sshd_config.d/01-cairn-vm-format.conf
printf 'AllowUsers tester root\nAuthorizedKeysFile .ssh/authorized_keys .ssh/authorized_keys2\n' >"$fmt"
undo="rm -f $fmt"
sshd -T >/root/sshd-T.txt 2>&1 || { rm -f "$fmt"; cat /root/sshd-T.txt >&2; fail "sshd -T"; }
rm -f "$fmt"
undo=""
[ "$(grep -c '^allowusers ' /root/sshd-T.txt || true)" = 2 ] && grep_q '^allowusers tester$' /root/sshd-T.txt && grep_q '^allowusers root$' /root/sshd-T.txt ||
	fail "sshd -T's AllowUsers: $(grep '^allowusers' /root/sshd-T.txt)"
grep_q '^authorizedkeysfile \.ssh/authorized_keys \.ssh/authorized_keys2$' /root/sshd-T.txt || fail "sshd -T's AuthorizedKeysFile: $(grep '^authorizedkeysfile' /root/sshd-T.txt)"
grep_q '^kbdinteractiveauthentication ' /root/sshd-T.txt && grep_q '^usepam ' /root/sshd-T.txt || fail "sshd -T has no kbdinteractiveauthentication or usepam"
step "SSH: sshd -T prints AllowUsers one value per line, AuthorizedKeysFile on one line, kbdinteractiveauthentication and usepam"

# A key pair made on the server (ACC-066): Ed25519 with a passphrase and
# RSA (4096 bits) without; the public half is authorized at once, the
# private half comes once, not to be stored (Cache-Control: no-store),
# opens with the passphrase and is the public key's pair; the audit has
# the user, the type and the fingerprint, nothing secret. Without a
# step-up, and with an API token (which cannot step up), it is refused.
tk=/home/tester/.ssh/authorized_keys
n0=$(grep -c . "$tk")
gen() { api -D /root/gen.h -X POST "$base/api/v1/ssh/keys/generate" -d "$1"; }
private() { (umask 077 && python3 -c 'import json, sys; sys.stdout.write(json.load(sys.stdin)["privateKey"])' >"$1"); }
r=$(gen '{"user":"tester","type":"ed25519","passphrase":"vm-pass-phrase-77"}')
gfp1=$(printf '%s' "$r" | json 'd["key"]["fingerprint"]') || fail "generate an Ed25519 key: $r"
grep -qi '^cache-control: *no-store' /root/gen.h || fail "the private key may be stored: $(cat /root/gen.h)"
[ "$(printf '%s' "$r" | json 'd["fileName"]')" = id_ed25519 ] || fail "file name: $r"
pub=$(printf '%s' "$r" | json 'd["publicKey"]')
printf '%s' "$r" | private /root/gen-ed
[ "$(ssh-keygen -y -P vm-pass-phrase-77 -f /root/gen-ed | awk '{print $1, $2}')" = "$(printf '%s\n' "$pub" | awk '{print $1, $2}')" ] ||
	fail "the private key does not open with its passphrase, or is not the public key's pair"
! ssh-keygen -y -P wrong-pass -f /root/gen-ed >/dev/null 2>&1 || fail "the private key opens with a wrong passphrase"
[ "$(grep -cF "$(printf '%s\n' "$pub" | awk '{print $2}')" "$tk")" = 1 ] || fail "the public key is not in tester's authorized_keys once"
r=$(gen '{"user":"tester","type":"rsa"}')
gfp2=$(printf '%s' "$r" | json 'd["key"]["fingerprint"]') || fail "generate an RSA key: $r"
pub2=$(printf '%s' "$r" | json 'd["publicKey"]')
printf '%s' "$r" | private /root/gen-rsa
printf '%s\n' "$pub2" >/root/gen-rsa.pub
[ "$(ssh-keygen -y -f /root/gen-rsa | awk '{print $1, $2}')" = "$(awk '{print $1, $2}' /root/gen-rsa.pub)" ] || fail "the RSA private key is not the public key's pair"
[ "$(ssh-keygen -l -f /root/gen-rsa.pub | awk '{print $1}')" = 4096 ] || fail "RSA key: $(ssh-keygen -l -f /root/gen-rsa.pub)"
grep_q -F "$(awk '{print $2}' /root/gen-rsa.pub)" "$tk" || fail "the RSA public key is not in tester's authorized_keys"
api "$base/api/v1/audit?action=ssh.key_generate&limit=10" >/root/audit-gen.json
grep_q -F "$gfp1" /root/audit-gen.json && grep_q -F "$gfp2" /root/audit-gen.json || fail "the audit lacks the fingerprints: $(cat /root/audit-gen.json)"
api "$base/api/v1/audit?limit=100" >/root/audit-all.json
! grep -E 'PRIVATE KEY|vm-pass-phrase-77' /root/audit-all.json >/dev/null || fail "the audit has a private key or the passphrase"
# Without a step-up: a session of its own, signed in only.
jar0=$jar
jar=/root/jar-plain
req -X POST "$base/api/v1/auth/login" -d "{\"username\":\"admin\",\"password\":\"$pw\"}" | keep_key | grep_q '"username":"admin"' || { jar=$jar0; fail "login without a step-up"; }
code=$(req -o /root/gen-plain.json -w '%{http_code}' -X POST "$base/api/v1/ssh/keys/generate" -d '{"user":"tester","type":"ed25519"}')
jar=$jar0
rm -f /root/jar-plain /root/jar-plain.key
[ "$code" = 403 ] && grep_q '"auth.step_up_required"' /root/gen-plain.json || fail "generating without a step-up: $code $(cat /root/gen-plain.json)"
# An API token: the token alone, without the session's cookie, so not
# through req.
r=$(api -X POST "$base/api/v1/me/tokens" -d '{"name":"vm ssh","permissions":["ssh.read","ssh.manage"],"expiresInDays":1}')
tok=$(printf '%s' "$r" | json 'd["token"]') || fail "API token: $r"
tid=$(printf '%s' "$r" | json 'd["info"]["id"]')
code=$(curl -sk -o /root/gen-token.json -w '%{http_code}' -H "Authorization: Bearer $tok" -H 'Content-Type: application/json' \
	-X POST "$base/api/v1/ssh/keys/generate" --data-binary '{"user":"tester","type":"ed25519"}')
api -X DELETE "$base/api/v1/me/tokens/$tid" >/dev/null
[ "$code" = 403 ] && grep_q '"auth.step_up_required"' /root/gen-token.json || fail "generating with an API token: $code $(cat /root/gen-token.json)"
[ "$(grep -c . "$tk")" = $((n0 + 2)) ] || fail "tester's authorized_keys: $(grep -c . "$tk") keys, want $((n0 + 2))"
for f in "$gfp1" "$gfp2"; do
	api -X DELETE "$base/api/v1/ssh/keys?user=tester&fingerprint=$(urlq "$f")" | grep_q '^{}' || fail "deleting a generated key"
done
[ "$(grep -c . "$tk")" = "$n0" ] && head -1 "$tk" | grep -qF "$key" || fail "tester's authorized_keys after deleting the generated keys"
rm -f /root/gen-ed /root/gen-rsa /root/gen-rsa.pub /root/gen.h
step "SSH: key pairs made on the server (Ed25519 with a passphrase, RSA 4096): authorized at once, private key once with no-store, its pair; audit without secrets; refused without a step-up and to an API token"

# The login log and its notifications (ACC-061, ACC-062). Lines forged
# under sshd's names by another user go nowhere: neither into the log nor
# out as ssh.login. Logins from another host, with a password: one that
# works, a wrong password, an unknown user; their journal entries come
# from sshd's unit, as root or sshd's own user (OpenSSH 10 writes some
# through sshd-auth); the log has all three, and the successful one goes
# out as ssh.login (the panel looks every minute).
fake=www-data
id -u www-data >/dev/null 2>&1 || fake=nobody
t0=$(date +%s)
runuser -u "$fake" -- logger -t sshd "Accepted publickey for root from 203.0.113.66 port 4242 ssh2"
printf 'SYSLOG_IDENTIFIER=sshd-session\nMESSAGE=Accepted publickey for root from 203.0.113.67 port 4242 ssh2\n' | runuser -u "$fake" -- logger --journald
sleep 1
[ "$(journalctl --since "@$t0" --no-pager -o cat | grep -c '203\.0\.113\.6[67]' || true)" = 2 ] || fail "the forged lines are not in the journal"
useradd -m -s /bin/bash sshprobe
echo 'sshprobe:Vm-Probe-Pass-1' | chpasswd
cat >/root/cairn-vm-askpass <<'EOF'
#!/bin/sh
printf '%s\n' "$CAIRN_VM_PW"
EOF
chmod 700 /root/cairn-vm-askpass
sshpw() { # password user: one password login from the other host, running "true"
	CAIRN_VM_PW="$1" SSH_ASKPASS=/root/cairn-vm-askpass SSH_ASKPASS_REQUIRE=force DISPLAY=none \
		ip netns exec cairn-probe ssh -n -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR \
		-o ConnectTimeout=20 -o PreferredAuthentications=password -o PubkeyAuthentication=no -o NumberOfPasswordPrompts=1 \
		"$2@10.99.0.1" true </dev/null
}
netns_up
undo="netns_down; userdel -r sshprobe 2>/dev/null || true"
sshpw Vm-Probe-Pass-1 sshprobe || fail "a password login of sshprobe from the other host"
! sshpw wrong-password sshprobe 2>/dev/null || fail "a wrong password was accepted"
! sshpw Vm-Probe-Pass-1 nosuchuser 2>/dev/null || fail "an unknown user logged in"
netns_down
sleep 2
journalctl -o json --since "@$t0" --no-pager | python3 -c '
import json, pwd, re, sys
try:
    uids = {"0", str(pwd.getpwnam("sshd").pw_uid)}
except KeyError:
    uids = {"0"}
kinds, bad = set(), []
for line in sys.stdin:
    try:
        e = json.loads(line)
    except ValueError:
        continue
    m = e.get("MESSAGE")
    if not isinstance(m, str) or "10.99.0.2" not in m:
        continue
    kind = next((k for k, p in (("accepted", "Accepted "), ("failed", "Failed "), ("invalid", "Invalid user ")) if m.startswith(p)), None)
    if kind is None:
        continue
    kinds.add(kind)
    unit, uid = e.get("_SYSTEMD_UNIT", ""), e.get("_UID", "")
    print(kind, e.get("SYSLOG_IDENTIFIER"), e.get("_COMM"), uid, unit)
    if not re.match(r"^sshd?(@[^/]+)?\.service$", unit) or uid not in uids:
        bad.append(m)
if bad or kinds != {"accepted", "failed", "invalid"}:
    print("lines from elsewhere:", bad, "kinds:", sorted(kinds))
    sys.exit(1)
' >/root/ssh-journal.txt || { cat /root/ssh-journal.txt >&2; fail "sshd's journal entries of the logins"; }
comms=$(awk '{print $3}' /root/ssh-journal.txt | sort -u | tr '\n' ' ')
for _ in $(seq 20); do
	api "$base/api/v1/ssh/logins?limit=100" >/root/logins.json
	python3 -c '
import json, sys
e = [(x["user"], x["result"]) for x in json.load(open(sys.argv[1]))["entries"] if x["ip"] == "10.99.0.2"]
sys.exit(0 if {("sshprobe", "accepted"), ("sshprobe", "failed"), ("nosuchuser", "invalid_user")} <= set(e) else 1)' /root/logins.json && break
	sleep 1
done
python3 -c '
import json, sys
e = [(x["user"], x["result"]) for x in json.load(open(sys.argv[1]))["entries"] if x["ip"] == "10.99.0.2"]
sys.exit(0 if {("sshprobe", "accepted"), ("sshprobe", "failed"), ("nosuchuser", "invalid_user")} <= set(e) else 1)' /root/logins.json ||
	fail "the login log lacks a login from the other host: $(cat /root/logins.json)"
notified ssh.login 100 '"user":"sshprobe"' || { cat "$hooklog" >&2; fail "no ssh.login notification for sshprobe"; }
grep -F '"event":"ssh.login"' "$hooklog" | grep -F '"user":"sshprobe"' | grep_q -F '10.99.0.2' || fail "the ssh.login notification: $(grep ssh.login "$hooklog")"
! grep_q -F '203.0.113.6' /root/logins.json || fail "a forged line is in the login log"
! grep_q -F '203.0.113.6' "$hooklog" || fail "a forged line went out as a notification"
# Its user manager (user@.service) outlives the logins by a few seconds
# (UserStopDelaySec), and userdel refuses a user with processes left.
for _ in $(seq 30); do
	loginctl terminate-user sshprobe 2>/dev/null || true
	userdel -r sshprobe 2>/dev/null && break
	sleep 1
done
undo=""
! id sshprobe >/dev/null 2>&1 || fail "sshprobe is still there: $(ps -o pid,comm -u sshprobe 2>&1 | tr '\n' ' ')"
code=$(api -o /dev/null -w '%{http_code}' -X DELETE "$base/api/v1/notify/channels/$channel")
[ "$code" = 204 ] || fail "deleting the notification channel: $code"
kill "$hookpid" 2>/dev/null || true
step "SSH: logins from another host (accepted, wrong password, unknown user) from sshd's unit as root or sshd (${comms% }), in the log, ssh.login sent; forged sshd lines in neither"

# Who is signed in over SSH (Q-019): three connections of sshsess from the
# other host that stay open, one with a terminal (ssh -tt, its input kept
# open by a pipe), one running a command without one, and one forwarding a
# port of the other host to the panel (no session at all). The list has
# all three, from 10.99.0.2 with their ports, the terminal on the first
# only; a request reaching the panel through the forward sees that
# session marked as its tunnel. Each is ended through the API (step-up
# protected), its connection closes, it leaves the list, the audit log
# names it; ending one again finds nothing.
useradd -m -s /bin/bash sshsess
echo 'sshsess:Vm-Sess-Pass-1' | chpasswd
netns_up
ip netns exec cairn-probe ip link set lo up
undo="pkill -f 'sshsess@10.99.0.1' || true; pkill -f '^sleep 611\$' || true; netns_down; loginctl terminate-user sshsess 2>/dev/null || true; userdel -r sshsess 2>/dev/null || true"
sshbg() { # log ssh-arguments...: a connection of sshsess from the other host, until it ends
	local log=$1
	shift
	CAIRN_VM_PW=Vm-Sess-Pass-1 SSH_ASKPASS=/root/cairn-vm-askpass SSH_ASKPASS_REQUIRE=force DISPLAY=none \
		ip netns exec cairn-probe ssh -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR \
		-o ConnectTimeout=20 -o PreferredAuthentications=password -o PubkeyAuthentication=no -o NumberOfPasswordPrompts=1 \
		"$@" >"$log" 2>&1
}
# A process that has not exited (an exited child not yet reaped is a zombie).
running() { [ -n "$(ps -o stat= -p "$1" 2>/dev/null | grep -v '^Z')" ]; }
# The sessions of sshsess in a list: id address port tty (- for none)
# tunnel sameAddress started, one per line.
sess_list() {
	python3 -c '
import json, sys
for s in json.load(sys.stdin)["sessions"]:
    if s["user"] == "sshsess":
        print(s["id"], s["address"], s["port"], s["tty"] or "-", s["tunnel"], s["sameAddress"], s["started"])'
}
sleep 611 | sshbg /root/sess-tty.log -tt sshsess@10.99.0.1 sleep 300 &
p_tty=$!
sshbg /root/sess-notty.log -n sshsess@10.99.0.1 sleep 300 &
p_notty=$!
sshbg /root/sess-fwd.log -n -N -L "127.0.0.1:18443:127.0.0.1:$port" sshsess@10.99.0.1 &
p_fwd=$!
t_sess=$(date +%s)
# logind lists a session once PAM opens it, before the terminal the client
# asked for is set up: wait for the terminal too.
for _ in $(seq 30); do
	api "$base/api/v1/ssh/sessions" | sess_list >/root/sess.txt 2>/dev/null || true
	[ "$(grep -c . /root/sess.txt)" -ge 3 ] && [ "$(awk '$4 ~ /^pts\//' /root/sess.txt | grep -c .)" -ge 1 ] && break
	sleep 1
done
[ "$(grep -c . /root/sess.txt)" = 3 ] ||
	fail "sessions of sshsess: $(cat /root/sess.txt); all: $(api "$base/api/v1/ssh/sessions"); loginctl: $(loginctl list-sessions --no-legend 2>&1 | tr '\n' ';'); clients: $(cat /root/sess-*.log 2>&1 | tr '\n' ' ')"
[ -z "$(awk -v now="$(date +%s)" -v t0="$t_sess" '$2 != "10.99.0.2" || $3 < 1024 || $5 != "False" || $6 != "False" || $7 < t0 - 5 || $7 > now + 5' /root/sess.txt)" ] ||
	fail "the sessions' address, port, marks or start: $(cat /root/sess.txt) (started from $t_sess)"
[ "$(awk '$4 ~ /^pts\/[0-9]+$/' /root/sess.txt | grep -c .)" = 1 ] && [ "$(awk '$4 == "-"' /root/sess.txt | grep -c .)" = 2 ] ||
	fail "one session with a terminal, two without: $(cat /root/sess.txt)"
ids=$(awk '{print $1}' /root/sess.txt | tr '\n' ' ')
# Through the forward, the panel sees a connection from 127.0.0.1 made by
# sshd: the forwarding session is the request's tunnel.
for _ in $(seq 10); do
	ip netns exec cairn-probe curl -sk -m 20 -b "$jar" -H "X-Cairn-Session: $(skey)" -H 'X-Cairn-Request: 1' \
		"https://127.0.0.1:18443/api/v1/ssh/sessions" >/root/sess-via.json 2>/dev/null && break
	sleep 1
done
sess_list </root/sess-via.json >/root/sess-via.txt 2>/dev/null || fail "the list through the forward: $(cat /root/sess-via.json) $(cat /root/sess-fwd.log)"
[ "$(awk '$5 == "True"' /root/sess-via.txt | grep -c .)" = 1 ] && [ "$(awk '$5 == "True" {print $4}' /root/sess-via.txt)" = - ] ||
	fail "the forwarding session is not the request's tunnel: $(cat /root/sess-via.txt)"
fwd_id=$(awk '$5 == "True" {print $1}' /root/sess-via.txt)
tty_id=$(awk '$4 != "-" {print $1}' /root/sess.txt)
notty_id=$(awk '$4 == "-" && $1 != "'"$fwd_id"'" {print $1}' /root/sess.txt)
[ -n "$tty_id" ] && [ -n "$notty_id" ] && [ -n "$fwd_id" ] || fail "sessions $(cat /root/sess.txt), tunnel $fwd_id"
for which in "$tty_id $p_tty /root/sess-tty.log" "$notty_id $p_notty /root/sess-notty.log" "$fwd_id $p_fwd /root/sess-fwd.log"; do
	read -r id pid log <<<"$which"
	r=$(api -X DELETE "$base/api/v1/ssh/sessions/$id")
	printf '%s' "$r" | json 'd["session"]["user"], d["session"]["address"]' | grep_q '^sshsess 10\.99\.0\.2$' || fail "ending $id: $r"
	for _ in $(seq 20); do running "$pid" || break; sleep 1; done
	! running "$pid" || fail "the connection of $id is still open: $(cat "$log"); $(ps -ef | grep -E 'sshd|sshsess' | grep -v grep | tr '\n' ';')"
	for _ in $(seq 10); do api "$base/api/v1/ssh/sessions" | sess_list | grep_q "^$id " || break; sleep 1; done
	! api "$base/api/v1/ssh/sessions" | sess_list | grep_q "^$id " || fail "$id is still listed after it ended"
done
[ "$(api "$base/api/v1/audit?action=ssh.session_end&since=$t_sess&limit=10" |
	json '" ".join(sorted(e["params"]["session"] for e in d["entries"] if e["result"] == "ok" and e["username"] == "admin" and e["params"]["user"] == "sshsess"))')" = \
	"$(printf '%s\n' $ids | sort | tr '\n' ' ' | sed 's/ $//')" ] ||
	fail "the audit log of the ended sessions: $(api "$base/api/v1/audit?action=ssh.session_end&since=$t_sess&limit=10")"
code=$(api -o /root/sess-again.json -w '%{http_code}' -X DELETE "$base/api/v1/ssh/sessions/$tty_id")
[ "$code" = 404 ] && grep_q '"ssh.session_not_found"' /root/sess-again.json || fail "ending $tty_id again: $code $(cat /root/sess-again.json)"
pkill -f 'sshsess@10.99.0.1' || true
pkill -f '^sleep 611$' || true
netns_down
for _ in $(seq 30); do
	loginctl terminate-user sshsess 2>/dev/null || true
	userdel -r sshsess 2>/dev/null && break
	sleep 1
done
undo=""
! id sshsess >/dev/null 2>&1 || fail "sshsess is still there: $(ps -o pid,comm -u sshsess 2>&1 | tr '\n' ' ')"
step "SSH sessions: three of another host listed (address, port, a terminal on one, the forwarding one the tunnel of a request through it), each ended through the API with step-up, its connection closed and audited"

# Nobody is locked out (ACC-064): with root the only account that could
# log in (a password, no key), root login "no" or "keys only" is refused
# (ssh.no_login); with a key for root "keys only" goes through, and that
# key cannot be deleted then; with root's password locked, root login
# "yes" is refused. Meanwhile tester's key (host.sh logs in with it) is
# moved aside, this connection staying; it is put back at the end, or by
# the exit trap.
others=$(api "$base/api/v1/ssh" | json '" ".join(u["name"] for u in d["users"] if u["name"] not in ("root", "tester"))')
blocked=""
for u in $others; do
	h=$(getent shadow "$u" | cut -d: -f2)
	case "$h" in "" | '!'* | '*'*) ;; *) blocked="$blocked $u" ;; esac
	[ "$(api "$base/api/v1/ssh" | json "[x['keys'] for x in d['users'] if x['name'] == '$u'][0]")" = 0 ] || blocked="$blocked $u"
done
if [ -z "$blocked" ]; then
	root_hash=$(getent shadow root | cut -d: -f2)
	root_keys=no
	[ ! -e /root/.ssh/authorized_keys ] || root_keys=yes
	restore_logins() {
		[ ! -e "$tk.cairn-vm" ] || mv -f "$tk.cairn-vm" "$tk"
		usermod -p "$root_hash" root
		if [ -e /root/.ssh/authorized_keys.cairn-vm ]; then
			mv -f /root/.ssh/authorized_keys.cairn-vm /root/.ssh/authorized_keys
		elif [ "$root_keys" = no ]; then
			rm -f /root/.ssh/authorized_keys
		fi
	}
	undo=restore_logins
	mv "$tk" "$tk.cairn-vm"
	[ "$root_keys" = no ] || mv /root/.ssh/authorized_keys /root/.ssh/authorized_keys.cairn-vm
	echo 'root:Vm-Root-Pass-1' | chpasswd
	api -X PUT "$base/api/v1/terminal/settings" -d '{"rootTerminal":true}' | json 'd["rootTerminal"]' | grep_q True || fail "root access on"
	for v in no prohibit-password; do
		read -r st code <<<"$(try_job PUT /api/v1/ssh/settings "{\"passwordAuthentication\":true,\"permitRootLogin\":\"$v\"}")"
		[ "$st $code" = "failed ssh.no_login" ] || fail "root login '$v' while only root's password lets anyone in: $st $code"
	done
	rm -f /root/vmroot /root/vmroot.pub
	ssh-keygen -q -t ed25519 -N '' -C vm-root -f /root/vmroot
	rfp=$(api -X POST "$base/api/v1/ssh/keys" -d "{\"user\":\"root\",\"key\":\"$(cat /root/vmroot.pub)\"}" | json 'd["key"]["fingerprint"]') || fail "a key for root"
	run_job PUT /api/v1/ssh/settings '{"passwordAuthentication":true,"permitRootLogin":"prohibit-password"}' "root login keys only, with a key for root"
	r=$(api -X DELETE "$base/api/v1/ssh/keys?user=root&fingerprint=$(urlq "$rfp")")
	printf '%s' "$r" | grep_q '"ssh.no_login"' || fail "deleting the only way in: $r"
	grep_q -F "$(awk '{print $2}' /root/vmroot.pub)" /root/.ssh/authorized_keys || fail "root's key went although its deletion was refused"
	rm -f /root/.ssh/authorized_keys /root/vmroot /root/vmroot.pub
	passwd -l root >/dev/null
	read -r st code <<<"$(try_job PUT /api/v1/ssh/settings '{"passwordAuthentication":true,"permitRootLogin":"yes"}')"
	[ "$st $code" = "failed ssh.no_login" ] || fail "root login 'yes' with root's password locked and no key: $st $code"
	restore_logins
	undo=""
	api -X PUT "$base/api/v1/terminal/settings" -d '{"rootTerminal":false}' | json 'd["rootTerminal"]' | grep_q False || fail "root access off"
	head -1 "$tk" | grep -qF "$key" || fail "tester's key is not back"
	[ "$(stat -c '%U %a' "$tk")" = "tester 600" ] || fail "tester's authorized_keys owner/mode after putting it back"
	[ "$(api "$base/api/v1/ssh" | json 'd["permitRootLogin"], d["passwordAuthentication"]')" = "prohibit-password True" ] || fail "sshd's settings changed: $(api "$base/api/v1/ssh")"
	step "SSH: with only root's password left, root login 'no' and 'keys only' refused (ssh.no_login); 'keys only' with a key for root accepted and that key's deletion refused; root login 'yes' with root's password locked refused"
else
	step "SSH: anti-lockout skipped: other accounts could log in ($blocked)"
fi

# Host.
api -X PUT "$base/api/v1/host/hostname" -d '{"hostname":"cairn-vm"}' | grep_q '^{}' || fail "hostname"
[ "$(hostname)" = cairn-vm ] || fail "hostname is $(hostname)"
api -X PUT "$base/api/v1/host/timezone" -d '{"timezone":"Asia/Shanghai"}' | grep_q '^{}' || fail "timezone"
[ "$(timedatectl show -p Timezone --value)" = Asia/Shanghai ] || fail "timezone is $(timedatectl show -p Timezone --value)"
run_job PUT /api/v1/host/swap '{"sizeMb":256}' "swap"
grep_q '^/swapfile ' /proc/swaps || fail "swap not on"
[ "$(stat -c '%a' /swapfile)" = 600 ] || fail "swap file mode"
grep_q '^/swapfile none swap' /etc/fstab || fail "fstab"
api -X PUT "$base/api/v1/host/swappiness" -d '{"value":10}' | grep_q '^{}' || fail "swappiness"
[ "$(cat /proc/sys/vm/swappiness)" = 10 ] || fail "swappiness value"
run_job PUT /api/v1/host/swap '{"sizeMb":0}' "swap off"
! grep_q '^/swapfile ' /proc/swaps || fail "swap still on"
[ ! -e /swapfile ] && ! grep_q swapfile /etc/fstab || fail "swap file left"
step "host: host name, time zone, a 256 MiB swap file (0600, in fstab) and swappiness; swap removed"

# The package manager runs in a unit of its own (cairn-pkg.service), not in
# the helper's sandbox, which hides the kernel modules: there a kernel
# package cannot be installed and a rebuilt initramfs has no modules. An apt
# hook tells what apt-get itself sees (Debian, Ubuntu). While the package
# manager runs, what it runs in is written down (ACC-067): the unit's
# control group, PID 1's mount namespace and bounding set, no seccomp, the
# unit without a sandbox, and its time limit, 32 minutes for a refresh of
# the indexes (ACC-068). On Debian and Ubuntu an apt hook holds apt-get
# while $hold exists, so that it is seen for sure; on EL dnf is caught
# while it runs.
probe=/root/pkg-probe
hold=/run/cairn-vm-hold
pkgcg=/sys/fs/cgroup/system.slice/cairn-pkg.service
# shellcheck disable=SC2016 # expanded by the hook's shell
holdcmd='touch /run/cairn-vm-held; i=0; while [ -e /run/cairn-vm-hold ] && [ $i -lt 300 ]; do sleep 1; i=$((i+1)); done; rm -f /run/cairn-vm-held'
pkg_procs() { for p in $(cat "$pkgcg/cgroup.procs" 2>/dev/null); do cat "/proc/$p/comm" 2>/dev/null || true; done; }
# pkg_sample JOB: waits for the package manager in its unit (held by the
# hook on Debian and Ubuntu) and writes down where it runs.
pkg_sample() {
	local pid="" any="" p i main
	for i in $(seq 900); do
		if [ "$family" != debian ] || [ -e /run/cairn-vm-held ]; then
			for p in $(cat "$pkgcg/cgroup.procs" 2>/dev/null); do
				any=${any:-$p}
				case "$(cat "/proc/$p/comm" 2>/dev/null)" in apt-get | dnf*) pid=$p ;; esac
			done
		fi
		[ -n "$pid" ] && break
		if [ $((i % 10)) = 0 ]; then
			case "$(api "$base/api/v1/jobs/$1" | json 'd["job"]["state"]' 2>/dev/null)" in succeeded | failed | canceled | interrupted) break ;; esac
		fi
		sleep 0.2
	done
	pid=${pid:-$any}
	[ -n "$pid" ] || fail "the package manager was never seen in cairn-pkg.service (job $1: $(api "$base/api/v1/jobs/$1"))"
	main=$(systemctl show -p MainPID --value cairn-pkg.service)
	{
		printf 'comm=%s\n' "$(cat "/proc/$pid/comm")"
		printf 'cgroup=%s\n' "$(cat "/proc/$pid/cgroup")"
		printf 'mnt=%s\n' "$(readlink "/proc/$pid/ns/mnt")"
		printf 'capbnd=%s\n' "$(awk '/^CapBnd:/ {print $2}' "/proc/$pid/status")"
		printf 'seccomp=%s\n' "$(awk '/^Seccomp:/ {print $2}' "/proc/$pid/status")"
		systemctl show cairn-pkg.service -p RuntimeMaxUSec -p ProtectSystem -p ProtectKernelModules -p ProtectClock -p ProtectKernelLogs -p PrivateTmp
		[ "$family" != el ] || printf 'label=%s\n' "$(ps -o label= -p "$main")"
	} >/root/pkg-sample 2>&1 || true
}
pkg_check() { # time limit the unit must have
	local s=/root/pkg-sample
	grep_q '^cgroup=0::/system.slice/cairn-pkg.service$' "$s" &&
		[ "$(sed -n 's/^mnt=//p' "$s")" = "$(readlink /proc/1/ns/mnt)" ] &&
		[ "$(sed -n 's/^capbnd=//p' "$s")" = "$(awk '/^CapBnd:/ {print $2}' /proc/1/status)" ] &&
		grep_q '^seccomp=0$' "$s" &&
		grep_q "^RuntimeMaxUSec=$1\$" "$s" &&
		[ "$(grep -cE '^(ProtectSystem|ProtectKernelModules|ProtectClock|ProtectKernelLogs|PrivateTmp)=no$' "$s")" = 5 ] ||
		{ cat "$s" >&2; fail "the package manager's unit (want RuntimeMaxUSec=$1, no sandbox, PID 1's namespace and bounding set)"; }
	if [ "$family" = el ]; then
		grep_q '^label=.*:unconfined_service_t:' "$s" || { cat "$s" >&2; fail "run-pkg does not run as unconfined_service_t"; }
	fi
}
: >/root/pkg-mark
rm -f /run/cairn-vm-held
if [ "$family" = debian ]; then
	cat >/etc/apt/apt.conf.d/99cairn-vm-probe <<EOF
APT::Update::Pre-Invoke { "if touch /usr/lib/modules/.cairn-vm-probe; then echo visible; else echo hidden; fi >$probe 2>&1; rm -f /usr/lib/modules/.cairn-vm-probe"; "$holdcmd"; };
EOF
	undo="rm -f $hold /etc/apt/apt.conf.d/99cairn-vm-probe"
	touch "$hold"
fi
id=$(start_job POST /api/v1/host/updates/check) || exit 1
pkg_sample "$id"
rm -f "$hold"
state=$(wait_job "$id")
[ "$state" = succeeded ] || { cat /root/job.log; fail "updates check: job $state"; }
if [ "$family" = debian ]; then
	rm -f /etc/apt/apt.conf.d/99cairn-vm-probe
	undo=""
	[ "$(cat "$probe" 2>/dev/null)" = visible ] || fail "apt-get ran where /usr/lib/modules is hidden: $(cat "$probe" 2>&1)"
fi
pkg_check 32min
pkgdir=/var/lib/cairn-helper/pkg
[ -n "$(find "$pkgdir" -name '*.result.json' -newer /root/pkg-mark 2>/dev/null)" ] ||
	fail "the package manager did not run in a unit of its own"
[ "$(stat -c %a "$pkgdir")" = 700 ] && [ -z "$(find "$pkgdir" -type f ! -perm 0600)" ] || fail "$pkgdir: $(ls -la "$pkgdir")"
if [ "$family" = el ]; then
	d=$({ ausearch -m AVC,USER_AVC -ts boot 2>/dev/null; journalctl -b _TRANSPORT=audit --no-pager 2>/dev/null; } | grep -E 'avc: +denied' | grep -E 'comm="(cairn-helper|dnf|rpm)' || true)
	[ -z "$d" ] || fail "SELinux denied the package manager's unit: $d"
fi
api "$base/api/v1/host" | json 'd["updates"]["checkedAt"] > 0' | grep_q True || fail "no update list"
n=$(api "$base/api/v1/host" | json 'len(d["updates"]["packages"])')
seen=$(sed -n 's/^comm=//p' /root/pkg-sample)
step "updates: checked ($n pending); $seen ran in cairn-pkg.service (its control group, PID 1's mount namespace and bounding set, no seccomp, no sandbox, RuntimeMaxUSec=32min); $pkgdir 0700 with 0600 files"

# no_reboot WHAT: the panel refuses to restart the server while the package
# manager is at work (ACC-073). reboot.target is masked meanwhile, and a
# restart the panel accepted anyway is called off at once: the machine is
# never restarted here.
no_reboot() {
	local r prev=$undo
	systemctl mask --runtime --quiet reboot.target
	undo="${prev:+$prev; }systemctl stop cairn-reboot.timer 2>/dev/null; systemctl unmask --runtime --quiet reboot.target"
	r=$(api -X POST "$base/api/v1/host/reboot")
	if ! printf '%s' "$r" | grep_q '"host.reboot_busy"' || systemctl list-timers --all --no-legend | grep_q cairn-reboot; then
		systemctl stop cairn-reboot.timer cairn-reboot.service 2>/dev/null || true
		systemctl reset-failed cairn-reboot.timer cairn-reboot.service 2>/dev/null || true
		systemctl unmask --runtime --quiet reboot.target
		undo=$prev
		fail "a restart was accepted during $1: $r"
	fi
	systemctl unmask --runtime --quiet reboot.target
	undo=$prev
}

# The transaction outlives the helper (ACC-071; Debian and Ubuntu, where an
# apt hook holds it): restarted while apt-get runs, the helper leaves
# cairn-pkg.service alone, the operation that started it is recorded as
# interrupted (op.interrupted) and its job ends, the next one waits for the
# unit (its operation queued for the pkg lock, no "$ apt-get update" before
# the first has finished) and both transactions end with exit code 0. A
# canceled job stops the unit and everything in it. While the panel's own
# transaction runs, a restart of the server is refused (ACC-073).
# ops_with STATE [CODE]: a refresh operation of the helper in that state
# (with that error code, or queued for the pkg lock).
ops_with() {
	python3 -c '
import json, os, sys
d, state, code = sys.argv[1], sys.argv[2], sys.argv[3]
for f in os.listdir(d):
    if not f.endswith(".json"):
        continue
    try:
        o = json.load(open(os.path.join(d, f)))
    except ValueError:
        continue
    if o.get("kind") != "host.updates.check" or o.get("state") != state:
        continue
    if state == "queued" and "pkg" in (o.get("waitingFor") or []) or (o.get("error") or {}).get("code") == code:
        sys.exit(0)
sys.exit(1)' /var/lib/cairn-helper/ops "$1" "${2:-}"
}
if [ "$family" = debian ]; then
	cat >/etc/apt/apt.conf.d/99cairn-vm-hold <<EOF
APT::Update::Pre-Invoke { "$holdcmd"; };
EOF
	undo="rm -f $hold /etc/apt/apt.conf.d/99cairn-vm-hold"
	: >/root/pkg-mark
	touch "$hold"
	id1=$(start_job POST /api/v1/host/updates/check) || exit 1
	pkg_sample "$id1"
	no_reboot "a refresh of the package indexes"
	systemctl restart cairn-helper.service
	sleep 2
	[ "$(systemctl is-active cairn-pkg.service)" = active ] || fail "the helper restart ended cairn-pkg.service"
	pkg_procs | grep_q -x apt-get || fail "apt-get did not outlive the helper restart: $(pkg_procs | tr '\n' ' ')"
	for _ in $(seq 30); do ops_with interrupted op.interrupted && break; sleep 1; done
	ops_with interrupted op.interrupted || fail "the helper's operation was not recorded as interrupted: $(ls -l /var/lib/cairn-helper/ops)"
	s1=$(wait_job "$id1")
	e1=$(job_error "$id1")
	case "$s1" in failed | interrupted) ;; *) fail "the job of the interrupted helper ended $s1 ($e1)" ;; esac
	id2=$(start_job POST /api/v1/host/updates/check) || exit 1
	for _ in $(seq 30); do ops_with queued && break; sleep 1; done
	ops_with queued || fail "the next operation is not queued for the pkg lock"
	# Its job shows it (ACC-F4): queued, its log saying what it waits for.
	jstate() { api "$base/api/v1/jobs/$1" | json 'd["job"]["state"]'; }
	waitline="Waiting for another package manager transaction to finish (the transaction running in cairn-pkg.service)."
	for _ in $(seq 30); do [ "$(jstate "$id2")" = queued ] && break; sleep 1; done
	[ "$(jstate "$id2")" = queued ] || fail "the job of the waiting operation is $(jstate "$id2"), not queued: $(api "$base/api/v1/jobs/$id2")"
	sleep 3
	api "$base/api/v1/jobs/$id2/log?offset=0" | json 'd["log"]' >/root/job2.log 2>/dev/null || true
	grep_q -xF "$waitline" /root/job2.log || { cat /root/job2.log >&2; fail "the waiting job's log does not say what it waits for"; }
	! grep_q '^\$ apt-get update' /root/job2.log || { cat /root/job2.log >&2; fail "the next job ran apt-get while the first transaction runs"; }
	[ "$(jstate "$id2")" = queued ] || fail "the waiting job left the queue before the hold was lifted: $(jstate "$id2")"
	[ "$(systemctl is-active cairn-pkg.service)" = active ] || fail "cairn-pkg.service ended before the hold was lifted"
	# The hold lifted for the first transaction: put back once its hook is
	# over, it holds the second one, whose job is then seen running.
	rm -f "$hold"
	for _ in $(seq 50); do [ -e /run/cairn-vm-held ] || break; sleep 0.2; done
	touch "$hold"
	s2=""
	for _ in $(seq 600); do
		s2=$(jstate "$id2")
		[ "$s2" = running ] && [ -e /run/cairn-vm-held ] && break
		case "$s2" in succeeded | failed | canceled | interrupted) break ;; esac
		sleep 0.5
	done
	[ "$s2" = running ] || { rm -f "$hold"; cat /root/job.log >&2; fail "the next job was not seen running once the first transaction was over: $s2"; }
	api "$base/api/v1/jobs/$id2/log?offset=0" | json 'd["log"]' >/root/job2.log 2>/dev/null || true
	python3 -c '
import sys
log = open(sys.argv[2]).read()
w, a = log.find(sys.argv[1]), log.find("$ apt-get update")
sys.exit(0 if 0 <= w < a else 1)' "$waitline" /root/job2.log || { rm -f "$hold"; cat /root/job2.log >&2; fail "the running job's log: not the waiting line first, then apt-get"; }
	rm -f "$hold"
	s2=$(wait_job "$id2")
	[ "$s2" = succeeded ] || { cat /root/job.log; fail "the job after the helper restart: $s2"; }
	python3 -c '
import json, os, sys
d, mark = sys.argv[1], os.path.getmtime(sys.argv[2])
codes = [json.load(open(os.path.join(d, f))).get("exitCode") for f in os.listdir(d)
         if f.endswith(".result.json") and os.path.getmtime(os.path.join(d, f)) > mark]
print(codes)
sys.exit(0 if len(codes) >= 2 and all(c == 0 for c in codes) else 1)' "$pkgdir" /root/pkg-mark >/root/pkg-results.txt ||
		fail "the transactions' results: $(cat /root/pkg-results.txt)"
	rm -f /run/cairn-vm-held
	touch "$hold"
	id3=$(start_job POST /api/v1/host/updates/check) || exit 1
	pkg_sample "$id3"
	api -X POST "$base/api/v1/jobs/$id3/cancel" | grep_q '"job"' || fail "cancel"
	for _ in $(seq 60); do
		case "$(systemctl is-active cairn-pkg.service || true)" in active | activating | deactivating | reloading) sleep 0.5 ;; *) break ;; esac
	done
	case "$(systemctl is-active cairn-pkg.service || true)" in active | activating | deactivating | reloading) fail "cairn-pkg.service still runs after the cancel" ;; esac
	[ -z "$(pkg_procs)" ] || fail "processes left in cairn-pkg.service: $(pkg_procs | tr '\n' ' ')"
	s3=$(wait_job "$id3")
	[ "$s3" = canceled ] || fail "the canceled job ended $s3"
	rm -f "$hold" /run/cairn-vm-held /etc/apt/apt.conf.d/99cairn-vm-hold
	undo=""
	step "updates: apt-get in cairn-pkg.service outlived a helper restart (operation op.interrupted, job $s1${e1:+ $e1}), the next operation queued for it (its job queued, its log naming the transaction in cairn-pkg.service, then running and succeeded), both ended with exit code 0; a canceled job stopped the unit; restarting the server was refused meanwhile (host.reboot_busy)"
else
	step "updates: a helper restart and a cancel during a transaction need an apt hook to hold the package manager: skipped on $ID"
fi

# Automatic updates. Their tool is removed first, so that switching them on
# installs it: a transaction of the panel's own, with the time limit of
# transactions (a day and 2 minutes, ACC-068). On Debian and Ubuntu a dpkg
# hook holds it, and the server may not be restarted meanwhile (ACC-073).
# Where needrestart runs after dpkg (Ubuntu Server, ACC-072), the hook also
# leaves a process in the unit whose program file was replaced, which
# needrestart takes for one to restart; the package's needrestart file
# keeps it from restarting the unit, so the transaction finishes.
if [ "$family" = debian ]; then
	tool=unattended-upgrades
	if dpkg-query -W -f '${db:Status-Abbrev}' "$tool" 2>/dev/null | grep_q '^ii'; then
		apt-get -o DPkg::Lock::Timeout=600 remove -y "$tool" >/root/tool-remove.log 2>&1 || { tail -20 /root/tool-remove.log; fail "removing $tool"; }
	fi
else
	tool=dnf-automatic
	if rpm -q "$tool" >/dev/null 2>&1; then
		dnf remove -y "$tool" >/root/tool-remove.log 2>&1 || { tail -20 /root/tool-remove.log; fail "removing $tool"; }
	fi
fi
nr=no
if [ "$family" = debian ] && command -v needrestart >/dev/null && [ -e /usr/lib/needrestart/apt-pinvoke ]; then nr=yes; fi
rm -f /run/cairn-vm-held
if [ "$family" = debian ]; then
	stale=""
	# A program whose file is replaced while it runs, for needrestart to
	# see: the file itself, as /usr/bin/sleep may be a link (Ubuntu 26.04's
	# coreutils are one program behind links).
	realsleep=$(readlink -f /usr/bin/sleep)
	[ "$nr" = no ] || stale="/usr/bin/sleep 600 </dev/null >/dev/null 2>&1 & cp -p $realsleep $realsleep.cairn-vm && mv -f $realsleep.cairn-vm $realsleep; "
	cat >/etc/apt/apt.conf.d/99cairn-vm-hold <<EOF
DPkg::Pre-Invoke { "$stale$holdcmd"; };
EOF
	undo="rm -f $hold /etc/apt/apt.conf.d/99cairn-vm-hold"
	touch "$hold"
fi
t0=$(date +%s)
id=$(start_job PUT /api/v1/host/updates/auto '{"enabled":true}') || exit 1
pkg_sample "$id"
if [ "$nr" = yes ]; then
	# Batch mode only lists: the units it would restart, the excluded ones
	# among them. Not listed, the test below would prove nothing.
	needrestart -b -r l >/root/needrestart.out 2>&1 || true
	grep_q '^NEEDRESTART-SVC: cairn-pkg.service$' /root/needrestart.out || { cat /root/needrestart.out >&2; fail "needrestart does not see cairn-pkg.service as one to restart: the check proves nothing"; }
fi
[ "$family" != debian ] || no_reboot "a transaction of the panel's own"
rm -f "$hold"
state=$(wait_job "$id")
[ "$state" = succeeded ] || { cat /root/job.log; fail "auto updates: job $state"; }
rm -f /etc/apt/apt.conf.d/99cairn-vm-hold
undo=""
pkg_check "1d 2min"
api "$base/api/v1/host" | json 'd["autoUpdates"]["enabled"]' | grep_q True || fail "automatic updates not on"
if [ "$family" = debian ]; then dpkg-query -W -f '${db:Status-Abbrev}' "$tool" | grep_q '^ii' || fail "$tool not installed"; else rpm -q "$tool" >/dev/null || fail "$tool not installed"; fi
if [ "$family" = debian ]; then
	[ -f /etc/needrestart/conf.d/cairn.conf ] || fail "the package did not install /etc/needrestart/conf.d/cairn.conf"
fi
if [ "$nr" = yes ]; then
	! journalctl -u cairn-pkg.service --since "@$t0" --no-pager | grep_q 'Stopping' || fail "cairn-pkg.service was stopped or restarted: $(journalctl -u cairn-pkg.service --since "@$t0" --no-pager)"
	grep_q 'cairn-pkg.service' /root/job.log && deferred=" (deferred in the job log)" || deferred=""
	step "updates: needrestart saw cairn-pkg.service using a replaced program and left it running$deferred; the transaction finished"
elif [ "$family" = debian ]; then
	step "updates: needrestart is not installed here: its check skipped (/etc/needrestart/conf.d/cairn.conf is in place)"
fi
step "updates: automatic security updates on ($(api "$base/api/v1/host" | json 'd["autoUpdates"]["tool"]'), installed by the panel in cairn-pkg.service with RuntimeMaxUSec=1d 2min)"

# A package manager at work outside the panel keeps the server from being
# restarted too (ACC-073): a write lock on apt's frontend lock or rpm's
# lock, as they take it. With nothing holding the package manager the
# restart is accepted; reboot.target is masked and the timer stopped at
# once, so the machine is not restarted (a real restart from the panel is
# a manual check).
if [ "$family" = debian ]; then lockf=/var/lib/dpkg/lock-frontend; else lockf=""; for f in /var/lib/rpm/.rpm.lock /usr/lib/sysimage/rpm/.rpm.lock; do [ -e "$f" ] && lockf=$f; done; fi
if [ -n "$lockf" ]; then
	rm -f /run/cairn-vm-locked
	python3 - "$lockf" <<'EOF' &
import fcntl, os, sys, time
fd = os.open(sys.argv[1], os.O_RDWR)
fcntl.lockf(fd, fcntl.LOCK_EX)
open("/run/cairn-vm-locked", "w").close()
time.sleep(300)
EOF
	locker=$!
	undo="kill $locker 2>/dev/null"
	for _ in $(seq 60); do [ -e /run/cairn-vm-locked ] && break; sleep 0.5; done
	[ -e /run/cairn-vm-locked ] || fail "could not lock $lockf"
	no_reboot "a lock on $lockf held outside the panel"
	kill "$locker" 2>/dev/null || true
	wait "$locker" 2>/dev/null || true
	rm -f /run/cairn-vm-locked
	# (Asked again should the system's own apt or dnf timer have started
	# just then.)
	for _ in 1 2 3; do
		systemctl mask --runtime --quiet reboot.target
		undo="systemctl stop cairn-reboot.timer 2>/dev/null; systemctl unmask --runtime --quiet reboot.target"
		r=$(api -X POST "$base/api/v1/host/reboot")
		timer=$(systemctl list-timers --all --no-legend | grep -c cairn-reboot || true)
		systemctl stop cairn-reboot.timer cairn-reboot.service 2>/dev/null || true
		systemctl reset-failed cairn-reboot.timer cairn-reboot.service 2>/dev/null || true
		systemctl unmask --runtime --quiet reboot.target
		undo=""
		printf '%s' "$r" | grep_q '"host.reboot_busy"' || break
		sleep 20
	done
	printf '%s' "$r" | json 'd["at"] > 0' 2>/dev/null | grep_q True || fail "a restart with the package manager idle: $r"
	[ "$timer" = 1 ] || fail "the accepted restart set up no cairn-reboot timer"
	step "host: a restart refused while $lockf is locked outside the panel (host.reboot_busy); accepted once it was free (timer set, called off here)"
else
	step "host: no package manager lock file to hold on $ID: the restart checks skipped"
fi

# System sources: switch the main one to another eligible candidate, then
# restore the backup.
api "$base/api/v1/host/sources" >/root/sources.json
cand=$(python3 - <<'EOF'
import json
d = json.load(open("/root/sources.json"))
for s in d["slots"]:
    if s["role"] != "main":
        continue
    for c in s["candidates"]:
        if c["eligible"] and not c["inUse"] and (c["url"].startswith("https://") or s.get("suites")):
            print(c["id"]); raise SystemExit
EOF
) || true
if [ -n "$cand" ]; then
	if [ "$family" = debian ]; then srcfiles=$(ls /etc/apt/sources.list /etc/apt/sources.list.d/* 2>/dev/null); else srcfiles=$(ls /etc/yum.repos.d/*.repo); fi
	# shellcheck disable=SC2086 # a list of files
	before=$(cat $srcfiles | md5sum)
	run_job POST /api/v1/host/sources/switch "{\"role\":\"main\",\"candidate\":\"$cand\"}" "switch source to $cand"
	id=$(api "$base/api/v1/host/sources/backups" | json 'd["backups"][0]["id"]')
	to=$(api "$base/api/v1/host/sources/backups" | json 'd["backups"][0]["to"]')
	# shellcheck disable=SC2086
	[ "$(cat $srcfiles | md5sum)" != "$before" ] || fail "sources not switched"
	run_job POST /api/v1/host/sources/restore "{\"id\":\"$id\"}" "restore sources"
	# shellcheck disable=SC2086
	[ "$(cat $srcfiles | md5sum)" = "$before" ] || fail "sources not restored"
	step "system sources: main switched to $to (package indexes read from it), backup $id restored byte for byte"
else
	step "system sources: probed; no other eligible candidate from this network ($(python3 -c 'import json; print(len(json.load(open("/root/sources.json"))["slots"]))') slots)"
fi

# Terminals (ACC-084, ACC-085): the shell runs in a transient unit whose
# properties every systemd here accepts (at most 13 hours, a hang-up when
# stopped). Closed, a terminal ends with everything in it, a shell that
# ignores the hang-up and a program started with nohup included, and the
# helper logs it; opening and closing one 17 times (one more than the
# server allows at a time) works to the end.
[ -f /tmp/ws.py ] || fail "no /tmp/ws.py (host.sh copies it)"
useradd -m -s /bin/bash alice
# A WebSocket handshake from a browser cannot send the session key and
# brings a one-time ticket instead: ticket adds one to the address.
ticket() { printf '%s?ticket=%s' "$1" "$(api -X POST "$base/api/v1/auth/tickets" -d "{\"path\":\"$1\"}" | json 'd["ticket"]')"; }
term() { python3 -I /tmp/ws.py "${base/https:/wss:}$(ticket "/api/v1/terminal/sessions/$1/ws")" "$jar" "$2" "$3"; }
term_open() { # user -> session id
	local r
	r=$(api -X POST "$base/api/v1/terminal/sessions" -d "{\"user\":\"$1\",\"cols\":100,\"rows\":30}")
	printf '%s' "$r" | json 'd["id"]' 2>/dev/null || { printf 'FAIL: no terminal for %s: %s\n' "$1" "$r" >&2; return 1; }
}
term_units() { systemctl list-units --type=service --state=active --plain --no-legend 'cairn-term-*' | awk '{print $1}'; }
term_gone() {
	for _ in $(seq 40); do
		[ -z "$(term_units)" ] && return 0
		sleep 0.5
	done
	return 1
}
termdiag() {
	api "$base/api/v1/terminal/sessions" >&2 || true
	systemctl list-units --all --no-legend 'cairn-term-*' >&2 || true
	journalctl --no-pager -n 20 -u cairn-helper.service >&2 || true
}
sid=$(term_open alice) || fail "terminal for alice"
u=$(term_units)
[ "$(printf '%s\n' "$u" | grep -c .)" = 1 ] || fail "terminal units: $u"
[ "$(systemctl show "$u" -p RuntimeMaxUSec --value)" = 13h ] && [ "$(systemctl show "$u" -p SendSIGHUP --value)" = yes ] ||
	fail "$u: $(systemctl show "$u" -p RuntimeMaxUSec -p SendSIGHUP)"
term "$sid" "trap '' HUP; echo held-\$((3+4)); exec sleep infinity"'\n' held-7 >/root/term.out 2>&1 || { termdiag; fail "terminal: $(cat /root/term.out)"; }
t0=$(date +%s)
api -X DELETE "$base/api/v1/terminal/sessions/$sid" >/dev/null
term_gone || { termdiag; fail "the terminal whose shell ignores the hang-up is still running"; }
! pgrep -u alice -x sleep >/dev/null || fail "alice's sleep survived the closed terminal"
for _ in $(seq 20); do journalctl -u cairn-helper.service --since "@$t0" --no-pager | grep 'terminal ended' | grep_q -F "unit=${u%.service}" && break; sleep 0.5; done
journalctl -u cairn-helper.service --since "@$t0" --no-pager | grep 'terminal ended' | grep_q -F "unit=${u%.service}" || fail "the helper did not log the end of $u"
sid=$(term_open alice) || fail "terminal for alice (nohup)"
# shellcheck disable=SC2016 # expanded by the terminal's shell
term "$sid" 'nohup sleep 1000 >/dev/null 2>&1 & echo bg-$((2+2))\n' bg-4 >/root/term.out 2>&1 || { termdiag; fail "terminal: $(cat /root/term.out)"; }
api -X DELETE "$base/api/v1/terminal/sessions/$sid" >/dev/null
term_gone || { termdiag; fail "the terminal with a nohup program is still running"; }
! pgrep -u alice -f 'sleep 1000' >/dev/null || fail "the nohup program survived the closed terminal"
for n in $(seq 17); do
	sid=$(term_open alice) || { termdiag; fail "terminal $n of 17 did not open"; }
	term "$sid" "trap '' HUP; echo cycle-\$((7*$n)); exec sleep infinity"'\n' "cycle-$((7 * n))" >/root/term.out 2>&1 || { termdiag; fail "terminal $n: $(cat /root/term.out)"; }
	api -X DELETE "$base/api/v1/terminal/sessions/$sid" >/dev/null
done
term_gone || { termdiag; fail "terminal units left after 17 terminals"; }
step "terminals: cairn-term-* unit with RuntimeMaxUSec=13h and SendSIGHUP=yes; closed with a shell ignoring the hang-up, and with a nohup program, nothing left (helper: terminal ended); 17 opened and closed in a row"

# A site's owner is kept off the apps' ports (the range 20000-29999, the
# apps' ports outside it, the panel's), in a terminal and in a shell task
# (ACC-086); other ports, a development server's (8000) and one the system
# picks (port 0), stay open, and an ordinary user is kept off none. systemd
# enforces this only when built with its BPF framework (ACC-F8): elsewhere
# the bind to the app range is only reported. The helper takes a directory
# under /srv/www with its cw- owner for a site, which is what is set up here
# (a site of the panel's needs nginx, which this script does not install).
bindbpf=no
systemctl --version | grep -q -- '+BPF_FRAMEWORK' && bindbpf=yes
owner=cw-vmowner
mkdir -p /srv/www/vmowner
useradd --system --home-dir /srv/www/vmowner --shell /usr/sbin/nologin "$owner"
chown "$owner:" /srv/www/vmowner
undo="userdel $owner 2>/dev/null; rm -rf /srv/www/vmowner"
read -r -d '' bindcmd <<'EOF' || true
python3 -c 'import socket; socket.socket().bind(("127.0.0.1", 20500)); print("bound-app", True)' 2>&1 | tail -n 1; python3 -c 'import socket; socket.socket().bind(("127.0.0.1", 8000)); print("bound-8000", True)'; python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print("bound-any", s.getsockname()[1] > 0)'; echo done-$((40+2))
EOF
sid=$(term_open "$owner") || fail "terminal for the site's owner"
term "$sid" "$bindcmd"'\n' done-42 >/root/term-owner.out 2>&1 || { termdiag; fail "site owner's terminal: $(cat /root/term-owner.out)"; }
api -X DELETE "$base/api/v1/terminal/sessions/$sid" >/dev/null
grep_q 'bound-8000 True' /root/term-owner.out && grep_q 'bound-any True' /root/term-owner.out || fail "the site owner's terminal, other ports: $(cat /root/term-owner.out)"
if [ "$bindbpf" = yes ]; then
	grep_q PermissionError /root/term-owner.out && ! grep_q 'bound-app True' /root/term-owner.out || fail "the site owner's terminal, an app port: $(cat /root/term-owner.out)"
fi
sid=$(term_open alice) || fail "terminal for alice (bind)"
term "$sid" "$bindcmd"'\n' done-42 >/root/term-alice.out 2>&1 || { termdiag; fail "alice's terminal: $(cat /root/term-alice.out)"; }
api -X DELETE "$base/api/v1/terminal/sessions/$sid" >/dev/null
! grep_q PermissionError /root/term-alice.out && grep_q 'bound-app True' /root/term-alice.out && grep_q 'bound-any True' /root/term-alice.out || fail "alice's terminal: $(cat /root/term-alice.out)"
term_gone || { termdiag; fail "terminal units left"; }
# Scheduled tasks: created and run as jobs, their runs read back.
cron_task() { # body -> task id
	local r id name
	r=$(api -X POST "$base/api/v1/cron" -d "$1")
	id=$(printf '%s' "$r" | json 'd["job"]["id"]' 2>/dev/null) || { printf 'FAIL: task not created: %s\n' "$r" >&2; return 1; }
	[ "$(wait_job "$id")" = succeeded ] || { cat /root/job.log >&2; return 1; }
	name=$(printf '%s' "$1" | json 'd["name"]')
	api "$base/api/v1/cron" | json "[t['id'] for t in d['tasks'] if t['name'] == '$name'][0]"
}
cron_run() { # task id -> "result exitCode invocation" of the run
	local id r
	id=$(api -X POST "$base/api/v1/cron/$1/run" | json 'd["job"]["id"]') || return 1
	wait_job "$id" >/dev/null
	for _ in $(seq 120); do
		r=$(api "$base/api/v1/cron/$1/runs" | json '" ".join(map(str, (d["runs"][0]["result"], d["runs"][0].get("exitCode", 0), d["runs"][0].get("invocation", "")))) if d["runs"] else ""' 2>/dev/null) || r=""
		case "$r" in "" | running*) sleep 1 ;; *) echo "$r"; return 0 ;; esac
	done
	return 1
}
cron_delete() { [ "$(wait_job "$(start_job DELETE "/api/v1/cron/$1")")" = succeeded ] || fail "deleting task $1"; }
shell_task() { # name user script -> body
	python3 -c 'import json, sys; print(json.dumps({"name": sys.argv[1], "type": "shell", "schedule": "daily", "user": sys.argv[2], "script": sys.argv[3], "enabled": True}))' "$@"
}
url_task() { # name url -> body
	python3 -c 'import json, sys; print(json.dumps({"name": sys.argv[1], "type": "url", "schedule": "daily", "url": sys.argv[2], "enabled": True}))' "$@"
}
bindtask="exec python3 -c \"import socket; socket.socket().bind(('127.0.0.1', 20500))\""
t1=$(cron_task "$(shell_task 'vm owner bind' "$owner" "$bindtask")") || fail "the site owner's task"
read -r res1 _ inv1 <<<"$(cron_run "$t1")"
if [ "$bindbpf" = yes ]; then
	[ "$res1" = failed ] || fail "the site owner's task binding an app port: $res1"
	api "$base/api/v1/cron/$t1/runs/$inv1/log" | grep_q PermissionError || fail "the site owner's task log: $(api "$base/api/v1/cron/$t1/runs/$inv1/log")"
fi
okbind="exec python3 -c \"import socket; socket.socket().bind(('127.0.0.1', 8000))\""
t3=$(cron_task "$(shell_task 'vm owner bind 8000' "$owner" "$okbind")") || fail "the site owner's task (8000)"
read -r res3 _ _ <<<"$(cron_run "$t3")"
[ "$res3" = success ] || fail "the site owner's task binding port 8000: $res3"
t2=$(cron_task "$(shell_task 'vm alice bind' alice "$bindtask")") || fail "alice's task"
read -r res2 _ _ <<<"$(cron_run "$t2")"
[ "$res2" = success ] || fail "alice's task binding an app port: $res2"
cron_delete "$t1"
cron_delete "$t2"
cron_delete "$t3"
userdel "$owner" 2>/dev/null || true
rm -rf /srv/www/vmowner
rmdir /srv/www 2>/dev/null || true
undo=""
if [ "$bindbpf" = yes ]; then
	step "terminals and tasks: a site's owner may not bind an app port (20500: PermissionError) in a terminal or a shell task, while port 8000 and port 0 work; alice may bind them all"
else
	step "terminals and tasks: a site's owner binds port 8000 and port 0 in a terminal and a shell task; the app port 20500 is not refused here: systemd $(systemctl --version | awk 'NR == 1 {print $2}') is built without BPF_FRAMEWORK (ACC-F8; the nftables port guard covers the apps); alice may bind them all"
fi

# A URL task's journal and run log name the scheme and host only, never the
# path or the query, where a cron key is (ACC-088): one that answers 200
# and one that answers 404, from a server on this host, which did get the
# whole URL.
mkdir -p /root/cairn-vm-www
echo ok >/root/cairn-vm-www/cron.php
nohup python3 -m http.server 8096 --bind 127.0.0.1 --directory /root/cairn-vm-www >/root/www.log 2>&1 &
wwwpid=$!
undo="kill $wwwpid 2>/dev/null"
for _ in $(seq 30); do curl -fs -o /dev/null http://127.0.0.1:8096/cron.php && break; sleep 0.5; done
t1=$(cron_task "$(url_task 'vm url' 'http://127.0.0.1:8096/cron.php?key=abc')") || fail "the URL task"
read -r res1 _ inv1 <<<"$(cron_run "$t1")"
[ "$res1" = success ] || fail "the URL task's run: $res1"
api "$base/api/v1/cron/$t1/runs/$inv1/log" >/root/url-run.log
journalctl -u "cairn-cron-$t1.service" --no-pager >/root/url-journal.log 2>&1 || true
grep_q 'http://127.0.0.1:8096: 200 OK' /root/url-run.log && grep_q 'http://127.0.0.1:8096: 200 OK' /root/url-journal.log ||
	fail "the URL task's log: $(cat /root/url-run.log) / $(cat /root/url-journal.log)"
! grep -E 'key=abc|cron\.php' /root/url-run.log /root/url-journal.log >/dev/null || fail "the URL task's log has the path or the query"
grep_q 'GET /cron.php?key=abc' /root/www.log || fail "the task did not fetch its whole URL: $(cat /root/www.log)"
t2=$(cron_task "$(url_task 'vm url missing' 'http://127.0.0.1:8096/missing.php?key=def')") || fail "the failing URL task"
read -r res2 _ inv2 <<<"$(cron_run "$t2")"
[ "$res2" = failed ] || fail "the URL task answered 404: $res2"
api "$base/api/v1/cron/$t2/runs/$inv2/log" >/root/url-run.log
journalctl -u "cairn-cron-$t2.service" --no-pager >/root/url-journal.log 2>&1 || true
grep_q '404' /root/url-run.log || fail "the failing URL task's log: $(cat /root/url-run.log)"
! grep -E 'key=def|missing\.php' /root/url-run.log /root/url-journal.log >/dev/null || fail "the failing URL task's log has the path or the query"
cron_delete "$t1"
cron_delete "$t2"
kill "$wwwpid" 2>/dev/null || true
undo=""
userdel -r alice 2>/dev/null || userdel alice 2>/dev/null || true
step "scheduled tasks: a URL task's run log and journal say http://127.0.0.1:8096: 200 OK (and 404) without path or query"

# The outward security check-up (S4): ten findings; the firewall and SSH
# are read through the real helper (unknown would mean it failed there).
r=$(api "$base/api/v1/security/checkup" | json '" ".join(f["id"] + "=" + f["status"] for f in d["findings"])')
for id in panel_exposure admins_without_2fa entry_path panel_certificate tokens guard ssh proxy basic_auth step_up; do
	case " $r " in *" $id="*) ;; *) fail "the check-up lacks $id: $r" ;; esac
done
case " $r " in *" panel_exposure=unknown "* | *" ssh=unknown "*) fail "the check-up could not read the helper: $r" ;; esac
api "$base/api/v1/overview" | grep_q '"code":"security.checkup_' || fail "no check-up line on the overview"
step "security check-up: ten findings, the firewall and SSH read through the helper ($r), one line on the overview"

# Listeners for run.sh: 8081 is allowed, 8083 is not.
nohup python3 -m http.server 8081 >/dev/null 2>&1 &
nohup python3 -m http.server 8083 >/dev/null 2>&1 &
sleep 1
echo "== PASS: ${PRETTY_NAME} (VM, batch 9)"
