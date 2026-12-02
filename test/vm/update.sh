#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
#
# Runs as root inside the test VM (see run.sh): the online update on any
# supported family, with the real systemd and (on EL) SELinux enforcing.
# The test releases (test/lib/release-fixture.sh) are served at
# http://10.0.2.2:8080/releases. After install.sh put 0.1.0 in place:
#
#   - the update to 0.2.0: cairn-web stopped, the database copied, the new
#     version checked before the update counts as done;
#   - the uninstallable 0.3.0, rolled back;
#   - a run killed while it stops cairn-web: interrupted, cairn-web started
#     again by the unit's ExecStopPost;
#   - 0.4.0-beta.1, which installs but does not run: 0.2.0 installed again
#     with the database from before the update;
#   - a database a newer version migrated, refused;
#   - a scheduled task's output read by its unit and invocation;
#   - a removal without purge and a new installation: the units enabled
#     before are enabled again;
#   - no SELinux denial for any of it, and a last removal.
#
# inside.sh runs the same update checks on Debian as part of its full test.
#
#   SCRIPT=update.sh bash test/vm/run.sh rocky-9
set -euo pipefail
# grep_q is "grep -q" that reads all of its input: with pipefail, grep -q
# stopping at the first match can kill the writer with SIGPIPE and fail the
# whole pipeline at random.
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
	} | grep -E 'avc: +denied' | LC_ALL=C sort -u || true
}
# new_denials: denials since avcs was saved to /root/avc-before.txt, of the
# programs an update runs.
new_denials() {
	[ "$selinux" = yes ] || return 0
	avcs | LC_ALL=C comm -13 /root/avc-before.txt - |
		grep -E 'comm="(cairn-helper|cairn-web|cairn|systemctl|systemd-run|rpm|dnf|dnf-3|sh)"' || true
}
updates=/var/lib/cairn-helper/updates
fail() {
	printf 'FAIL: %s\n' "$*" >&2
	tail -20 /root/install.log >&2 2>/dev/null || true
	if [ -f /var/lib/cairn-helper/update-status.json ]; then
		echo "--- update-status.json:" >&2
		cat /var/lib/cairn-helper/update-status.json >&2
		echo >&2
	fi
	if [ "$selinux" = yes ]; then
		echo "--- AVC denials:" >&2
		avcs | tail -20 >&2
	fi
	# Every update requested, started and ended, and the units that ran.
	echo "--- the updates of this boot:" >&2
	journalctl -b --no-pager -o short-unix 2>/dev/null |
		grep -E 'update (requested|started|failed|interrupted)|cairn-update-[0-9]+\.service: (Main process exited|Failed|Deactivated|Triggering)|Started cairn-update|Cairn update to' |
		tail -40 >&2 || true
	[ ! -s /root/update-units.txt ] || { echo "--- update units before the kill:" >&2; cat /root/update-units.txt >&2; }
	journalctl -u cairn-web -u cairn-helper -u 'cairn-update-*' --no-pager -n 60 >&2 || true
	exit 1
}
# journal_has PATTERN: searched in a saved copy, because with pipefail
# "journalctl | grep -q" fails when grep stops early and journalctl gets
# SIGPIPE.
journal_has() {
	journalctl --no-pager >/root/journal.txt 2>/dev/null || true
	grep -q "$1" /root/journal.txt
}
export DEBIAN_FRONTEND=noninteractive
if [ "$family" = debian ]; then
	is_version() { [ "$(dpkg-query -W -f '${Version} ${db:Status-Abbrev}' cairn 2>/dev/null)" = "$1-1 ii " ]; }
	pkg_state() { dpkg-query -W cairn 2>&1 || true; dpkg --audit 2>&1 || true; }
	# Nothing half-installed.
	pkg_clean() { [ -z "$(dpkg --audit 2>&1)" ]; }
	pkg_file() { echo "cairn_$1-1_amd64.deb"; }
	pkg_remove() { apt-get remove -y cairn; }
	pkg_install() { apt-get install -y "$1"; }
	pkg_purge() { apt-get purge -y cairn; }
	hint='dpkg --audit'
