#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
#
# Runs as root inside the test VM (see run.sh), with systemd as PID 1. The
# test releases are served at http://10.0.2.2:8080/releases. Covers what the
# container tests cannot: the systemd units and their hardening, socket
# activation of the helper, a package job run by the helper, the online
# update in its own transient unit with the services restarted by the
# package, the rollback of a failed update, and a clean purge.
set -euo pipefail
# grep_q is "grep -q" that reads all of its input: with pipefail, grep -q
# stopping at the first match can kill the writer with SIGPIPE and fail the
# whole pipeline at random.
grep_q() { grep "$@" >/dev/null; }

R=http://10.0.2.2:8080/releases
. /etc/os-release
step() { printf '  - %s\n' "$*"; }
# journal_has PATTERN: searched in a saved copy, because with pipefail
# "journalctl | grep -q" fails when grep stops early and journalctl gets
# SIGPIPE.
journal_has() {
	journalctl --no-pager >/root/journal.txt 2>/dev/null || true
	grep -q "$1" /root/journal.txt
}
fail() {
	printf 'FAIL: %s\n' "$*" >&2
	tail -20 /root/install.log >&2 2>/dev/null || true
	journalctl -u cairn-web -u cairn-helper -u 'cairn-update-*' --no-pager -n 60 >&2 || true
	exit 1
}
echo "== ${PRETTY_NAME} (VM, systemd $(systemctl --version | awk 'NR==1 {print $2}'))"
export DEBIAN_FRONTEND=noninteractive

is_version() { [ "$(dpkg-query -W -f '${Version} ${db:Status-Abbrev}' cairn 2>/dev/null)" = "$1-1 ii " ]; }
updates=/var/lib/cairn-helper/updates

command -v curl >/dev/null || { apt-get update -qq && apt-get install -y -qq curl >/dev/null; }
curl -fsSL "$R/latest/download/install.sh" -o /root/install.sh
sh /root/install.sh --mirror "$R" --lang zh-CN --yes >/root/install.log 2>&1 || fail "install.sh"
is_version 0.1.0 || fail "0.1.0 not installed"
[ ! -e /etc/apt/sources.list.d/cairn.sources ] || fail "a package repository was added"
systemctl is-active --quiet cairn-web.service || fail "cairn-web is not running"
systemctl is-active --quiet cairn-helper.socket || fail "helper socket is not listening"
step "install.sh (real systemd): 0.1.0 installed, cairn-web running, helper socket listening"

[ "$(systemctl show -p User --value cairn-web.service)" = cairn ] || fail "cairn-web does not run as cairn"
[ "$(systemctl show -p NoNewPrivileges --value cairn-web.service)" = yes ] || fail "NoNewPrivileges not set"
[ "$(stat -c '%U:%G %a' /run/cairn/helper.sock)" = "root:cairn 660" ] || fail "helper socket ownership/mode"
web_exposure=$(systemd-analyze security cairn-web.service 2>/dev/null | tail -1 | sed 's/.*: //')
helper_exposure=$(systemd-analyze security cairn-helper.service 2>/dev/null | tail -1 | sed 's/.*: //')
step "hardening: cairn-web as cairn with NoNewPrivileges; exposure web ${web_exposure}, helper ${helper_exposure}"

cat >>/etc/cairn/config.toml <<EOF

[cloud]
enabled = true
base_url = "$R/download/feed"
channel = "stable"
trusted_keys = ["$TRUSTED_KEY"]
EOF
systemctl restart cairn-web.service
port=$(sed -n 's/^listen = "0.0.0.0:\([0-9]*\)"/\1/p' /etc/cairn/config.toml)
base="https://127.0.0.1:${port}"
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
api -X POST "$base/api/v1/setup" -d "{\"token\":\"$token\",\"username\":\"admin\",\"password\":\"$pw\",\"locale\":\"zh-CN\"}" | keep_key |
	grep -q '"username":"admin"' || fail "setup"
login() {
	rm -f "$jar" "$elevated"
	req -X POST "$base/api/v1/auth/login" -d "{\"username\":\"admin\",\"password\":\"$pw\"}" | keep_key | grep_q '"username":"admin"' || fail "login"
	elevate
}
login
systemctl is-active --quiet cairn-helper.service || fail "helper was not started through its socket"
api "$base/api/v1/ui/nav" | grep_q '"key":"software"' || fail "menu"
step "first-run setup through the API; helper started on demand by socket activation"

# A package job: the web process starts an operation in the root helper,
# which runs the real apt-get update; the job follows its log.
job=$(api -X POST "$base/api/v1/software/refresh" | sed -n 's/.*"job":{"id":"\([0-9a-f]*\)".*/\1/p')
[ -n "$job" ] || fail "refresh job not started"
state="" offset=0
: >/root/job.log
for _ in $(seq 120); do
	r=$(api "$base/api/v1/jobs/$job/log?offset=$offset&wait=10")
	printf '%s' "$r" | python3 -c 'import json,sys; print(json.load(sys.stdin)["log"], end="")' >>/root/job.log
	offset=$(printf '%s' "$r" | python3 -c 'import json,sys; print(json.load(sys.stdin)["offset"])')
	state=$(printf '%s' "$r" | python3 -c 'import json,sys; print(json.load(sys.stdin)["job"]["state"])')
	case "$state" in succeeded | failed | canceled | interrupted) break ;; esac
done
[ "$state" = succeeded ] || { cat /root/job.log; fail "refresh job ended $state"; }
grep -q '^\$ apt-get update' /root/job.log && grep -qE '^(Hit|Get):' /root/job.log || { cat /root/job.log; fail "job log"; }
journal_has 'operation finished.*kind=pkg.refresh.*state=succeeded' || fail "helper did not log the operation"
step "software refresh job: real apt-get update run by the helper, live log followed to the end"

# A PHP site with the real systemd: the panel installs nginx and PHP (which
# systemd starts), the site's pool and server block are checked and the
# services reloaded through systemctl.
follow() {
	local r id state offset=0
	r=$(api -X "$1" "$base$2" ${3:+-d "$3"})
	id=$(printf '%s' "$r" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("job",{}).get("id",""))')
	[ -n "$id" ] || fail "$1 $2 not started: $r"
	: >/root/job.log
	for _ in $(seq 300); do
		r=$(api "$base/api/v1/jobs/$id/log?offset=$offset&wait=20")
		printf '%s' "$r" | python3 -c 'import json,sys; print(json.load(sys.stdin)["log"], end="")' >>/root/job.log
		offset=$(printf '%s' "$r" | python3 -c 'import json,sys; print(json.load(sys.stdin)["offset"])')
		state=$(printf '%s' "$r" | python3 -c 'import json,sys; print(json.load(sys.stdin)["job"]["state"])')
		case "$state" in succeeded | failed | canceled | interrupted) break ;; esac
	done
	[ "$state" = succeeded ] || { tail -40 /root/job.log; fail "$1 $2 ended $state"; }
}
recommended() {
	api "$base/api/v1/software" | python3 -c '
import json, sys
d = json.load(sys.stdin)
print([o["line"] for s in d["software"] if s["id"] == sys.argv[1] for o in s["offers"] if o["recommended"]][0])' "$1"
}
php=$(recommended php)
follow POST /api/v1/software/install "{\"items\":[{\"software\":\"nginx\",\"line\":\"$(recommended nginx)\"},{\"software\":\"php\",\"line\":\"$php\"}]}"
systemctl is-active --quiet nginx.service && systemctl is-active --quiet "php$php-fpm.service" || fail "nginx or php-fpm not running"
follow POST /api/v1/sites "{\"type\":\"php\",\"domains\":[\"php.test\"],\"php\":\"$php\",\"writable\":[\"uploads\"]}"
grep_q "^\$ systemctl reload php$php-fpm" /root/job.log && grep_q '^\$ systemctl reload nginx' /root/job.log || { cat /root/job.log; fail "services not reloaded through systemd"; }
runuser -u cw-php-test -- tee /srv/www/php-test/app/index.php >/dev/null <<'PHP'
<?php echo 'user=' . posix_getpwuid(posix_geteuid())['name'];
PHP
out=$(curl -s -H 'Host: php.test' http://127.0.0.1/)
[ "$out" = "user=cw-php-test-run" ] || fail "PHP site served: $out"
follow DELETE "/api/v1/sites/php-test?deleteFiles=true"
[ "$(curl -s -o /dev/null -w '%{http_code}' -H 'Host: php.test' http://127.0.0.1/index.php)" != 200 ] || fail "deleted site still served"
step "PHP site with systemd: pool and server block checked, php$php-fpm and nginx reloaded by systemctl, PHP runs as cw-php-test-run; deleted"

# An app: Node.js from the panel, run by systemd as the site's runner in a
# locked-down unit, restarted when it dies, a four-layer proxy in front.
node=$(recommended nodejs)
follow POST /api/v1/software/install "{\"items\":[{\"software\":\"nodejs\",\"line\":\"$node\"}]}"
follow POST /api/v1/sites "{\"type\":\"app\",\"domains\":[\"app.test\"],\"writable\":[\"data\"],\"app\":{\"runtime\":\"nodejs\",\"line\":\"$node\",\"command\":\"node server.js\",\"port\":0,\"env\":[{\"name\":\"GREETING\",\"value\":\"hello \\\"world\\\" \$HOME 100%\"}]}}"
runuser -u cw-app-test -- tee /srv/www/app-test/app/server.js >/dev/null <<'JS'
const fs = require('fs');
require('http').createServer((req, res) => {
  const tryWrite = (p) => { try { fs.writeFileSync(p, 'x'); return 'written'; } catch (e) { return 'refused'; } };
  res.end(['user=' + require('os').userInfo().username, 'node=' + process.version,
    'code=' + tryWrite(__dirname + '/hacked.js'), 'data=' + tryWrite(__dirname + '/data/d.txt'),
    'greeting=' + process.env.GREETING].join('\n') + '\n');
}).listen(process.env.PORT, '127.0.0.1', () => console.log('listening on ' + process.env.PORT));
JS
follow POST /api/v1/sites/app-test/restart
for _ in $(seq 30); do curl -s -o /dev/null -H 'Host: app.test' http://127.0.0.1/ && break; sleep 1; done
out=$(curl -s -H 'Host: app.test' http://127.0.0.1/)
for want in "user=cw-app-test-run" "node=v$node." "code=refused" "data=written" 'greeting=hello "world" $HOME 100%'; do
	printf '%s\n' "$out" | grep_q -F -- "$want" || fail "app: want $want, got: $out"
done
[ "$(systemctl show -p ProtectSystem --value cairn-app-app-test.service)" = strict ] || fail "unit not locked down"
[ "$(stat -c %a /etc/cairn/apps/app-test.env)" = 600 ] || fail "env file readable by others"
pid=$(systemctl show -p MainPID --value cairn-app-app-test.service)
kill -9 "$pid"
for _ in $(seq 30); do
	new=$(systemctl show -p MainPID --value cairn-app-app-test.service)
	[ "$new" != 0 ] && [ "$new" != "$pid" ] && break
	sleep 1
done
[ "$new" != 0 ] && [ "$new" != "$pid" ] || fail "systemd did not restart the app"
api "$base/api/v1/sites/app-test/app" | python3 -c 'import json,sys; d=json.load(sys.stdin); sys.exit(0 if d["activeState"]=="active" and d["restarts"]>=1 else 1)' || fail "app status: $(api "$base/api/v1/sites/app-test/app")"
api "$base/api/v1/sites/app-test/app/log" | grep_q 'listening on' || fail "app log: $(api "$base/api/v1/sites/app-test/app/log")"
port=$(api "$base/api/v1/sites/app-test" | python3 -c 'import json,sys; print(json.load(sys.stdin)["app"]["port"])')
# The port guard: connections to the app's port reach the app only. With the
# app stopped, another listener there (here as the site's owner, in a unit
# without SocketBindDeny) is refused, and nginx answers 502 at once.
[ "$(systemctl show -p Slice --value cairn-app-app-test.service)" = 'cairn-app-app\x2dtest.slice' ] || fail "app slice: $(systemctl show -p Slice -p ControlGroup cairn-app-app-test.service)"
nft list table inet cairn_appguard | grep_q "dport $port jump app_app_test" || fail "port guard: $(nft list table inet cairn_appguard 2>&1)"
api "$base/api/v1/sites/app-test/app" | python3 -c 'import json,sys; sys.exit(0 if json.load(sys.stdin)["portGuard"]["firewall"] else 1)' || fail "port guard status: $(api "$base/api/v1/sites/app-test/app")"
systemctl stop cairn-app-app-test.service
echo squatted >/srv/www/app-test/tmp/index.html
chmod 644 /srv/www/app-test/tmp/index.html
systemd-run --quiet --unit cairn-test-squat --uid cw-app-test --working-directory /srv/www/app-test/tmp python3 -m http.server "$port" --bind 127.0.0.1
for _ in $(seq 20); do ss -ltnH "sport = :$port" | grep_q LISTEN && break; sleep 1; done
ss -ltnH "sport = :$port" | grep_q LISTEN || fail "the other listener did not start"
code=$(curl -s -o /dev/null -w '%{http_code}' -H 'Host: app.test' http://127.0.0.1/)
[ "$code" = 502 ] || fail "nginx with another listener on the app's port: $code"
! curl -s "http://127.0.0.1:$port/" | grep_q squatted || fail "the other listener on the app's port was reached"
systemctl stop cairn-test-squat.service
rm -f /srv/www/app-test/tmp/index.html
systemctl start cairn-app-app-test.service
for _ in $(seq 30); do curl -s -H 'Host: app.test' http://127.0.0.1/ | grep_q user=cw-app-test-run && break; sleep 1; done
curl -s -H 'Host: app.test' http://127.0.0.1/ | grep_q user=cw-app-test-run || fail "the app after the port guard check"
follow POST /api/v1/streams "{\"protocol\":\"tcp\",\"port\":9002,\"upstreams\":[\"127.0.0.1:$port\"]}"
for _ in $(seq 10); do curl -s -o /dev/null http://127.0.0.1:9002/ && break; sleep 1; done
curl -s http://127.0.0.1:9002/ | grep_q "user=cw-app-test-run" || fail "stream to the app"

# The port guard keeps the panel's port to cairn-web: with cairn-web
# stopped, a listener of the site's owner there (in a unit without
# SocketBindDeny) gets no connection, the client a reset; cairn-web takes
# its port back. cairn-web is started again before any failure is reported.
panel_port=$(sed -n 's/^listen = "0.0.0.0:\([0-9]*\)"/\1/p' /etc/cairn/config.toml)
[ "$(systemctl show -p Slice --value cairn-web.service)" = cairn-panel.slice ] || fail "cairn-web slice: $(systemctl show -p Slice -p ControlGroup cairn-web.service)"
case "$(systemctl show -p ControlGroup --value cairn-web.service)" in
/cairn.slice/cairn-panel.slice/*) ;;
*) fail "cairn-web control group: $(systemctl show -p ControlGroup --value cairn-web.service)" ;;
esac
for _ in $(seq 30); do nft list chain inet cairn_appguard input 2>/dev/null | grep_q "dport $panel_port jump panel" && break; sleep 1; done
nft list chain inet cairn_appguard input | grep_q "dport $panel_port jump panel" || fail "panel port guard: $(nft list table inet cairn_appguard 2>&1)"
api "$base/api/v1/overview" | grep_q '"code":"panel.guard_on"' || fail "panel port guard status: $(api "$base/api/v1/overview")"
panel_back() {
	systemctl stop cairn-test-panel-squat.service >/dev/null 2>&1 || true
	systemctl start cairn-web.service
	wait_web
}
squat_fail() {
	panel_back
	fail "$@"
}
cat >/tmp/cairn-panel-squat.py <<'PY'
import socket, sys
s = socket.socket()
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("0.0.0.0", int(sys.argv[1])))
s.listen(8)
while True:
    c, _ = s.accept()
    with open(sys.argv[2], "a") as f:
        f.write("accepted\n")
    c.close()
PY
chmod 644 /tmp/cairn-panel-squat.py
rm -f /tmp/cairn-panel-squat.log
systemctl stop cairn-web.service
systemd-run --quiet --unit cairn-test-panel-squat --uid cw-app-test python3 /tmp/cairn-panel-squat.py "$panel_port" /tmp/cairn-panel-squat.log
for _ in $(seq 20); do ss -ltnH "sport = :$panel_port" | grep_q LISTEN && break; sleep 1; done
ss -ltnH "sport = :$panel_port" | grep_q LISTEN || squat_fail "the other listener did not start on the panel's port"
# Reset at the first packet: curl cannot connect (7), it does not get as
# far as a TLS error from the other listener.
rc=0
curl -sk --max-time 5 -o /dev/null "https://127.0.0.1:$panel_port/" || rc=$?
[ "$rc" = 7 ] || squat_fail "connecting to the panel's port held by another listener: curl exit $rc, want 7"
sleep 1
[ ! -s /tmp/cairn-panel-squat.log ] || squat_fail "the other listener on the panel's port took a connection"
panel_back
api "$base/api/v1/sites/app-test" | grep_q '"code":"app-test"' || fail "the panel after the port guard check"
rm -f /tmp/cairn-panel-squat.py /tmp/cairn-panel-squat.log
step "panel port guard: cairn-web in cairn-panel.slice; with it stopped, another listener on its port got no connection; panel back"
follow DELETE /api/v1/streams/tcp-9002
follow DELETE "/api/v1/sites/app-test?deleteFiles=true"
[ "$(systemctl show -p LoadState --value cairn-app-app-test.service)" = not-found ] || fail "app unit left"
# With the last app its rules go; the panel's port stays guarded.
! nft list table inet cairn_appguard 2>/dev/null | grep_q 'jump app_' || fail "app rules left after the last app: $(nft list table inet cairn_appguard 2>&1)"
nft list table inet cairn_appguard | grep_q 'jump panel' || fail "the panel's rule went with the last app: $(nft list table inet cairn_appguard 2>&1)"
step "app with systemd: Node.js $node as cw-app-test-run, code read-only, data/ writable, variables quoted, restarted after kill -9, log read; its port refused to another listener while it is stopped (nginx 502); stream tcp 9002 in front; deleted"

# Databases with systemd: the packages start their services; remote access
# changes the listening address and restarts them through systemctl.
login
pg=$(recommended postgresql)
follow POST /api/v1/software/install "{\"items\":[{\"software\":\"mariadb\",\"line\":\"$(recommended mariadb)\"},{\"software\":\"postgresql\",\"line\":\"$pg\"},{\"software\":\"redis\",\"line\":\"$(recommended redis)\"}]}"
systemctl is-active --quiet mariadb.service && systemctl is-active --quiet redis-server.service || fail "database services not running"
dbjson() { api "$base/api/v1/databases" | python3 -c "import json,sys; d=json.load(sys.stdin); e={x['id']:x for x in d['engines']}; print($1)"; }
[ "$(dbjson "e['mysql']['running'], e['postgresql-$pg']['running'], e['redis']['running']")" = "True True True" ] || fail "engines: $(api "$base/api/v1/databases")"
follow POST /api/v1/databases/mysql/dbs '{"name":"vmdb"}'
follow POST /api/v1/databases/mysql/users '{"name":"far","password":"far-password-1","hosts":["%"],"grants":[{"database":"vmdb","level":"all"}]}'
addr=$(hostname -I | awk '{print $1}')
follow PUT /api/v1/databases/mysql/remote '{"enabled":true}'
ss -ltn | grep_q '0.0.0.0:3306' || fail "MariaDB not listening on every address"
mariadb -ufar -pfar-password-1 -h "$addr" vmdb -e "SELECT 1" >/dev/null || fail "remote login to MariaDB"
# The installer switched the firewall on; remote access opens the port.
nft list table inet cairn | grep_q 'tcp dport 3306 accept' || fail "remote access did not open 3306 in the firewall"
follow PUT /api/v1/databases/mysql/remote '{"enabled":false}'
! nft list table inet cairn | grep_q 3306 || fail "3306 still open after remote access was switched off"
ss -ltn | grep_q '127.0.0.1:3306' || fail "MariaDB not back on 127.0.0.1"
follow POST /api/v1/databases/mysql/service '{"action":"restart"}'
systemctl is-active --quiet mariadb.service || fail "MariaDB not running after restart"
follow PUT "/api/v1/databases/postgresql-$pg/remote" '{"enabled":true}'
ss -ltn | grep_q '0.0.0.0:5432' || fail "PostgreSQL not listening on every address"
systemctl is-active --quiet "postgresql@$pg-main.service" || fail "PostgreSQL cluster unit"
follow PUT "/api/v1/databases/postgresql-$pg/remote" '{"enabled":false}'
follow PUT /api/v1/databases/redis/config '{"generatePassword":true}'
follow PUT /api/v1/databases/redis/remote '{"enabled":true}'
ss -ltn | grep_q '0.0.0.0:6379' || fail "Redis not listening on every address"
follow PUT /api/v1/databases/redis/remote '{"enabled":false}'
follow DELETE "/api/v1/databases/mysql/dbs/vmdb?dropOwner=true"
step "databases with systemd: MariaDB remote on and off (restarted by systemctl, remote login works, 3306 opened and closed in the firewall), service restart; PostgreSQL $pg remote through its cluster unit; Redis password and remote access"

# Terminals with systemd: the shell runs in a transient unit of its own,
# sees the system's /tmp (not the helper's private one) and outlives a
# restart of the helper.
login
useradd -m -s /bin/bash alice
touch /tmp/vm-terminal-marker
sid=$(api -X POST "$base/api/v1/terminal/sessions" -d '{"user":"alice","cols":100,"rows":30}' | python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])')
# A WebSocket handshake from a browser cannot send the session key and
# brings a one-time ticket instead: ticket adds one to the address.
ticket() { printf '%s?ticket=%s' "$1" "$(api -X POST "$base/api/v1/auth/tickets" -d "{\"path\":\"$1\"}" | python3 -c 'import json,sys; print(json.load(sys.stdin)["ticket"])')"; }
term() { python3 -I /tmp/ws.py "${base/https:/wss:}$(ticket "/api/v1/terminal/sessions/$sid/ws")" "$jar" "$1" "$2"; }
termdiag() {
	echo "--- session $sid"
	api "$base/api/v1/terminal/sessions"
	echo "--- units"
	systemctl list-units --all --no-legend 'cairn-term-*' || true
	journalctl --no-pager -n 30 -u 'cairn-term-*' || true
	echo "--- helper"
	journalctl --no-pager -n 20 -u cairn-helper.service | grep -v ' audit ' || true
}
term 'id -un; cat /proc/self/cgroup; test -e /tmp/vm-terminal-marker && echo marker-$((1+1))\n' 'marker-2' >/root/term.out 2>&1 || { termdiag; fail "terminal: $(cat /root/term.out)"; }
grep_q alice /root/term.out && grep_q 'cairn-term-' /root/term.out || fail "terminal unit: $(cat /root/term.out)"
systemctl list-units --type=service --state=active --no-legend 'cairn-term-*' | grep_q cairn-term- || fail "no terminal unit"
systemctl restart cairn-helper.service
term 'echo still-$((20+22))\n' 'still-42' >/dev/null || fail "terminal after a helper restart"
api -X DELETE "$base/api/v1/terminal/sessions/$sid" >/dev/null
for _ in $(seq 20); do systemctl list-units --type=service --state=active --no-legend 'cairn-term-*' | grep_q cairn-term- || break; sleep 0.5; done
systemctl list-units --type=service --state=active --no-legend 'cairn-term-*' | grep_q cairn-term- && fail "terminal unit left after closing"
step "terminal with systemd: alice's shell in a cairn-term-* unit, the system's /tmp, survives a helper restart, gone when closed"

# Scheduled tasks with systemd: a service and a timer each; the services
# record their runs, whose output the journal keeps.
login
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
[ "$(waitjob "$(cronjob '{"name":"hello","type":"shell","schedule":"daily","user":"alice","script":"echo hello from $(id -un)","enabled":true}')")" = succeeded ] || fail "shell task"
t=$(taskid hello)
systemctl is-enabled --quiet "cairn-cron-$t.timer" || fail "timer not enabled"
[ "$(waitjob "$(api -X POST "$base/api/v1/cron/$t/run" | python3 -c 'import json,sys; print(json.load(sys.stdin)["job"]["id"])')")" = succeeded ] || fail "run now"
set -- $(lastrun "$t")
[ "$1" = success ] || fail "shell run: $*"
api "$base/api/v1/cron/$t/runs/$3/log" | grep_q "hello from alice" || fail "run output"
hinv=$3
[ "$(waitjob "$(cronjob '{"name":"broken","type":"shell","schedule":"daily","user":"alice","script":"echo oops; exit 3","enabled":true}')")" = succeeded ] || fail "failing task"
b=$(taskid broken)
api -X POST "$base/api/v1/cron/$b/run" >/dev/null
set -- $(lastrun "$b")
[ "$1 $2" = "failed 3" ] || fail "failing run: $*"
[ "$(waitjob "$(cronjob '{"name":"root","type":"shell","schedule":"daily","user":"root","script":"id","enabled":true}')")" = failed ] || fail "root task while root access is off"
mkdir -p /srv/www/vmbackup && echo payload >/srv/www/vmbackup/file.txt
plan=$(api -X POST "$base/api/v1/backups/plans" -d '{"name":"vm","targets":[{"kind":"directory","root":"sites","path":"vmbackup"}],"retention":{"last":3}}' |
	python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])')
[ "$(waitjob "$(cronjob "{\"name\":\"vm backup\",\"type\":\"backup\",\"schedule\":\"daily\",\"plan\":\"$plan\",\"enabled\":true}")")" = succeeded ] || fail "backup task"
k=$(taskid "vm backup")
api -X POST "$base/api/v1/cron/$k/run" >/dev/null
set -- $(lastrun "$k")
[ "$1" = success ] || fail "backup run: $*"
api "$base/api/v1/backups/plans/$plan/files" | grep_q '"local":true' || fail "no backup from the task"
api "$base/api/v1/logs/journal?unit=cairn-web.service&limit=5" | grep_q '"entries":\[{' || fail "journal browser"
step "scheduled tasks with systemd: alice's script ran (output in the journal), a failing one recorded exit 3, a root task refused while root access is off; a backup task ran its plan; the journal browser reads cairn-web's journal"

# A run's output is read from the journal by the task's unit and the run's
# invocation together: journald gives the lines of the script's stdout the
# unit field, and an invocation of one task asked for under another task's
# id finds nothing.
journalctl --no-pager --output=cat "_SYSTEMD_UNIT=cairn-cron-$t.service" "_SYSTEMD_INVOCATION_ID=$hinv" >/root/cron-run.txt 2>&1 || true
grep_q 'hello from alice' /root/cron-run.txt || fail "the run's lines lack the unit field: $(cat /root/cron-run.txt)"
code=$(api -o /root/cron-log.json -w '%{http_code}' "$base/api/v1/cron/$b/runs/$hinv/log")
[ "$code" = 404 ] && grep_q '"code":"cron.not_found"' /root/cron-log.json || fail "another task's run read under task $b: $code $(cat /root/cron-log.json)"
step "a run's output is matched on _SYSTEMD_UNIT and _SYSTEMD_INVOCATION_ID; hello's invocation under the broken task's id is 404 cron.not_found"

# Online update in a transient unit: the package restarts both services.
api -X POST "$base/api/v1/updates/check" | grep_q '"status":"available"' || fail "no update offered"
helper_pid=$(systemctl show -p MainPID --value cairn-helper.service)
code=$(api -o /root/apply.json -w '%{http_code}' -X POST "$base/api/v1/updates/apply" -d '{"version":"0.2.0"}')
[ "$code" = 202 ] || fail "apply 0.2.0: $code $(cat /root/apply.json)"
# wait_update: the web process restarts in the middle, so requests may fail.
wait_update() {
	for _ in $(seq 300); do
		s=$(api "$base/api/v1/updates" 2>/dev/null | sed -n 's/.*"job":{"state":"\([a-z]*\)".*/\1/p' || true)
		case "$s" in succeeded | failed | interrupted) echo "$s"; return ;; esac
		sleep 2
	done
	echo timeout
}
[ "$(wait_update)" = succeeded ] || fail "update to 0.2.0"
is_version 0.2.0 || fail "0.2.0 not installed"
journal_has 'Started cairn-update-[0-9]*.service' || fail "no transient update unit"
wait_web
api "$base/api/v1/meta" | grep_q '"version":"0.2.0"' || fail "cairn-web was not restarted into 0.2.0"
[ "$(systemctl show -p MainPID --value cairn-helper.service)" != "$helper_pid" ] || fail "helper was not restarted"
grep -q 0.2.0 "$updates/current" || fail "rollback pointer"
step "online update to 0.2.0 in a transient unit; both services restarted into 0.2.0"

# The run stopped cairn-web before it installed, copied the database while
# nothing wrote it, and counted the update as done only once 0.2.0
# answered. The copy is root's alone and records the version it came from.
json() { python3 -c "import json,sys; d=json.load(sys.stdin); print($1)"; }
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
step "update log: cairn-web stopped, the database copied, 0.2.0 answering; the copy root 700/600, its manifest from 0.1.0"

login
code=$(api -o /root/apply.json -w '%{http_code}' -X POST "$base/api/v1/updates/apply" -d '{"version":"0.3.0"}')
[ "$code" = 202 ] || fail "apply 0.3.0: $code $(cat /root/apply.json)"
[ "$(wait_update)" = failed ] || fail "the uninstallable 0.3.0 did not fail"
api "$base/api/v1/updates" | grep_q 'the previous version was restored' || fail "rollback not reported"
is_version 0.2.0 || fail "0.2.0 not restored"
wait_web
systemctl is-active --quiet cairn-web.service || fail "cairn-web not running after the rollback"
step "update to 0.3.0 failed and 0.2.0 was restored; panel running"

# The pre-release 0.4.0-beta.1 (test/lib/release-fixture.sh) installs but
# does not run. The helper reads the channel from the configuration each
# time an update starts.
bad=0.4.0-beta.1
sed -i 's/^channel = "stable"$/channel = "beta"/' /etc/cairn/config.toml
grep_q '^channel = "beta"$' /etc/cairn/config.toml || fail "channel not switched to beta"

# An update run killed half-way, here while it stops cairn-web: a request
# still sending its body keeps cairn-web stopping for the 15 seconds it
# waits for the requests in flight, so the kill lands before anything is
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
' "${base##*:}" "$loc" "$jar" "$(skey)" /root/held >/root/held.log 2>&1 &
holder=$!
for _ in $(seq 50); do [ -e /root/held ] && break; sleep 0.2; done
[ -e /root/held ] || fail "the held request did not get through: $(cat /root/held.log)"
web_inv=$(systemctl show -p InvocationID --value cairn-web.service)
code=$(api -o /root/apply.json -w '%{http_code}' -X POST "$base/api/v1/updates/apply" -d "{\"version\":\"$bad\"}")
[ "$code" = 202 ] || fail "apply $bad: $code $(cat /root/apply.json)"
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
grep_q -x 'RuntimeMaxUSec=1h 21min' /root/update-unit.txt && grep_q -F 'argv[]=/usr/bin/systemctl --no-block start cairn-web.service' /root/update-unit.txt ||
	fail "update unit properties: $(cat /root/update-unit.txt)"
step "update unit accepted by systemd $(systemctl --version | awk 'NR==1 {print $2}'): RuntimeMaxUSec=1h 21min, ExecStopPost starts cairn-web.service"
for _ in $(seq 60); do systemctl is-active --quiet cairn-web.service && break; sleep 1; done
systemctl is-active --quiet cairn-web.service || fail "cairn-web not started again after the update unit was killed: $(systemctl status cairn-web.service --no-pager 2>&1 | head -5)"
[ "$(systemctl show -p InvocationID --value cairn-web.service)" != "$web_inv" ] || fail "cairn-web was never stopped"
wait_web
[ "$(wait_update)" = interrupted ] || fail "killed update: $(api "$base/api/v1/updates")"
api "$base/api/v1/updates" >/root/updates.json
json 'd["job"]["error"]' </root/updates.json | grep_q -F 'dpkg --audit' || fail "interrupted without the dpkg hint: $(cat /root/updates.json)"
api "$base/api/v1/audit?action=update.finish&limit=20" >/root/audit.json
python3 -c '
import json, sys
e = json.load(open(sys.argv[1]))["entries"]
sys.exit(0 if any(x["result"] == "update.interrupted" and (x.get("params") or {}).get("version") == sys.argv[2] for x in e) else 1)' /root/audit.json "$bad" ||
	fail "interruption not audited: $(cat /root/audit.json)"
is_version 0.2.0 && [ -z "$(dpkg --audit 2>&1)" ] || fail "the killed update changed the package: $(dpkg-query -W cairn) $(dpkg --audit 2>&1)"
journal_has 'update interrupted: its run ended without finishing' || fail "the helper did not log the interruption"
api "$base/api/v1/meta" | grep_q '"version":"0.2.0"' || fail "panel version after the interruption: $(api "$base/api/v1/meta")"
step "update to $bad killed while it stopped cairn-web: cairn-web started again by ExecStopPost, the job interrupted (hint: dpkg --audit), update.finish audited as update.interrupted, 0.2.0 untouched"

# Tried again, the same version installs, but its cairn-web commits one
# migration and fails on the next. Once the health check gives up (two
# minutes), the run installs 0.2.0 again and puts back the database from
# before the update: 0.2.0 refuses the migrated one.
dbq() { runuser -u cairn -- python3 -I -c 'import sqlite3, sys; print(sqlite3.connect("/var/lib/cairn/cairn.db").execute(sys.argv[1]).fetchone()[0])' "$1"; }
login
schema=$(dbq 'SELECT MAX(version) FROM schema_migrations')
# The copy is put back with the owner and mode the database had.
dbmode=$(stat -c '%U:%G %a' /var/lib/cairn/cairn.db)
t0=$(date +%s)
code=$(api -o /root/apply.json -w '%{http_code}' -X POST "$base/api/v1/updates/apply" -d "{\"version\":\"$bad\"}")
[ "$code" = 202 ] || fail "apply $bad again: $code $(cat /root/apply.json)"
[ "$(wait_update)" = failed ] || fail "$bad did not fail: $(api "$base/api/v1/updates")"
api "$base/api/v1/updates" >/root/updates.json
json 'd["job"]["error"]' </root/updates.json >/root/update-error.txt
for want in "version $bad was installed but does not run" "the previous version was restored, with the database from before the update"; do
	grep_q -F -- "$want" /root/update-error.txt || fail "rollback of $bad: no \"$want\" in: $(cat /root/update-error.txt)"
done
json 'd["job"]["log"]' </root/updates.json >/root/update-log.txt
grep_q -F '== putting back the database from before the update' /root/update-log.txt || fail "update log: $(cat /root/update-log.txt)"
is_version 0.2.0 || fail "0.2.0 not installed again: $(dpkg-query -W cairn)"
wait_web
api "$base/api/v1/meta" | grep_q '"version":"0.2.0"' || fail "panel version after the rollback: $(api "$base/api/v1/meta")"
journalctl -u cairn-web.service --since "@$t0" --no-pager >/root/web-journal.txt 2>&1 || true
grep_q -E 'migration [0-9]+_acc_fail\.sql' /root/web-journal.txt || fail "$bad did not stop at its failing migration: $(tail -20 /root/web-journal.txt)"
[ "$(dbq 'SELECT MAX(version) FROM schema_migrations')" = "$schema" ] || fail "schema after the rollback: $(dbq 'SELECT MAX(version) FROM schema_migrations'), was $schema"
[ "$(dbq "SELECT COUNT(*) FROM sqlite_master WHERE name = 'acc_probe'")" = 0 ] || fail "the table made by $bad is still there"
[ "$(stat -c '%U:%G %a' /var/lib/cairn/cairn.db)" = "$dbmode" ] || fail "cairn.db after the rollback: $(stat -c '%U:%G %a' /var/lib/cairn/cairn.db), was $dbmode"
for f in /var/lib/cairn/cairn.db*; do
	case "$(stat -c '%U:%G %a' "$f")" in "cairn:cairn 600" | "cairn:cairn 640") ;; *) fail "$f after the rollback: $(stat -c '%U:%G %a' "$f")" ;; esac