else
	is_version() { [ "$(rpm -q --qf '%{VERSION}-%{RELEASE}\n' cairn 2>/dev/null)" = "$1-1" ]; }
	pkg_state() { rpm -q cairn 2>&1 || true; }
	# One version installed, not two.
	pkg_clean() { [ "$(rpm -q cairn 2>/dev/null | wc -l)" = 1 ]; }
	pkg_file() { echo "cairn-$1-1.x86_64.rpm"; }
	pkg_remove() { dnf remove -y cairn; }
	pkg_install() { dnf install -y "$1"; }
	pkg_purge() { dnf remove -y cairn; }
	hint='rpm -q cairn and dnf check'
fi
echo "== ${PRETTY_NAME} (VM, online update; systemd $(systemctl --version | awk 'NR==1 {print $2}'); SELinux enforcing: $selinux)"

if ! command -v curl >/dev/null; then
	[ "$family" = debian ] || fail "no curl"
	apt-get update -qq && apt-get install -y -qq curl >/dev/null
fi
curl -fsSL "$R/latest/download/install.sh" -o /root/install.sh
sh /root/install.sh --mirror "$R" --lang en --yes >/root/install.log 2>&1 || fail "install.sh"
is_version 0.1.0 || fail "0.1.0 not installed: $(pkg_state)"
avcs >/root/avc-before.txt
cat >>/etc/cairn/config.toml <<EOF

[cloud]
enabled = true
base_url = "$R/download/feed"
channel = "stable"
trusted_keys = ["$TRUSTED_KEY"]
EOF
systemctl restart cairn-web.service
pport=$(sed -n 's/^listen = "0.0.0.0:\([0-9]*\)"/\1/p' /etc/cairn/config.toml)
base="https://127.0.0.1:${pport}"
wait_web() {
	for _ in $(seq 120); do curl -sk -o /dev/null "$base/api/v1/meta" && return 0; sleep 1; done
	fail "web did not answer"
}
wait_web
jar=/root/jar elevated=/root/elevated-at
# A fresh install hides the panel behind a secret entry path: a request
# without the cookie that path sets gets a plain 404 (enough for wait_web,
# which only waits for an answer). enter visits the path once for a jar,
# and again once the jar was removed for a new sign-in; without an entry
# it does nothing. The updates keep the configuration, and the entry.
entry=$(sed -n "s/^entry = [\"']\([A-Za-z0-9_-]*\)[\"']\$/\1/p" /etc/cairn/config.toml)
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
login() {
	rm -f "$jar" "$elevated"
	req -X POST "$base/api/v1/auth/login" -d "{\"username\":\"admin\",\"password\":\"$pw\"}" | keep_key | grep_q '"username":"admin"' || fail "login"
	elevate
}
json() { python3 -c "import json,sys; d=json.load(sys.stdin); print($1)"; }
pw=vm-test-password-1
token=$(grep -o 'token=[A-Za-z0-9_-]*' /root/install.log | sed -n '1s/^token=//p')
api -X POST "$base/api/v1/setup" -d "{\"token\":\"$token\",\"username\":\"admin\",\"password\":\"$pw\",\"locale\":\"en\"}" | keep_key |
	grep_q '"username":"admin"' || fail "setup"
login
step "install.sh: 0.1.0 installed, updates from the test releases, first-run setup done"

# wait_update: cairn-web is stopped in the middle, so requests may fail.
wait_update() {
	for _ in $(seq 300); do
		s=$(api "$base/api/v1/updates" 2>/dev/null | sed -n 's/.*"job":{"state":"\([a-z]*\)".*/\1/p' || true)
		case "$s" in succeeded | failed | interrupted) echo "$s"; return ;; esac
		sleep 2
	done
	echo timeout
}
apply() { # apply VERSION: starts an update, fails unless it was accepted
	local code
	code=$(api -o /root/apply.json -w '%{http_code}' -X POST "$base/api/v1/updates/apply" -d "{\"version\":\"$1\"}")
	[ "$code" = 202 ] || fail "apply $1: $code $(cat /root/apply.json)"
}

# The update to 0.2.0 runs in a transient unit: it stops cairn-web, copies
# the database while nothing writes it, installs, and counts as done only
# once both services of 0.2.0 answer. The copy is root's alone and records
# the version it came from.
api -X POST "$base/api/v1/updates/check" | grep_q '"status":"available"' || fail "no update offered"
helper_pid=$(systemctl show -p MainPID --value cairn-helper.service)
# The panel's self-signed certificate stays as it is: a new one would make
# every browser warn again.
self_signed=$(sha256sum </var/lib/cairn/tls/cert.pem)
apply 0.2.0
[ "$(wait_update)" = succeeded ] || fail "update to 0.2.0"
is_version 0.2.0 || fail "0.2.0 not installed: $(pkg_state)"
# EL's systemd names a unit by its description alone in "Started": the
# unit's own journal lines are matched instead.
journalctl --no-pager -o cat -u 'cairn-update-[0-9]*.service' >/root/journal-update.txt 2>/dev/null || true
grep -q '^Started ' /root/journal-update.txt || fail "no transient update unit: $(tail -5 /root/journal-update.txt)"
wait_web
api "$base/api/v1/meta" | grep_q '"version":"0.2.0"' || fail "cairn-web was not restarted into 0.2.0"
[ "$(systemctl show -p MainPID --value cairn-helper.service)" != "$helper_pid" ] || fail "helper was not restarted"
grep -q 0.2.0 "$updates/current" || fail "rollback pointer"
api "$base/api/v1/updates" >/root/updates.json
json 'd["job"]["log"]' </root/updates.json >/root/update-log.txt
for want in "== stopping cairn-web.service" "== copying the panel database to $updates/database" "== version 0.2.0 answers"; do
	grep_q -F -- "$want" /root/update-log.txt || { cat /root/update-log.txt; fail "update log: no \"$want\""; }