done
[ "$(json 'd["version"]' <"$updates/database/manifest.json")" = 0.2.0 ] || fail "manifest: $(cat "$updates/database/manifest.json")"
login
step "$bad installed but did not run (stopped at its second migration): 0.2.0 back with the database from before the update (schema $schema, no acc_probe), cairn.db back as $dbmode (the rest cairn:cairn, no access for others), admin signs in"

# A database a newer version migrated: cairn-web and the cairn command
# refuse it and leave it as it is; without that row the panel runs again.
systemctl stop cairn-web.service
runuser -u cairn -- python3 -I -c 'import sqlite3; c = sqlite3.connect("/var/lib/cairn/cairn.db"); c.execute("INSERT INTO schema_migrations (version, applied_at) VALUES (9999, 0)"); c.commit()'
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
runuser -u cairn -- python3 -I -c 'import sqlite3; c = sqlite3.connect("/var/lib/cairn/cairn.db"); c.execute("DELETE FROM schema_migrations WHERE version = 9999"); c.commit()'
systemctl reset-failed cairn-web.service 2>/dev/null || true
systemctl start cairn-web.service
wait_web
cairn setup-link --hint --lang en >/root/cli.txt 2>&1 || fail "the cairn command after the row was removed: $(cat /root/cli.txt)"
login
step "a database a newer version migrated (schema 9999): cairn-web stops with the reason in its journal and does not answer, the cairn command refuses it, it is left as it is; without that row the panel runs again"

# Removed without purging, then installed again: the package's scripts
# turn off the services and every task timer (the helper they run goes
# away) and remember which were on; installing again turns on exactly
# those, not a task the user had turned off.
api -X PUT "$base/api/v1/cron/$b" -d '{"name":"broken","type":"shell","schedule":"daily","user":"alice","script":"echo oops; exit 3","enabled":false}' >/root/cron-put.json
[ "$(waitjob "$(json 'd["job"]["id"]' </root/cron-put.json)")" = succeeded ] || fail "turning the broken task off: $(cat /root/cron-put.json)"
! systemctl is-enabled --quiet "cairn-cron-$b.timer" || fail "the broken task's timer is still enabled"
units="cairn-helper.socket cairn-web.service cairn-firewall.service cairn-forward.service cairn-cron-$t.timer cairn-cron-$b.timer cairn-cron-$k.timer"
unit_states() { for u in $units; do printf '%s=%s\n' "$u" "$(systemctl is-enabled "$u" 2>/dev/null || true)"; done; }
unit_states >/root/units-before.txt
grep_q -x "cairn-cron-$t.timer=enabled" /root/units-before.txt && grep_q -x 'cairn-web.service=enabled' /root/units-before.txt || fail "units before the removal: $(cat /root/units-before.txt)"
apt-get remove -y cairn >/root/remove.log 2>&1 || fail "remove: $(tail -20 /root/remove.log)"
grep_q 'configuration and data were kept' /root/remove.log || fail "remove did not say what it kept: $(cat /root/remove.log)"
[ -z "$(systemctl list-timers --no-legend 'cairn-cron-*')" ] || fail "task timers still active after the removal: $(systemctl list-timers --no-legend 'cairn-cron-*')"
for u in "cairn-cron-$t.timer" "cairn-cron-$k.timer"; do
	! systemctl is-enabled --quiet "$u" 2>/dev/null || fail "$u still enabled after the removal"