done
[ "$(stat -c '%U %a' "$updates/database")" = "root 700" ] || fail "database copy directory: $(stat -c '%U %a' "$updates/database")"
[ -f "$updates/database/cairn.db" ] && [ -f "$updates/database/manifest.json" ] || fail "database copy: $(ls -l "$updates/database")"
for f in "$updates/database"/*; do
	[ "$(stat -c '%U %a' "$f")" = "root 600" ] || fail "database copy $f: $(stat -c '%U %a' "$f")"
done
[ "$(json 'd["version"]' <"$updates/database/manifest.json")" = 0.1.0 ] || fail "manifest: $(cat "$updates/database/manifest.json")"
[ "$(sha256sum </var/lib/cairn/tls/cert.pem)" = "$self_signed" ] || fail "the update made a new self-signed certificate"
step "online update to 0.2.0 in a transient unit, both services restarted into 0.2.0; its log: cairn-web stopped, the database copied, 0.2.0 answering; the copy root 700/600, its manifest from 0.1.0; the self-signed certificate kept"

login
apply 0.3.0
[ "$(wait_update)" = failed ] || fail "the uninstallable 0.3.0 did not fail"
api "$base/api/v1/updates" | grep_q 'the previous version was restored' || fail "rollback not reported: $(api "$base/api/v1/updates")"
is_version 0.2.0 && pkg_clean || fail "0.2.0 not restored: $(pkg_state)"
wait_web
systemctl is-active --quiet cairn-web.service || fail "cairn-web not running after the rollback"
step "update to 0.3.0 failed and 0.2.0 was restored; panel running"

# The pre-release 0.4.0-beta.1 (test/lib/release-fixture.sh) installs but
# does not run. The helper reads the channel from the configuration each
# time an update starts.
bad=0.4.0-beta.1
sed -i 's/^channel = "stable"$/channel = "beta"/' /etc/cairn/config.toml
grep_q '^channel = "beta"$' /etc/cairn/config.toml || fail "channel not switched to beta"

# A run killed half-way, here while it stops cairn-web: a request still
# sending its body keeps cairn-web stopping for the 15 seconds it waits
# for the requests in flight, so the kill lands before anything is
# installed. It is a part of an upload, which may take its time: a request
# with a JSON body has 30 seconds for it, less than checking and
# downloading the update can take before its run starts. The unit's
# ExecStopPost starts cairn-web again, and the job, still marked running,
# becomes interrupted once no update unit is left.
login
rm -f /root/held
loc=$(curl -sk -b "$jar" -D - -o /dev/null -X POST -H "X-Cairn-Session: $(skey)" -H 'Tus-Resumable: 1.0.0' \
	-H 'Upload-Length: 100' -H "Upload-Metadata: root $(printf sites | base64 -w0),filename $(printf held.bin | base64 -w0)" \
	"$base/api/v1/files/uploads" | tr -d '\r' | sed -n 's/^Location: //Ip')
[ -n "$loc" ] || fail "the upload to hold open was not created"
python3 -I -c '
import socket, ssl, sys, time
port, path, jar, key, flag = sys.argv[1:6]
cookies = []
for line in open(jar):
    line = line.strip()
    if line.startswith("#HttpOnly_"):
        line = line[len("#HttpOnly_"):]
    elif not line or line.startswith("#"):
        continue
    f = line.split("\t")
    if len(f) == 7:
        cookies.append(f[5] + "=" + f[6])
ctx = ssl.create_default_context()
ctx.check_hostname = False
ctx.verify_mode = ssl.CERT_NONE
s = ctx.wrap_socket(socket.create_connection(("127.0.0.1", int(port))))
s.sendall(("PATCH %s HTTP/1.1\r\nHost: 127.0.0.1\r\nCookie: %s\r\nX-Cairn-Session: %s\r\nTus-Resumable: 1.0.0\r\n"
           "Content-Type: application/offset+octet-stream\r\nUpload-Offset: 0\r\nContent-Length: 100\r\n\r\nx"
           % (path, "; ".join(cookies), key)).encode())
open(flag, "w").close()
time.sleep(300)
' "$pport" "$loc" "$jar" "$(skey)" /root/held >/root/held.log 2>&1 &
holder=$!
for _ in $(seq 50); do [ -e /root/held ] && break; sleep 0.2; done
[ -e /root/held ] || fail "the held request did not get through: $(cat /root/held.log)"
web_inv=$(systemctl show -p InvocationID --value cairn-web.service)
apply "$bad"
unit=""
for _ in $(seq 300); do
	# The running one: a failed run's unit may still be listed.
	unit=$(systemctl list-units --type=service --state=running --plain --no-legend 'cairn-update-*' | awk 'NR == 1 {print $1}')
	[ -n "$unit" ] && [ "$(systemctl is-active cairn-web.service)" = deactivating ] && break
	unit=""
	sleep 0.2
done
[ -n "$unit" ] || fail "cairn-web not seen stopping while an update unit ran: $(systemctl list-units --all --no-legend 'cairn-update-*'; systemctl is-active cairn-web.service)"
systemctl show "$unit" -p RuntimeMaxUSec -p ExecStopPost >/root/update-unit.txt
systemctl list-units --all --type=service --plain --no-legend 'cairn-update-*' >/root/update-units.txt
# The run dies (as in a crash, or killed for memory): systemd stops the
# rest of the unit and runs its ExecStopPost. (systemctl kill names the
# main process --kill-whom from systemd 252 on, --kill-who before.)
mainpid=$(systemctl show -p MainPID --value "$unit")
[ -n "$mainpid" ] && [ "$mainpid" != 0 ] || fail "no main process in $unit"
kill -KILL "$mainpid" || fail "killing $unit's main process $mainpid failed"
for _ in $(seq 20); do systemctl is-active --quiet "$unit" || break; sleep 0.5; done
! systemctl is-active --quiet "$unit" ||
	fail "the update unit $unit still runs after systemctl kill: $(systemctl status "$unit" --no-pager 2>&1 | head -15); the units: $(cat /root/update-units.txt)"
is_version 0.2.0 || fail "the kill came after $bad was installed: cairn-web was not kept stopping (the held upload: $(cat /root/held.log))"
kill "$holder" 2>/dev/null || true
wait "$holder" 2>/dev/null || true
grep_q -x 'RuntimeMaxUSec=1h 31min' /root/update-unit.txt && grep_q -F 'argv[]=/usr/bin/systemctl --no-block start cairn-web.service' /root/update-unit.txt ||
	fail "update unit properties: $(cat /root/update-unit.txt)"
step "update unit accepted by systemd $(systemctl --version | awk 'NR==1 {print $2}'): RuntimeMaxUSec=1h 31min, ExecStopPost starts cairn-web.service"
for _ in $(seq 60); do systemctl is-active --quiet cairn-web.service && break; sleep 1; done
systemctl is-active --quiet cairn-web.service || fail "cairn-web not started again after the update unit was killed: $(systemctl status cairn-web.service --no-pager 2>&1 | head -5)"
[ "$(systemctl show -p InvocationID --value cairn-web.service)" != "$web_inv" ] || fail "cairn-web was never stopped"
wait_web
[ "$(wait_update)" = interrupted ] || fail "killed update: $(api "$base/api/v1/updates")"
api "$base/api/v1/updates" >/root/updates.json
json 'd["job"]["error"]' </root/updates.json | grep_q -F "$hint" || fail "interrupted without the hint $hint: $(cat /root/updates.json)"
api "$base/api/v1/audit?action=update.finish&limit=20" >/root/audit.json
python3 -c '
import json, sys
e = json.load(open(sys.argv[1]))["entries"]
sys.exit(0 if any(x["result"] == "update.interrupted" and (x.get("params") or {}).get("version") == sys.argv[2] for x in e) else 1)' /root/audit.json "$bad" ||
	fail "interruption not audited: $(cat /root/audit.json)"
is_version 0.2.0 && pkg_clean || fail "the killed update changed the package: $(pkg_state)"
journal_has 'update interrupted: its run ended without finishing' || fail "the helper did not log the interruption"
api "$base/api/v1/meta" | grep_q '"version":"0.2.0"' || fail "panel version after the interruption: $(api "$base/api/v1/meta")"
step "update to $bad killed while it stopped cairn-web: cairn-web started again by ExecStopPost, the job interrupted (hint: $hint), update.finish audited as update.interrupted, 0.2.0 untouched"

# Tried again, the same version installs, but its cairn-web commits one
# migration and fails on the next. Once the health check gives up (two
# minutes), the run installs 0.2.0 again and puts back the database from
# before the update: 0.2.0 refuses the migrated one.
# One SQL statement on the panel's database. SQLite before 3.37 (EL 9 has
# 3.34) cannot parse its STRICT tables: writable_schema gets past that.
dbq() {
	runuser -u cairn -- python3 -I -c 'import sqlite3, sys
c = sqlite3.connect("/var/lib/cairn/cairn.db")
if sqlite3.sqlite_version_info < (3, 37):
    c.execute("pragma writable_schema=on")
r = c.execute(sys.argv[1]).fetchone()
c.commit()
if r is not None:
    print(r[0])' "$1"
}
sectype() { stat -c %C "$1" | cut -d: -f3; }
login
schema=$(dbq 'SELECT MAX(version) FROM schema_migrations')
# The copy is put back with the owner and mode the database had.
dbmode=$(stat -c '%U:%G %a' /var/lib/cairn/cairn.db)
dbtype=""
[ "$selinux" = yes ] && dbtype=$(sectype /var/lib/cairn/cairn.db)
t0=$(date +%s)
apply "$bad"
[ "$(wait_update)" = failed ] || fail "$bad did not fail: $(api "$base/api/v1/updates")"
api "$base/api/v1/updates" >/root/updates.json
json 'd["job"]["error"]' </root/updates.json >/root/update-error.txt
for want in "version $bad was installed but does not run" "the previous version was restored, with the database from before the update"; do
	grep_q -F -- "$want" /root/update-error.txt || fail "rollback of $bad: no \"$want\" in: $(cat /root/update-error.txt)"
done
json 'd["job"]["log"]' </root/updates.json >/root/update-log.txt
grep_q -F '== putting back the database from before the update' /root/update-log.txt || fail "update log: $(cat /root/update-log.txt)"
is_version 0.2.0 && pkg_clean || fail "0.2.0 not installed again: $(pkg_state)"
wait_web
api "$base/api/v1/meta" | grep_q '"version":"0.2.0"' || fail "panel version after the rollback: $(api "$base/api/v1/meta")"
journalctl -u cairn-web.service --since "@$t0" --no-pager >/root/web-journal.txt 2>&1 || true
grep_q -E 'migration [0-9]+_acc_fail\.sql' /root/web-journal.txt || fail "$bad did not stop at its failing migration: $(tail -20 /root/web-journal.txt)"
[ "$(dbq 'SELECT MAX(version) FROM schema_migrations')" = "$schema" ] || fail "schema after the rollback: $(dbq 'SELECT MAX(version) FROM schema_migrations'), was $schema"
[ "$(dbq "SELECT COUNT(*) FROM sqlite_master WHERE name = 'acc_probe'")" = 0 ] || fail "the table made by $bad is still there"
[ "$(stat -c '%U:%G %a' /var/lib/cairn/cairn.db)" = "$dbmode" ] || fail "cairn.db after the rollback: $(stat -c '%U:%G %a' /var/lib/cairn/cairn.db), was $dbmode"
for f in /var/lib/cairn/cairn.db*; do
	case "$(stat -c '%U:%G %a' "$f")" in "cairn:cairn 600" | "cairn:cairn 640") ;; *) fail "$f after the rollback: $(stat -c '%U:%G %a' "$f")" ;; esac
	[ -z "$dbtype" ] || [ "$(sectype "$f")" = "$dbtype" ] || fail "SELinux type of $f after the rollback: $(ls -Z "$f"), was $dbtype"
done
[ "$(json 'd["version"]' <"$updates/database/manifest.json")" = 0.2.0 ] || fail "manifest: $(cat "$updates/database/manifest.json")"
login
labels=""
[ -z "$dbtype" ] || labels=", SELinux type $dbtype kept"
step "$bad installed but did not run (stopped at its second migration): 0.2.0 back with the database from before the update (schema $schema, no acc_probe), cairn.db back as $dbmode (the rest cairn:cairn, no access for others)$labels, admin signs in"

# A database a newer version migrated: cairn-web and the cairn command
# refuse it and leave it as it is; without that row the panel runs again.
systemctl stop cairn-web.service
dbq 'INSERT INTO schema_migrations (version, applied_at) VALUES (9999, 0)'
t0=$(date +%s)
systemctl start cairn-web.service
newer='migrated by a newer version of Cairn (schema version 9999'
for _ in $(seq 30); do
	journalctl -u cairn-web.service --since "@$t0" --no-pager >/root/web-journal.txt 2>&1 || true
	grep_q -F "$newer" /root/web-journal.txt && break
	sleep 1
done
grep_q -F "$newer" /root/web-journal.txt || fail "cairn-web on a newer schema: $(tail -20 /root/web-journal.txt)"
! curl -sk -m 5 -o /dev/null "$base/api/v1/meta" || fail "cairn-web answers on a newer schema"
if cairn setup-link --hint --lang en >/root/cli.txt 2>&1; then fail "the cairn command ran on a newer schema: $(cat /root/cli.txt)"; fi
grep_q -F 'migrated by a newer version of Cairn' /root/cli.txt || fail "the cairn command on a newer schema: $(cat /root/cli.txt)"
systemctl stop cairn-web.service
[ "$(dbq 'SELECT MAX(version) FROM schema_migrations')" = 9999 ] || fail "the refused database was changed"
dbq 'DELETE FROM schema_migrations WHERE version = 9999'
systemctl reset-failed cairn-web.service 2>/dev/null || true
systemctl start cairn-web.service
wait_web
cairn setup-link --hint --lang en >/root/cli.txt 2>&1 || fail "the cairn command after the row was removed: $(cat /root/cli.txt)"
login
step "a database a newer version migrated (schema 9999): cairn-web stops with the reason in its journal and does not answer, the cairn command refuses it, it is left as it is; without that row the panel runs again"

if [ "$selinux" = yes ]; then
	d=$(new_denials)
	[ -z "$d" ] || fail "SELinux denials during the updates: $d"
	step "SELinux enforcing: no denial for cairn-helper, cairn-web, systemctl, rpm or dnf during the updates and rollbacks"
else
	step "SELinux not enforcing here: no denials to check"
fi

# Scheduled tasks, one on and one off. A run's output is read from the
# journal by the task's unit and the run's invocation together: journald
# gives the lines of the script's stdout the unit field, and an invocation
# of one task asked for under another task's id finds nothing.
id alice >/dev/null 2>&1 || useradd -m -s /bin/bash alice
cronjob() { api -X POST "$base/api/v1/cron" -d "$1" | python3 -c 'import json,sys; print(json.load(sys.stdin)["job"]["id"])'; }
waitjob() {
	for _ in $(seq 120); do
		s=$(api "$base/api/v1/jobs/$1" | python3 -c 'import json,sys; print(json.load(sys.stdin)["job"]["state"])')
		case "$s" in succeeded | failed) echo "$s"; return ;; esac
		sleep 1
	done
}
lastrun() { # lastrun TASK: waits for a finished run, prints "result exitCode invocation"
	for _ in $(seq 120); do
		r=$(api "$base/api/v1/cron/$1/runs" | python3 -c 'import json,sys; r=json.load(sys.stdin)["runs"]; print(" ".join(map(str,(r[0]["result"],r[0].get("exitCode",0),r[0].get("invocation",""))) ) if r else "")')
		case "$r" in "" | running*) sleep 1 ;; *) echo "$r"; return ;; esac
	done
}
taskid() { api "$base/api/v1/cron" | python3 -c "import json,sys; print([t['id'] for t in json.load(sys.stdin)['tasks'] if t['name']=='$1'][0])"; }
# shellcheck disable=SC2016 # $(id -un) is for the task's shell
[ "$(waitjob "$(cronjob '{"name":"on","type":"shell","schedule":"daily","user":"alice","script":"echo hello from $(id -un)","enabled":true}')")" = succeeded ] || fail "shell task"
on=$(taskid on)
[ "$(waitjob "$(cronjob '{"name":"off","type":"shell","schedule":"daily","user":"alice","script":"echo off","enabled":false}')")" = succeeded ] || fail "task turned off"
off=$(taskid off)
systemctl is-enabled --quiet "cairn-cron-$on.timer" || fail "the timer of the task turned on is not enabled"
! systemctl is-enabled --quiet "cairn-cron-$off.timer" || fail "the timer of the task turned off is enabled"
[ "$(waitjob "$(api -X POST "$base/api/v1/cron/$on/run" | python3 -c 'import json,sys; print(json.load(sys.stdin)["job"]["id"])')")" = succeeded ] || fail "run now"
# shellcheck disable=SC2046 # split into the result, exit code and invocation
set -- $(lastrun "$on")
[ "${1:-}" = success ] || fail "shell run: $*"
inv=$3
api "$base/api/v1/cron/$on/runs/$inv/log" | grep_q "hello from alice" || fail "run output: $(api "$base/api/v1/cron/$on/runs/$inv/log")"
journalctl --no-pager --output=cat "_SYSTEMD_UNIT=cairn-cron-$on.service" "_SYSTEMD_INVOCATION_ID=$inv" >/root/cron-run.txt 2>&1 || true
grep_q 'hello from alice' /root/cron-run.txt || fail "the run's lines lack the unit field: $(cat /root/cron-run.txt)"
code=$(api -o /root/cron-log.json -w '%{http_code}' "$base/api/v1/cron/$off/runs/$inv/log")
[ "$code" = 404 ] && grep_q '"code":"cron.not_found"' /root/cron-log.json || fail "another task's run read under task $off: $code $(cat /root/cron-log.json)"
step "scheduled task: alice's script ran, its output matched on _SYSTEMD_UNIT and _SYSTEMD_INVOCATION_ID; its invocation under the other task's id is 404 cron.not_found"

# Removed without purging, then installed again: the package's scripts
# turn off the services and every task timer (the helper they run goes
# away) and remember which were on; installing again turns on exactly
# those, not the task that was off.
units="cairn-helper.socket cairn-web.service cairn-firewall.service cairn-forward.service cairn-cron-$on.timer cairn-cron-$off.timer"
unit_states() { for u in $units; do printf '%s=%s\n' "$u" "$(systemctl is-enabled "$u" 2>/dev/null || true)"; done; }
unit_states >/root/units-before.txt
grep_q -x "cairn-cron-$on.timer=enabled" /root/units-before.txt && grep_q -x 'cairn-web.service=enabled' /root/units-before.txt || fail "units before the removal: $(cat /root/units-before.txt)"
pkg_remove >/root/remove.log 2>&1 || fail "remove: $(tail -20 /root/remove.log)"
grep_q 'configuration and data were kept' /root/remove.log || fail "remove did not say what it kept: $(cat /root/remove.log)"
[ -z "$(systemctl list-timers --no-legend 'cairn-cron-*')" ] || fail "task timers still active after the removal: $(systemctl list-timers --no-legend 'cairn-cron-*')"
! systemctl is-enabled --quiet "cairn-cron-$on.timer" 2>/dev/null || fail "the task's timer still enabled after the removal"
! systemctl is-active --quiet cairn-web.service && ! systemctl is-active --quiet cairn-helper.socket || fail "services still running after the removal"
[ -f /var/lib/cairn/cairn.db ] && [ -f /etc/cairn/config.toml ] && [ -s /var/lib/cairn-helper/enabled-before-remove ] || fail "remove did not keep the data and the list of enabled units"
f=$(pkg_file 0.2.0)
curl -fsSL -o "/root/$f" "$R/download/v0.2.0/$f" || fail "download $f"
pkg_install "/root/$f" >/root/reinstall.log 2>&1 || fail "installing again: $(tail -20 /root/reinstall.log)"
is_version 0.2.0 || fail "0.2.0 not installed again: $(pkg_state)"
unit_states >/root/units-after.txt
cmp -s /root/units-before.txt /root/units-after.txt || fail "units after installing again: $(diff /root/units-before.txt /root/units-after.txt)"
systemctl is-active --quiet "cairn-cron-$on.timer" || fail "the task's timer not started again"
[ ! -e /var/lib/cairn-helper/enabled-before-remove ] || fail "the list of enabled units was left behind"
wait_web
login
step "removed without purge: cairn-web, the helper socket and the task timers turned off, data kept; installed again: the units enabled before are enabled again (the task turned on, not the one turned off), panel answers"

denied="no SELinux denial since the installation"
if [ "$selinux" = yes ]; then
	d=$(new_denials)
	[ -z "$d" ] || fail "SELinux denials: $d"
else
	denied="SELinux not enforcing"
fi
pkg_purge >/root/purge.log 2>&1 || fail "last removal: $(tail -20 /root/purge.log)"
for u in cairn-web.service cairn-helper.service cairn-helper.socket; do
	[ "$(systemctl show -p LoadState --value "$u")" = not-found ] || fail "$u left behind"
done
! pgrep -f 'cairn-(web|helper)' >/dev/null || fail "processes left running"
step "removed: units and processes gone; $denied"
echo "== PASS: ${PRETTY_NAME} (VM, online update)"