done
! systemctl is-active --quiet cairn-web.service && ! systemctl is-active --quiet cairn-helper.socket || fail "services still running after the removal"
[ -f /var/lib/cairn/cairn.db ] && [ -f /etc/cairn/config.toml ] && [ -s /var/lib/cairn-helper/enabled-before-remove ] || fail "remove did not keep the data and the list of enabled units"
curl -fsSL -o /root/cairn_0.2.0-1_amd64.deb "$R/download/v0.2.0/cairn_0.2.0-1_amd64.deb" || fail "download 0.2.0"
apt-get install -y /root/cairn_0.2.0-1_amd64.deb >/root/reinstall.log 2>&1 || fail "installing again: $(tail -20 /root/reinstall.log)"
is_version 0.2.0 || fail "0.2.0 not installed again"
unit_states >/root/units-after.txt
cmp -s /root/units-before.txt /root/units-after.txt || fail "units after installing again: $(diff /root/units-before.txt /root/units-after.txt)"
systemctl is-active --quiet "cairn-cron-$t.timer" || fail "hello's timer not started again"
[ ! -e /var/lib/cairn-helper/enabled-before-remove ] || fail "the list of enabled units was left behind"
wait_web
login
step "apt-get remove: cairn-web, the helper socket and the task timers turned off, data kept; installed again: the units enabled before are enabled again (hello's and the backup task's timers, not the task turned off), panel answers"

apt-get purge -y cairn >/root/purge.log 2>&1 || fail "purge"
for u in cairn-web.service cairn-helper.service cairn-helper.socket; do
	[ "$(systemctl show -p LoadState --value "$u")" = not-found ] || fail "$u left behind"
done
# What a purge leaves is listed in README.md ("Uninstall"): of the panel's
# own files only the local backups (the backup task above made one), and
# /etc/cairn/apps while an app site's environment file is in it (the app
# site is gone, so /etc/cairn is too).
[ ! -e /etc/cairn ] && [ ! -e /var/lib/cairn-helper ] && [ ! -e /var/lib/cairn-unpack ] && [ ! -e /run/cairn/helper.sock ] || fail "purge left files behind"
[ "$(ls -A /var/lib/cairn)" = backups ] || fail "purge kept more than the backups: $(ls -A /var/lib/cairn)"
ls /var/lib/cairn/backups/plans/"$plan"/* >/dev/null 2>&1 || fail "purge deleted the local backup"
grep_q 'kept in /var/lib/cairn/backups' /root/purge.log || fail "purge did not say where the backups are"
if [ -e /etc/cairn-cron ] || ls /etc/systemd/system/cairn-cron-* >/dev/null 2>&1; then fail "scheduled tasks left behind"; fi
! pgrep -f 'cairn-(web|helper)' >/dev/null || fail "processes left running"
! nft list table inet cairn >/dev/null 2>&1 && [ ! -e /etc/cairn-firewall ] || fail "the firewall table or its file left behind"
step "purged: units, files, scheduled tasks, socket, processes and Cairn's nftables table gone; local backups kept"
echo "== PASS: ${PRETTY_NAME} (VM)"
