#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
#
# Runs as root inside the test VM (see run.sh): sites, apps, a four-layer
# proxy and databases on any supported family, with the real systemd and
# (on EL) SELinux enforcing. It checks what PHP-FPM may write, the SELinux
# types of the site directories and ports, and that nothing the panel set
# up was denied by SELinux.
#
# Two passes, each on a fresh VM:
#
#   SCRIPT=sites.sh bash test/vm/run.sh rocky-9
#   SCRIPT='sites.sh system' bash test/vm/run.sh ubuntu-22.04
#
# The first installs the recommended lines, which mostly come from the
# upstream repositories (nginx.org, MariaDB's, Redis's), and moves sites
# between two PHP lines. The second ("system" as the argument, or
# SYSTEM_SOURCES=1) installs nginx and the databases from the system's own
# repositories (origin "system": on Debian and Ubuntu nginx runs as
# www-data and loads its modules from modules-enabled), MySQL instead of
# MariaDB on Ubuntu 24.04 and 26.04, and PostgreSQL on Debian and Ubuntu;
# at the end it removes nginx and the database server through the panel.
set -euo pipefail
grep_q() { grep "$@" >/dev/null; }
R=http://10.0.2.2:8080/releases
. /etc/os-release
# systemd enforces SocketBindAllow= and SocketBindDeny= only when it was
# built with its BPF framework (+BPF_FRAMEWORK in systemctl --version;
# systemd 249 does not list it): elsewhere the panel's drop-ins are
# written and have no effect (ACC-F8), and the binds are only reported.
bindbpf=no
systemctl --version | grep -q -- '+BPF_FRAMEWORK' && bindbpf=yes
nobpf="not enforced: systemd $(systemctl --version | awk 'NR == 1 {print $2}') is built without BPF_FRAMEWORK (ACC-F8)"
step() { printf '  - %s\n' "$*"; }
variant=recommended
if [ "${1:-}" = system ] || [ "${SYSTEM_SOURCES:-0}" = 1 ]; then variant=system; fi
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
denials() {
	[ "$selinux" = yes ] || return 0
	avcs | grep -E 'comm="(nginx|php-fpm|mariadbd|mysqld|redis-server|valkey-server|node|sh|cairn-helper)"' || true
}
fail() {
	printf 'FAIL: %s\n' "$*" >&2
	tail -40 /root/job.log >&2 2>/dev/null || true
	if [ "$selinux" = yes ]; then
		echo "--- AVC denials:" >&2
		denials | tail -30 >&2
	fi
	journalctl -u cairn-helper -u nginx --no-pager -n 40 >&2 || true
	# A database server that went away (restarted, or killed for memory).
	echo "--- database servers and the kernel's out-of-memory kills:" >&2
	journalctl -u 'mysql*' -u 'mariadb*' -u 'postgresql*' -u 'redis*' -u 'valkey*' --no-pager -n 30 >&2 2>/dev/null || true
	journalctl -k -b --no-pager 2>/dev/null | grep -i -E 'out of memory|oom-kill|killed process' | tail -10 >&2 || true
	free -m >&2 || true
	exit 1
}
# A check that fails the run only at its end, so that the rest still runs:
# for behaviour the acceptance asks about rather than expects (see the
# callers), which nothing after it depends on.
later() { printf 'FAIL (reported at the end): %s\n' "$*" | tee -a /root/later.txt >&2; }
: >/root/later.txt
export DEBIAN_FRONTEND=noninteractive
echo "== ${PRETTY_NAME} (VM, sites and databases, $variant lines; SELinux enforcing: $selinux)"

curl -fsSL "$R/latest/download/install.sh" -o /root/install.sh
sh /root/install.sh --mirror "$R" --lang en --yes >/root/install.log 2>&1 || fail "install.sh"
port=$(sed -n 's/^listen = "0.0.0.0:\([0-9]*\)"/\1/p' /etc/cairn/config.toml)
base="https://127.0.0.1:${port}"
for _ in $(seq 120); do curl -sk -o /dev/null "$base/api/v1/meta" && break; sleep 1; done
jar=/root/jar elevated=/root/elevated-at
# A fresh install hides the panel behind a secret entry path: a request
# without the cookie that path sets gets a plain 404 (enough for the loop
# above, which only waits for an answer). enter visits the path once for a
# jar, and again once the jar was removed for a new sign-in; without an
# entry it does nothing. The raw curl runs below send the jar's cookies.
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
# A step-up lasts 10 minutes (the default of security.step_up_window,
# which this test leaves as it is): every call elevates again first once the
# last step-up is 8 minutes old (kept in a file: calls run in command
# substitutions).
fresh() {
	if [ -s "$elevated" ] && [ $(($(date +%s) - $(cat "$elevated"))) -ge 480 ]; then elevate; fi
}
api() {
	fresh
	req "$@"
}
json() { python3 -c "import json,sys; d=json.load(sys.stdin); print($1)"; }
pw=vm-test-password-1
token=$(grep -o 'token=[A-Za-z0-9_-]*' /root/install.log | head -1 | cut -d= -f2)
api -X POST "$base/api/v1/setup" -d "{\"token\":\"$token\",\"username\":\"admin\",\"password\":\"$pw\",\"locale\":\"en\"}" | keep_key | grep_q '"username":"admin"' || fail "setup"
login() {
	rm -f "$jar" "$elevated"
	req -X POST "$base/api/v1/auth/login" -d "{\"username\":\"admin\",\"password\":\"$pw\"}" | keep_key | grep_q '"username":"admin"' || fail "login"
	elevate
}
login
# Every job's log, for the checks over all of them at the end.
jobs_log=/root/jobs.log
: >"$jobs_log"
# start_job METHOD PATH [BODY]: starts a job and prints its ID, "" when the
# request was refused (the answer is in /root/answer).
start_job() {
	local r
	r=$(api -X "$1" "$base$2" ${3:+-d "$3"})
	printf '%s' "$r" >/root/answer
	printf '%s' "$r" | python3 -c 'import json, sys
try:
    print(json.load(sys.stdin).get("job", {}).get("id", ""))
except ValueError:
    print("")'
}
# wait_job ID: waits for the job to end and prints "<state> <error code>";
# its log is in /root/job.log.
wait_job() {
	local r="" state="" offset=0
	: >/root/job.log
	for _ in $(seq 300); do
		r=$(api "$base/api/v1/jobs/$1/log?offset=$offset&wait=20")
		printf '%s' "$r" | python3 -c 'import json,sys; print(json.load(sys.stdin)["log"], end="")' >>/root/job.log
		offset=$(printf '%s' "$r" | json 'd["offset"]')
		state=$(printf '%s' "$r" | json 'd["job"]["state"]')
		case "$state" in succeeded | failed | canceled | interrupted) break ;; esac
	done
	cat /root/job.log >>"$jobs_log"
	printf '%s %s\n' "$state" "$(printf '%s' "$r" | json '(d["job"].get("error") or {}).get("code", "")')"
}
# job METHOD PATH [BODY]: runs a job that may fail; prints "<state> <error
# code>", or "refused <error code>" when it was not started.
job() {
	local id
	id=$(start_job "$@")
	if [ -z "$id" ]; then
		printf 'refused %s\n' "$(json '(d.get("error") or {}).get("code", "")' </root/answer 2>/dev/null || true)"
		return 0
	fi
	wait_job "$id"
}
follow() {
	local id out
	id=$(start_job "$@")
	[ -n "$id" ] || fail "$1 $2 not started: $(cat /root/answer)"
	out=$(wait_job "$id")
	if [ "${out%% *}" != succeeded ]; then
		api "$base/api/v1/jobs/$id/log?offset=0" | python3 -c 'import json,sys; print(json.load(sys.stdin)["log"])' | tail -40 >&2 || true
		fail "$1 $2 ended $out: $(api "$base/api/v1/jobs/$id")"
	fi
}
recommended() { # software -> its recommended line ("" when not offered here)
	api "$base/api/v1/software" | python3 -c '
import json, sys
d = json.load(sys.stdin)
r = [o["line"] for s in d["software"] if s["id"] == sys.argv[1] for o in s["offers"] if o["recommended"]]
print(r[0] if r else "")' "$1"
}
# pick SOFTWARE: the line this pass installs: the recommended one, or in
# the system pass the newest line the system's repositories have ("" when
# there is none here).
pick() {
	if [ "$variant" != system ]; then
		recommended "$1"
		return
	fi
	api "$base/api/v1/software" | python3 -c '
import json, sys
d = json.load(sys.stdin)
r = [o["line"] for s in d["software"] if s["id"] == sys.argv[1] for o in s["offers"]
     if o["installable"] and any(x["origin"] == "system" for x in o.get("sources") or [])]
print(r[0] if r else "")' "$1"
}
# item SOFTWARE LINE: one item of an install request, from the system's
# repositories in the system pass.
item() {
	if [ "$variant" = system ]; then
		printf '{"software":"%s","line":"%s","origin":"system"}' "$1" "$2"
	else
		printf '{"software":"%s","line":"%s"}' "$1" "$2"
	fi
}
# offer SOFTWARE LINE EXPR: EXPR over that line's offer o, as the panel lists
# it now (a tuple prints space-separated).
offer() {
	api "$base/api/v1/software" | python3 -c '
import json, sys
d = json.load(sys.stdin)
o = next((o for s in d["software"] if s["id"] == sys.argv[1] for o in s["offers"] if o["line"] == sys.argv[2]), {})
v = eval(sys.argv[3])
print(" ".join(map(str, v)) if isinstance(v, tuple) else v)' "$1" "$2" "$3"
}
# from_system SOFTWARE LINE: in the system pass, the panel lists the line
# as installed from the system's repositories.
from_system() {
	[ "$variant" = system ] || return 0
	[ "$(offer "$1" "$2" 'o.get("installed"), o.get("origin")')" = "True system" ] ||
		fail "$1 $2 not installed from the system's repositories: $(offer "$1" "$2" 'o')"
}
# config_read SOFTWARE LINE: the panel reads the line's first configuration
# file, which is where the installed packages keep it; prints its path.
config_read() {
	local id p r
	read -r id p <<<"$(offer "$1" "$2" 'o["configs"][0]["id"], o["configs"][0]["path"]')"
	r=$(api "$base/api/v1/software/$1/lines/$2/configs/$id")
	[ -f "$p" ] && [ "$(printf '%s' "$r" | json 'd.get("path", "")')" = "$p" ] || fail "configuration $id of $1 $2 ($p): $r"
	printf '%s' "$p"
}
setype() { ls -Zd "$1" | awk '{print $1}' | cut -d: -f3; }
port_type() { semanage port -l | awk -v p="$2" -v pr="$1" '$2 == pr { for (i = 3; i <= NF; i++) { gsub(",", "", $i); if ($i == p) print $1 } }' | head -1; }
# The type a local rule (semanage port -a/-m) gives a port, "" for none.
local_port_type() { semanage port -l -C | awk -v p="$2" -v pr="$1" '$2 == pr { for (i = 3; i <= NF; i++) { gsub(",", "", $i); if ($i == p) print $1 } }' | head -1; }
node_domain() { ps -eZ | grep -w node | awk '{print $1}' | cut -d: -f3 | head -1; } # the SELinux domain the app runs in
nginx_user() { sed -n 's/^[[:space:]]*user[[:space:]]\{1,\}\([^;[:space:]]*\).*/\1/p' /etc/nginx/nginx.conf | head -1; }
# ck HOST COOKIE PATH: what a site answers to a request with that Cookie.
ck() { curl -s -H "Host: $1" -H "Cookie: $2" "http://127.0.0.1$3"; }
# upload DIR NAME FILE: FILE into the sites root at DIR as NAME, as the file
# manager uploads (tus, one part); prints the job's "<state> <error code>".
upload() {
	local meta loc jid
	fresh
	meta="root $(printf sites | base64 -w0),dir $(printf '%s' "$1" | base64 -w0),filename $(printf '%s' "$2" | base64 -w0)"
	loc=$(curl -sk -b "$jar" -D - -o /dev/null -X POST -H "X-Cairn-Session: $(skey)" -H 'Tus-Resumable: 1.0.0' \
		-H "Upload-Length: $(stat -c %s "$3")" -H "Upload-Metadata: $meta" "$base/api/v1/files/uploads" | tr -d '\r' | sed -n 's/^Location: //Ip')
	[ -n "$loc" ] || fail "upload of $2 into $1 not created"
	jid=$(curl -sk -b "$jar" -D - -o /dev/null -X PATCH -H "X-Cairn-Session: $(skey)" -H 'Tus-Resumable: 1.0.0' \
		-H 'Content-Type: application/offset+octet-stream' -H 'Upload-Offset: 0' --data-binary @"$3" "$base$loc" | tr -d '\r' | sed -n 's/^Cairn-Job: //Ip')
	[ -n "$jid" ] || fail "upload of $2 into $1: no job after the last part"
	wait_job "$jid"
}

# PHP: the runner may write tmp/ and the writable directory, nothing else.
php=$(pick php)
nginx=$(pick nginx)
[ -n "$php" ] && [ -n "$nginx" ] || fail "no PHP or nginx line for the $variant pass: PHP '$php', nginx '$nginx'"
follow POST /api/v1/software/install "{\"items\":[$(item nginx "$nginx"),$(item php "$php")]}"
systemctl is-active --quiet nginx.service || fail "nginx not running"
from_system nginx "$nginx"
from_system php "$php"
follow POST /api/v1/sites "{\"type\":\"php\",\"domains\":[\"php.test\"],\"php\":\"$php\",\"writable\":[\"uploads\"]}"
runuser -u cw-php-test -- tee /srv/www/php-test/app/index.php >/dev/null <<'PHP'
<?php
$up = @file_put_contents(__DIR__ . '/uploads/x.txt', 'x') !== false ? 'yes' : 'no';
$code = @file_put_contents(__DIR__ . '/hack.php', 'x') !== false ? 'yes' : 'no';
$tmp = @file_put_contents(sys_get_temp_dir() . '/t.txt', 'x') !== false ? 'yes' : 'no';
session_start(); $_SESSION['n'] = 1; session_write_close();
echo "uploads=$up code=$code tmp=$tmp session=" . (session_status() === PHP_SESSION_NONE ? 'ok' : 'open');
PHP
out=$(curl -s -H 'Host: php.test' http://127.0.0.1/)
[ "$out" = "uploads=yes code=no tmp=yes session=ok" ] || fail "PHP site: $out"
[ "$(stat -c %U /srv/www/php-test/app/uploads/x.txt)" = cw-php-test-run ] || fail "upload owner"
if [ "$selinux" = yes ]; then
	[ "$(setype /srv/www/php-test/app)" = httpd_sys_content_t ] || fail "app dir type $(setype /srv/www/php-test/app)"
	[ "$(setype /srv/www/php-test/app/uploads)" = httpd_sys_rw_content_t ] || fail "uploads type $(setype /srv/www/php-test/app/uploads)"
	[ "$(setype /srv/www/php-test/tmp)" = httpd_sys_rw_content_t ] || fail "tmp type"
	[ "$(setype /srv/www/php-test/app/uploads/x.txt)" = httpd_sys_rw_content_t ] || fail "upload type"
fi

# The nginx this pass installed, as its packages lay it out: the system's
# runs as www-data on Debian and Ubuntu and loads its modules (the stream
# module among them) from modules-enabled, EL's from /usr/share/nginx/
# modules; nginx.org's runs as nginx and has the stream module built in.
ngx_user=$(nginx_user)
ngx_version=$(nginx -v 2>&1 | sed -n 's/^nginx version: nginx\/\([0-9.]*\).*/\1/p')
case "$variant/$family" in
	system/debian)
		want_user=www-data
		grep_q -E '^[[:space:]]*include[[:space:]]+/etc/nginx/modules-enabled/\*\.conf;' /etc/nginx/nginx.conf ||
			fail "the system's nginx.conf does not include modules-enabled: $(grep -n include /etc/nginx/nginx.conf)"
		ls /etc/nginx/modules-enabled/*stream* >/dev/null 2>&1 || fail "no stream module in modules-enabled: $(ls -l /etc/nginx/modules-enabled 2>&1)"
		layout="modules from /etc/nginx/modules-enabled" ;;
	system/el)
		want_user=nginx
		grep_q -E '^[[:space:]]*include[[:space:]]+/usr/share/nginx/modules/\*\.conf;' /etc/nginx/nginx.conf ||
			fail "the system's nginx.conf does not include /usr/share/nginx/modules: $(grep -n include /etc/nginx/nginx.conf)"
		ls /usr/share/nginx/modules/*stream* >/dev/null 2>&1 || fail "no stream module in /usr/share/nginx/modules: $(ls -l /usr/share/nginx/modules 2>&1)"
		layout="modules from /usr/share/nginx/modules" ;;
	*)
		want_user=nginx
		nginx -V 2>&1 | tr ' ' '\n' | grep_q -x -- --with-stream || fail "nginx $ngx_version has no built-in stream module: $(nginx -V 2>&1 | tail -1)"
		layout="stream module built in" ;;
esac
[ "$ngx_user" = "$want_user" ] || fail "nginx's workers run as '$ngx_user', not $want_user: $(grep -n '^ *user' /etc/nginx/nginx.conf)"
ngx_conf=$(config_read nginx "$nginx")
step "nginx $ngx_version (line $nginx, $(offer nginx "$nginx" 'o.get("origin")')): workers run as $ngx_user, $layout; the panel reads $ngx_conf"

# The sites' log directory: nginx's workers reopen their logs there after
# logrotate (USR1), so it is root's and their group's, 750.
[ "$(stat -c '%U:%G %a' /var/log/nginx/cairn)" = "root:$ngx_user 750" ] || fail "log directory: $(stat -c '%U:%G %a' /var/log/nginx/cairn)"
if [ "$selinux" = yes ]; then [ "$(setype /var/log/nginx/cairn)" = httpd_log_t ] || fail "log directory type $(setype /var/log/nginx/cairn)"; fi
if ! command -v logrotate >/dev/null; then
	if [ "$family" = debian ]; then apt-get install -y -qq logrotate >/dev/null; else dnf install -y -q logrotate >/dev/null; fi
fi
al=/var/log/nginx/cairn/php-test.access.log
[ -s "$al" ] || fail "nothing in $al: $(ls -l /var/log/nginx/cairn)"
logrotate -f /etc/logrotate.d/cairn-nginx >/root/logrotate.log 2>&1 || fail "logrotate: $(cat /root/logrotate.log)"
rotated=""
for f in "$al".1 "$al"-*; do
	if [ -e "$f" ]; then rotated=$f; fi
done
[ -n "$rotated" ] || fail "logrotate did not rotate $al: $(ls -l /var/log/nginx/cairn) $(cat /root/logrotate.log)"
for _ in $(seq 10); do
	curl -s -o /dev/null -H 'Host: php.test' http://127.0.0.1/
	[ -s "$al" ] && break
	sleep 1
done
[ -s "$al" ] || fail "nginx did not log to a new $al after logrotate: $(ls -l /var/log/nginx/cairn)"
step "site logs: /var/log/nginx/cairn is root:$ngx_user 750$( [ "$selinux" = yes ] && echo ', httpd_log_t'); after logrotate -f nginx writes a new php-test.access.log"

# The site's code gets the request's cookies without the panel's own
# (__Host-cairn_*), through maps nginx -t must accept (named captures, a
# lazy quantifier: the system's PCRE too).
runuser -u cw-php-test -- tee /srv/www/php-test/app/c.php >/dev/null <<'PHP'
<?php echo $_SERVER['HTTP_COOKIE'] ?? '(none)';
PHP
[ "$(ck php.test '__Host-cairn_session=x; site=1' /c.php)" = site=1 ] || fail "PHP got the cookies $(ck php.test '__Host-cairn_session=x; site=1' /c.php)"
[ "$(ck php.test 'site=1; __Host-cairn_session=x; __Host-cairn_device=y; b=2' /c.php)" = 'site=1; b=2' ] ||
	fail "PHP got the cookies $(ck php.test 'site=1; __Host-cairn_session=x; __Host-cairn_device=y; b=2' /c.php)"
[ "$(ck php.test '__Host-cairn_session=x' /c.php)" = '(none)' ] || fail "PHP got the cookies $(ck php.test '__Host-cairn_session=x' /c.php)"
nginx -t >/root/nginx-t.log 2>&1 || fail "nginx -t: $(cat /root/nginx-t.log)"
grep_q cairn_site_cookie /etc/nginx/cairn/sites/php-test.conf || fail "php-test.conf does not pass \$cairn_site_cookie"
step "cookies: PHP gets site=1 (and site=1; b=2), never __Host-cairn_*; nginx $ngx_version -t accepts the cookie maps"

# PHP-FPM is kept off the apps' ports by a drop-in (SocketBindDeny, cgroup
# v2), in force once systemd reloaded it: PHP-FPM is not restarted for it.
fpm_svc=$(offer php "$php" 'o["fpm"]["service"]')
dropin=/etc/systemd/system/$fpm_svc.service.d/cairn-app-ports.conf
grep_q -x 'SocketBindDeny=tcp:20000-29999' "$dropin" || fail "no app port range in $dropin: $(cat "$dropin" 2>&1)"
if [ "$selinux" = yes ]; then
	step "PHP-FPM $fpm_svc: $dropin denies tcp:20000-29999 (the bind itself is tried on Debian and Ubuntu: SELinux refuses php-fpm that port first)"
else
	runuser -u cw-php-test -- tee /srv/www/php-test/app/p.php >/dev/null <<'PHP'
<?php echo @stream_socket_server('tcp://127.0.0.1:20001') === false ? 'refused' : 'bound';
PHP
	out=$(curl -s -H 'Host: php.test' http://127.0.0.1/p.php)
	if [ "$bindbpf" = no ]; then
		step "PHP-FPM $fpm_svc: $dropin denies tcp:20000-29999, $nobpf; PHP's bind on 20001: $out"
	elif [ "$out" = refused ]; then
		step "PHP-FPM $fpm_svc: PHP cannot listen on 20001 (SocketBindDeny from $dropin, without restarting PHP-FPM)"
	else
		# systemd drops SocketBindDeny from a running service at a later
		# daemon-reload until it restarts (ACC-F15): the nftables port guard
		# is what keeps the apps' ports. Once restarted, PHP-FPM is held.
		systemctl restart "$fpm_svc"
		sleep 2
		again=$(curl -s -H 'Host: php.test' http://127.0.0.1/p.php)
		[ "$again" = refused ] || fail "PHP listened on 127.0.0.1:20001 after a restart of $fpm_svc with $dropin: $again"
		step "PHP-FPM $fpm_svc: PHP could listen on 20001 before PHP-FPM restarted (SocketBindDeny lost at a daemon-reload, ACC-F15), and cannot after the restart"
	fi
fi

# Files uploaded through the file manager get the types of where they are
# put, and are served.
printf '<p>up-app</p>\n' >/root/up-app.html
printf '<p>up-rw</p>\n' >/root/up-rw.html
[ "$(upload php-test/app up-app.html /root/up-app.html)" = "succeeded " ] || fail "upload into php-test/app"
[ "$(upload php-test/app/uploads up-rw.html /root/up-rw.html)" = "succeeded " ] || fail "upload into php-test/app/uploads"
[ "$(curl -s -H 'Host: php.test' http://127.0.0.1/up-app.html)" = '<p>up-app</p>' ] || fail "uploaded up-app.html: $(curl -s -i -H 'Host: php.test' http://127.0.0.1/up-app.html | head -1)"
[ "$(curl -s -H 'Host: php.test' http://127.0.0.1/uploads/up-rw.html)" = '<p>up-rw</p>' ] || fail "uploaded uploads/up-rw.html: $(curl -s -i -H 'Host: php.test' http://127.0.0.1/uploads/up-rw.html | head -1)"
if [ "$selinux" = yes ]; then
	[ "$(setype /srv/www/php-test/app/up-app.html)" = httpd_sys_content_t ] || fail "uploaded file type $(ls -Z /srv/www/php-test/app/up-app.html)"
	[ "$(setype /srv/www/php-test/app/uploads/up-rw.html)" = httpd_sys_rw_content_t ] || fail "uploaded file type $(ls -Z /srv/www/php-test/app/uploads/up-rw.html)"
fi
step "file manager uploads into app/ and app/uploads/ are served$( [ "$selinux" = yes ] && echo ' (httpd_sys_content_t, httpd_sys_rw_content_t)')"

# A reverse proxy site: its upstream gets the cookies without the panel's,
# and nginx's workers are not put in its group (they serve no files of it).
cat >/root/echo.py <<'PY'
import http.server, sys

class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        body = ("cookie=" + (self.headers.get("Cookie") or "(none)")).encode()
        self.send_response(200)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass

http.server.HTTPServer(("127.0.0.1", int(sys.argv[1])), H).serve_forever()
PY
setsid python3 /root/echo.py 18731 >/dev/null 2>&1 &
echopid=$!
follow POST /api/v1/sites '{"type":"proxy","domains":["echo.test"],"proxy":{"url":"http://127.0.0.1:18731/"}}'
for _ in $(seq 20); do curl -sf -o /dev/null -H 'Host: echo.test' http://127.0.0.1/ && break; sleep 1; done
[ "$(ck echo.test '__Host-cairn_session=x; site=1' /)" = cookie=site=1 ] || fail "the proxied upstream got: $(ck echo.test '__Host-cairn_session=x; site=1' /)"
[ "$(ck echo.test '__Host-cairn_session=x' /)" = 'cookie=(none)' ] || fail "the proxied upstream got: $(ck echo.test '__Host-cairn_session=x' /)"
grep_q cairn_site_cookie /etc/nginx/cairn/sites/echo-test.conf || fail "echo-test.conf does not pass \$cairn_site_cookie"
nginx -t >/root/nginx-t.log 2>&1 || fail "nginx -t: $(cat /root/nginx-t.log)"
! id -nG "$ngx_user" | tr ' ' '\n' | grep_q -x cw-echo-test || fail "$ngx_user is in the proxy site's group: $(id "$ngx_user")"
id -nG "$ngx_user" | tr ' ' '\n' | grep_q -x cw-php-test || fail "$ngx_user is not in the PHP site's group: $(id "$ngx_user")"
follow DELETE "/api/v1/sites/echo-test?deleteFiles=true"
kill "$echopid" 2>/dev/null || true
step "proxy site: the upstream gets site=1 without __Host-cairn_*; $ngx_user is in cw-php-test, not in cw-echo-test; deleted"

# allowSymlinks (Laravel's public/storage): a link the owner made into the
# runner's directory is given to the runner and served; a link into
# another site stays the owner's and is refused.
L=/srv/www/lv-test/app
lv="{\"type\":\"php\",\"domains\":[\"lv.test\"],\"php\":\"$php\",\"root\":\"public\",\"writable\":[\"storage/app/public\"],\"allowSymlinks\":true}"
follow POST /api/v1/sites "$lv"
# The web root is made with the site, for the owner, and serves the
# placeholder page until the site's own files are there.
[ "$(stat -c %U "$L/public")" = cw-lv-test ] && curl -s -H 'Host: lv.test' http://127.0.0.1/ | grep_q "lv.test is ready" ||
	fail "web root made with the site: $(ls -la "$L" "$L/public" 2>&1)"
runuser -u cw-lv-test -- mkdir -p "$L/public"
runuser -u cw-lv-test-run -- sh -c "echo lv-ok >$L/storage/app/public/f.txt"
runuser -u cw-lv-test -- ln -s ../storage/app/public "$L/public/storage"
runuser -u cw-lv-test -- ln -s /srv/www/php-test/app "$L/public/other"
follow PUT /api/v1/sites/lv-test "$lv"
[ "$(stat -c %U "$L/public/storage")" = cw-lv-test-run ] || fail "public/storage belongs to $(stat -c %U "$L/public/storage"), not the runner"
[ "$(stat -c %U "$L/public/other")" = cw-lv-test ] || fail "the link into php-test was given to $(stat -c %U "$L/public/other")"
[ "$(curl -s -H 'Host: lv.test' http://127.0.0.1/storage/f.txt)" = lv-ok ] ||
	fail "public/storage/f.txt: $(curl -s -i -H 'Host: lv.test' http://127.0.0.1/storage/f.txt | head -1)"
[ "$(curl -s -o /dev/null -w '%{http_code}' -H 'Host: php.test' http://127.0.0.1/index.html)" = 200 ] || fail "php-test's index.html"
code=$(curl -s -o /dev/null -w '%{http_code}' -H 'Host: lv.test' http://127.0.0.1/other/index.html)
case "$code" in 403 | 404) ;; *) fail "a link into php-test was served: $code" ;; esac
if [ "$selinux" = yes ]; then
	d=$(denials | grep 'comm="cairn-helper"' || true)
	[ -z "$d" ] || fail "SELinux denied the helper while aligning links: $d"
fi
follow DELETE "/api/v1/sites/lv-test?deleteFiles=true"
step "allowSymlinks: public/storage given to cw-lv-test-run and served; the link into php-test kept by cw-lv-test and refused ($code)$( [ "$selinux" = yes ] && echo '; no AVC for the helper')"

# Two PHP lines (the recommended pass only: PHP comes from the system in
# both): php.test moves to the second line and back while b.test on the
# second line answers throughout, each line's PHP-FPM keeping its own
# socket (cairn-<code>-php<line>.sock). Then the second line is removed
# outside the panel: its sites still move away and are deleted.
sec=$(api "$base/api/v1/software" | python3 -c '
import json, sys
d = json.load(sys.stdin)
r = [o["line"] for s in d["software"] if s["id"] == "php" for o in s["offers"]
     if o["installable"] and not o["endOfLife"] and not o["recommended"] and o.get("method") == "vendor"]
print(r[0] if r else "")')
php_spec() { printf '{"type":"php","domains":["php.test"],"php":"%s","writable":["uploads"]}' "$1"; }
if [ "$variant" != recommended ]; then
	step "PHP line changes: in the recommended pass"
elif [ -z "$sec" ]; then
	step "PHP line changes: no second PHP line offered here"
else
	follow POST /api/v1/software/install "{\"items\":[$(item php "$sec")]}"
	read -r svc1 sock1 pool1 <<<"$(offer php "$php" 'o["fpm"]["service"], o["fpm"]["socketDir"], o["fpm"]["poolDir"]')"
	read -r svc2 sock2 pool2 <<<"$(offer php "$sec" 'o["fpm"]["service"], o["fpm"]["socketDir"], o["fpm"]["poolDir"]')"
	follow POST /api/v1/sites "{\"type\":\"php\",\"domains\":[\"b.test\"],\"php\":\"$sec\"}"
	echo '<?php echo "b " . PHP_MAJOR_VERSION . "." . PHP_MINOR_VERSION;' | runuser -u cw-b-test -- tee /srv/www/b-test/app/index.php >/dev/null
	echo '<?php echo PHP_MAJOR_VERSION . "." . PHP_MINOR_VERSION;' | runuser -u cw-php-test -- tee /srv/www/php-test/app/v.php >/dev/null
	[ "$(curl -s -H 'Host: b.test' http://127.0.0.1/)" = "b $sec" ] || fail "b.test on PHP $sec: $(curl -s -H 'Host: b.test' http://127.0.0.1/ | head -3)"
	# PHP-FPM logs to its own file (error_log) as well as to the journal.
	for f in /var/log/php*-fpm.log /var/log/php-fpm/error.log /var/opt/remi/php*/log/php-fpm/error.log; do
		if [ -f "$f" ]; then printf '%s %s\n' "$f" "$(wc -l <"$f")"; fi
	done >/root/fpm-logs.before
	t=$(date +%s)
	: >/root/loop.txt
	touch /root/loop.on
	# Bounded, and off the script's output, should the script fail first.
	(for _ in $(seq 3000); do
		[ -e /root/loop.on ] || break
		curl -s -o /dev/null -m 10 -w '%{http_code}\n' -H 'Host: b.test' http://127.0.0.1/ >>/root/loop.txt || true
		sleep 0.2
	done) >/dev/null 2>&1 &
	loop=$!
	follow PUT /api/v1/sites/php-test "$(php_spec "$sec")"
	[ "$(curl -s -H 'Host: php.test' http://127.0.0.1/v.php)" = "$sec" ] || fail "php.test after the change to $sec: $(curl -s -H 'Host: php.test' http://127.0.0.1/v.php | head -3)"
	[ -S "$sock2/cairn-php-test-php$sec.sock" ] || fail "no $sock2/cairn-php-test-php$sec.sock: $(ls "$sock2")"
	! [ -e "$pool1/cairn-php-test.conf" ] || fail "the pool in $pool1 stayed after the change to $sec"
	follow PUT /api/v1/sites/php-test "$(php_spec "$php")"
	[ "$(curl -s -H 'Host: php.test' http://127.0.0.1/v.php)" = "$php" ] || fail "php.test after the change back to $php: $(curl -s -H 'Host: php.test' http://127.0.0.1/v.php | head -3)"
	rm -f /root/loop.on
	wait "$loop" || true
	[ -S "$sock1/cairn-php-test-php$php.sock" ] || fail "no $sock1/cairn-php-test-php$php.sock: $(ls "$sock1")"
	[ -S "$sock2/cairn-b-test-php$sec.sock" ] || fail "no $sock2/cairn-b-test-php$sec.sock: $(ls "$sock2")"
	! [ -e "$pool2/cairn-php-test.conf" ] || fail "the pool in $pool2 stayed after the change back to $php"
	# The line left last is reloaded by a signal: give it a moment.
	for _ in $(seq 10); do
		[ "$(ss -xl | grep -c 'cairn-php-test-php')" = 1 ] && break
		sleep 1
	done
	[ "$(ss -xl | grep -c 'cairn-php-test-php')" = 1 ] || fail "listeners on php-test's sockets: $(ss -xl | grep cairn-php-test)"
	j=$({
		journalctl -u "$svc1" -u "$svc2" --since "@$t" --no-pager
		while read -r f n; do tail -n +"$((n + 1))" "$f"; done </root/fpm-logs.before
	} | grep -E 'Another FPM|initialization failed' || true)
	[ -z "$j" ] || fail "PHP-FPM while php.test changed lines: $j"
	for s in "$svc1" "$svc2"; do systemctl is-active --quiet "$s" || fail "$s is $(systemctl is-active "$s") after the changes"; done
	total=$(wc -l </root/loop.txt)
	bad=$(grep -vxc 200 /root/loop.txt || true)
	[ "$total" -gt 0 ] || fail "no request reached b.test while php.test changed lines"
	# Requests in flight while PHP-FPM reloads may get 502 when its
	# process_control_timeout is 0 (the default; M6): reported, not fatal.
	[ "$bad" = 0 ] || later "b.test answered other than 200 while php.test changed lines: $(sort /root/loop.txt | uniq -c | tr -s ' \n' ' ')"
	step "PHP $php and $sec: php.test moved to $sec and back, b.test ($sec) answered $total requests meanwhile ($bad not 200); sockets cairn-php-test-php$php.sock and cairn-b-test-php$sec.sock, the left pool removed, one listener; $svc1 and $svc2 active, no 'Another FPM'"
	if [ "$family" = debian ]; then
		follow POST /api/v1/sites "{\"type\":\"php\",\"domains\":[\"c.test\"],\"php\":\"$sec\"}"
		apt-get remove -y "php$sec-fpm" "php$sec-cli" >/root/apt-remove.log 2>&1 || fail "apt-get remove php$sec: $(tail -5 /root/apt-remove.log)"
		[ -e "$pool2/cairn-b-test.conf" ] || fail "the pools went with the packages: $(ls -la "$pool2" 2>&1)"
		follow PUT /api/v1/sites/b-test "{\"type\":\"php\",\"domains\":[\"b.test\"],\"php\":\"$php\"}"
		! [ -e "$pool2/cairn-b-test.conf" ] || fail "b-test's pool stayed in $pool2"
		[ "$(curl -s -H 'Host: b.test' http://127.0.0.1/)" = "b $php" ] || fail "b.test on PHP $php: $(curl -s -H 'Host: b.test' http://127.0.0.1/ | head -3)"
		follow DELETE "/api/v1/sites/c-test?deleteFiles=true"
		! [ -e "$pool2/cairn-c-test.conf" ] || fail "c-test's pool stayed in $pool2"
		follow POST /api/v1/software/install "{\"items\":[$(item php "$sec")]}"
		systemctl is-active --quiet "$svc2" || fail "$svc2 is $(systemctl is-active "$svc2") after installing PHP $sec again"
		step "PHP $sec removed outside the panel (apt-get remove): b.test moved to $php and c.test deleted, both pools removed from $pool2; installed again, $svc2 active"
	else
		step "PHP line removed outside the panel: Debian and Ubuntu only (apt-get remove)"
	fi
	follow DELETE "/api/v1/sites/b-test?deleteFiles=true"
fi

follow DELETE "/api/v1/sites/php-test?deleteFiles=true"
[ "$(curl -s -o /dev/null -w '%{http_code}' -H 'Host: php.test' http://127.0.0.1/index.php)" != 200 ] || fail "deleted site still served"
if [ "$selinux" = yes ]; then ! semanage fcontext -l -C | grep_q php-test || fail "the site's file rules were kept"; fi
step "PHP $php site: uploads/, tmp/ and sessions writable by cw-php-test-run, the code not$( [ "$selinux" = yes ] && echo '; httpd_sys_content_t, writable parts httpd_sys_rw_content_t'); deleted with its rules"

# An app behind nginx and a four-layer proxy in front of it. The app may
# listen on its own port only (SocketBindAllow, SocketBindDeny=any): it
# tries the next one too and reports what it was told.
server_js=$(
	cat <<'JS'
const fs = require('fs');
let extra = 'pending';
const probe = require('net').createServer();
probe.on('error', (e) => { extra = e.code; });
probe.listen(Number(process.env.PORT) + 1, '127.0.0.1', () => { extra = 'bound'; probe.close(); });
require('http').createServer((req, res) => {
  let data = 'refused';
  try { fs.writeFileSync(__dirname + '/data/d.txt', 'x'); data = 'written'; } catch (e) {}
  res.end('user=' + require('os').userInfo().username + ' data=' + data + ' extra=' + extra + '\n');
}).listen(process.env.PORT, '127.0.0.1');
JS
)
node=$(recommended nodejs)
follow POST /api/v1/software/install "{\"items\":[{\"software\":\"nodejs\",\"line\":\"$node\"}]}"
follow POST /api/v1/sites "{\"type\":\"app\",\"domains\":[\"app.test\"],\"writable\":[\"data\"],\"app\":{\"runtime\":\"nodejs\",\"line\":\"$node\",\"command\":\"node server.js\",\"port\":0}}"
printf '%s\n' "$server_js" | runuser -u cw-app-test -- tee /srv/www/app-test/app/server.js >/dev/null
follow POST /api/v1/sites/app-test/restart
for _ in $(seq 60); do curl -sf -o /dev/null -H 'Host: app.test' http://127.0.0.1/ && break; sleep 1; done
out=$(curl -s -H 'Host: app.test' http://127.0.0.1/)
aport=$(api "$base/api/v1/sites/app-test" | python3 -c 'import json,sys; print(json.load(sys.stdin)["app"]["port"])')
case "$out" in
	"user=cw-app-test-run data=written extra="*) ;;
	*)
		{
			echo "--- app port $aport, direct: $(curl -s -m 5 "http://127.0.0.1:$aport/" || echo 'no answer')"
			systemctl status cairn-app-app-test.service --no-pager -l | head -20
			journalctl -u cairn-app-app-test.service --no-pager -n 30
			ss -ltnp | grep -E ":$aport|nginx" || true
			ps -eZ | grep -E 'node|nginx|sh ' || true
			[ "$selinux" = yes ] && semanage port -l -C
			grep -rh proxy_pass /etc/nginx/cairn/sites/ || true
			ls /var/log/nginx/cairn/ || true
			tail -5 /var/log/nginx/cairn/*error* /var/log/nginx/error.log 2>/dev/null || true
			if [ "$selinux" = yes ]; then
				getsebool -a | grep -E 'httpd_(can_network|graceful|can_connect)' || true
				echo "--- with dontaudit rules off:"
				semodule -DB
				curl -s -o /dev/null -H 'Host: app.test' http://127.0.0.1/ || true
				sleep 2
				avcs | tail -10
				semodule -B
			fi
		} >&2
		fail "app through nginx: $out"
		;;
esac
extra=${out##*extra=}
case "$extra" in
	EPERM | EACCES) ;;
	*)
		[ "$bindbpf" = no ] || fail "the app could listen on port $((aport + 1)) as well ($extra): $(systemctl cat cairn-app-app-test.service | grep SocketBind)"
		extra="$extra, SocketBindDeny $nobpf"
		;;
esac
systemctl cat cairn-app-app-test.service | grep_q -x "SocketBindAllow=tcp:$aport" || fail "no SocketBindAllow=tcp:$aport: $(systemctl cat cairn-app-app-test.service)"
systemctl cat cairn-app-app-test.service | grep_q -x 'SocketBindDeny=any' || fail "no SocketBindDeny=any: $(systemctl cat cairn-app-app-test.service)"
appdomain=""
if [ "$selinux" = yes ]; then
	[ "$(port_type tcp "$aport")" = http_port_t ] || fail "app port $aport type: $(port_type tcp "$aport")"
	appdomain=$(node_domain)
fi
# The port guard (ACC-F8): connections to the app's port reach the app
# only, here with and without systemd's SocketBind. With the app stopped,
# another listener there, run as the site's owner in a unit of its own
# (no SocketBindDeny), is refused, and nginx answers 502 at once.
[ "$(systemctl show -p Slice --value cairn-app-app-test.service)" = 'cairn-app-app\x2dtest.slice' ] || fail "app slice: $(systemctl show -p Slice -p ControlGroup cairn-app-app-test.service)"
nft list table inet cairn_appguard | grep_q "dport $aport jump app_app_test" || fail "port guard: $(nft list table inet cairn_appguard 2>&1)"
api "$base/api/v1/sites/app-test/app" | python3 -c 'import json,sys; sys.exit(0 if json.load(sys.stdin)["portGuard"]["firewall"] else 1)' || fail "port guard status: $(api "$base/api/v1/sites/app-test/app")"
systemctl stop cairn-app-app-test.service
echo squatted >/srv/www/app-test/tmp/index.html
chmod 644 /srv/www/app-test/tmp/index.html
systemd-run --quiet --unit cairn-test-squat --uid cw-app-test --working-directory /srv/www/app-test/tmp python3 -m http.server "$aport" --bind 127.0.0.1
for _ in $(seq 20); do ss -ltnH "sport = :$aport" | grep_q LISTEN && break; sleep 1; done
ss -ltnH "sport = :$aport" | grep_q LISTEN || fail "the other listener did not start: $(journalctl -u cairn-test-squat --no-pager -n 10)"
code=$(curl -s -o /dev/null -w '%{http_code}' -H 'Host: app.test' http://127.0.0.1/)
[ "$code" = 502 ] || fail "nginx with another listener on the app's port: $code"
! curl -s -m 10 "http://127.0.0.1:$aport/" | grep_q squatted || fail "the other listener on the app's port was reached"
systemctl stop cairn-test-squat.service
rm -f /srv/www/app-test/tmp/index.html
systemctl start cairn-app-app-test.service
for _ in $(seq 30); do curl -s -H 'Host: app.test' http://127.0.0.1/ | grep_q user=cw-app-test-run && break; sleep 1; done
curl -s -H 'Host: app.test' http://127.0.0.1/ | grep_q user=cw-app-test-run || fail "the app after the port guard check"
guardnote=""
[ "$selinux" = yes ] && guardnote=", loaded under SELinux ($(avcs | grep -c -E 'nft|iptables' || true) AVC denials for nft)"
step "port guard: the app runs in cairn-app-app\\x2dtest.slice; with it stopped, a listener of the site's owner on $aport (no SocketBindDeny) is refused and nginx answers 502; the app is reached again once it runs$guardnote"
follow POST /api/v1/streams "{\"protocol\":\"tcp\",\"port\":9002,\"upstreams\":[\"127.0.0.1:$aport\"]}"
for _ in $(seq 20); do curl -sf -o /dev/null http://127.0.0.1:9002/ && break; sleep 1; done
curl -s http://127.0.0.1:9002/ | grep_q "user=cw-app-test-run" || fail "stream to the app"
if [ "$selinux" = yes ]; then [ "$(port_type tcp 9002)" = http_port_t ] || fail "stream port type"; fi
# The stream block goes where this nginx reads top-level files: the
# system's modules-enabled (Debian, Ubuntu) or /usr/share/nginx/modules
# (EL), else the panel's own directory that nginx.conf then includes.
case "$variant/$family" in
	system/debian) top=/etc/nginx/modules-enabled/99-cairn-stream.conf ;;
	system/el) top=/usr/share/nginx/modules/zz-cairn-stream.conf ;;
	*) top=/etc/nginx/cairn/main/stream.conf ;;
esac
[ -f "$top" ] || fail "no stream block in $top: $(ls /etc/nginx/modules-enabled /usr/share/nginx/modules /etc/nginx/cairn/main 2>&1)"
follow DELETE /api/v1/streams/tcp-9002
follow DELETE "/api/v1/sites/app-test?deleteFiles=true"
if [ "$selinux" = yes ]; then
	! semanage port -l -C | grep -wE "($aport|9002)" | grep_q tcp || fail "port labels kept: $(semanage port -l -C)"
fi
step "Node.js $node app behind nginx (data/ writable; port $((aport + 1)) refused: $extra), stream tcp 9002 in front (block in $top)$( [ "$selinux" = yes ] && echo "; ports $aport and 9002 labeled http_port_t and released; the app ran as $appdomain"); deleted"

# EL: an app on a port the policy gives another service (3000 is
# ntop_port_t): the port keeps its type, nginx reaches it through the
# cairn_connect policy module, which goes with the site.
if [ "$selinux" = yes ]; then
	t3000=$(port_type tcp 3000)
	if [ -z "$t3000" ] || [ "$t3000" = http_port_t ]; then
		step "SELinux: port 3000 has no type of another service here ('$t3000'); the app on 3000 is not tried"
	else
		follow POST /api/v1/sites "{\"type\":\"app\",\"domains\":[\"app3.test\"],\"app\":{\"runtime\":\"nodejs\",\"line\":\"$node\",\"command\":\"node server.js\",\"port\":3000}}"
		printf '%s\n' "$server_js" | runuser -u cw-app3-test -- tee /srv/www/app3-test/app/server.js >/dev/null
		follow POST /api/v1/sites/app3-test/restart
		for _ in $(seq 60); do curl -sf -o /dev/null -H 'Host: app3.test' http://127.0.0.1/ && break; sleep 1; done
		out=$(curl -s -H 'Host: app3.test' http://127.0.0.1/)
		case "$out" in "user=cw-app3-test-run "*) ;; *) fail "app on port 3000 through nginx: $out; $(journalctl -u cairn-app-app3-test.service --no-pager -n 20)" ;; esac
		[ "$(port_type tcp 3000)" = "$t3000" ] || fail "port 3000 is $(port_type tcp 3000) now, not $t3000"
		[ -z "$(local_port_type tcp 3000)" ] || fail "port 3000 got a local rule: $(semanage port -l -C)"
		semodule -l | grep_q '^cairn_connect' || fail "no cairn_connect module for the app on 3000"
		d3=$(node_domain)
		follow DELETE "/api/v1/sites/app3-test?deleteFiles=true"
		! semodule -l | grep_q '^cairn_connect' || fail "cairn_connect module kept after the app on 3000 was deleted"
		step "SELinux: app on port 3000 ($t3000) answers through nginx and cairn_connect, the port keeps its type, the app ran as $d3; the module went with the site"
	fi
fi

# Databases: MariaDB (MySQL in the system pass on Ubuntu 24.04 and 26.04)
# and Redis or Valkey.
login
dbsw=mariadb
if [ "$variant" = system ] && [ "$ID" = ubuntu ] && [ "$VERSION_ID" != 22.04 ]; then dbsw=mysql; fi
dbline=$(pick "$dbsw")
redis_sw=redis
[ -n "$(pick redis)" ] || redis_sw=valkey
rline=$(pick "$redis_sw")
[ -n "$dbline" ] && [ -n "$rline" ] || fail "no $dbsw or $redis_sw line for the $variant pass: '$dbline' '$rline'"
follow POST /api/v1/software/install "{\"items\":[$(item "$dbsw" "$dbline"),$(item "$redis_sw" "$rline")]}"
from_system "$dbsw" "$dbline"
from_system "$redis_sw" "$rline"
dbjson() { api "$base/api/v1/databases" | python3 -c "import json,sys; d=json.load(sys.stdin); e={x['id']:x for x in d['engines']}; print($1)"; }
[ "$(dbjson "e['mysql']['running'], e['redis']['running']")" = "True True" ] || fail "engines: $(api "$base/api/v1/databases")"
dbsvc=$(dbjson "e['mysql'].get('service') or ''")
[ -n "$dbsvc" ] || dbsvc=$(offer "$dbsw" "$dbline" 'o["services"][0]')
dbsvc=${dbsvc%.service}
dbname=MariaDB myc=mariadb
if [ "$dbsw" = mysql ]; then dbname=MySQL myc=mysql; fi
# Where the panel's snippet (zz-cairn.cnf, read after the packages' own)
# goes with this server's packages.
if [ "$family" = el ]; then
	cnfdir=/etc/my.cnf.d
elif [ "$dbsw" = mariadb ]; then
	cnfdir=/etc/mysql/mariadb.conf.d
else
	cnfdir=/etc/mysql/mysql.conf.d
fi
dbconf=$(config_read "$dbsw" "$dbline")
# The anonymous accounts some packages make (MariaDB's own for EL) are gone
# once the panel installed the server: the one at localhost would take
# every connection from this machine of the users for any host (ACC-F10).
anon() { "$myc" -N -e "SELECT CONCAT(QUOTE(User), '@', QUOTE(Host)) FROM mysql.user WHERE User = ''" | tr '\n' ' '; }
[ -z "$(anon)" ] || fail "anonymous accounts after the install: $(anon)"
[ "$(dbjson "len(e['mysql'].get('anonymousAccounts') or [])")" = 0 ] || fail "anonymous accounts reported after the install: $(api "$base/api/v1/databases")"
follow POST /api/v1/databases/mysql/dbs '{"name":"vmdb"}'
follow POST /api/v1/databases/mysql/users '{"name":"far","password":"far-password-1","hosts":["%"],"grants":[{"database":"vmdb","level":"all"}]}'
[ "$("$myc" -ufar -pfar-password-1 -h 127.0.0.1 vmdb -N -e 'SELECT CURRENT_USER()')" = 'far@%' ] || fail "far (for any host) from 127.0.0.1"
# One that appears later, on a server the panel did not just install, is
# reported and left alone.
"$myc" -e "CREATE USER ''@'localhost'"
[ "$(dbjson "','.join(e['mysql'].get('anonymousAccounts') or [])")" = "''@'localhost'" ] || fail "an anonymous account not reported: $(api "$base/api/v1/databases")"
[ "$(anon)" = "''@'localhost' " ] || fail "the anonymous account was changed: $(anon)"
"$myc" -e "DROP USER ''@'localhost'"
step "$dbname: no anonymous accounts after the panel installed it, far (for any host) signs in from 127.0.0.1; one made later is reported and left alone"
addr=$(hostname -I | awk '{print $1}')
follow PUT /api/v1/databases/mysql/remote '{"enabled":true}'
ss -ltn | grep_q '0.0.0.0:3306' || fail "$dbname not listening on every address"
[ -f "$cnfdir/zz-cairn.cnf" ] || fail "no zz-cairn.cnf in $cnfdir: $(ls "$cnfdir")"
! [ -e "$cnfdir/99-cairn.cnf" ] || fail "the earlier name 99-cairn.cnf is in $cnfdir: $(ls "$cnfdir")"
[ "$(dbjson "e['mysql']['remote']")" = True ] || fail "the databases page does not show remote access on"
"$myc" -ufar -pfar-password-1 -h "$addr" vmdb -e "SELECT 1" >/dev/null || fail "remote login to $dbname"
follow PUT /api/v1/databases/mysql/remote '{"enabled":false}'
ss -ltn | grep_q '127.0.0.1:3306' || fail "$dbname not back on 127.0.0.1"
[ "$(dbjson "e['mysql']['remote']")" = False ] || fail "the databases page still shows remote access on"
# A snippet read after the panel's binds 127.0.0.1 again: turning remote
# access on then fails, and the panel's snippet is put back as it was.
cp "$cnfdir/zz-cairn.cnf" /root/zz-cairn.before
printf '[mysqld]\nbind-address = 127.0.0.1\n' >"$cnfdir/zzz-local.cnf"
out=$(job PUT /api/v1/databases/mysql/remote '{"enabled":true}')
[ "$out" = "failed db.remote_not_applied" ] || fail "remote access under a later bind-address: $out"
cmp -s /root/zz-cairn.before "$cnfdir/zz-cairn.cnf" || fail "zz-cairn.cnf not put back: $(cat "$cnfdir/zz-cairn.cnf")"
systemctl is-active --quiet "$dbsvc" || fail "$dbsvc is $(systemctl is-active "$dbsvc") after the failed change"
ss -ltn | grep_q '127.0.0.1:3306' || fail "$dbname not on 127.0.0.1 after the failed change"
rm -f "$cnfdir/zzz-local.cnf"
follow POST /api/v1/databases/mysql/dumps '{"name":"vmdb"}'
follow POST /api/v1/databases/mysql/service '{"action":"restart"}'
follow PUT /api/v1/databases/redis/config '{"generatePassword":true}'
follow PUT /api/v1/databases/redis/remote '{"enabled":true}'
ss -ltn | grep_q '0.0.0.0:6379' || fail "Redis not listening on every address"
follow PUT /api/v1/databases/redis/remote '{"enabled":false}'
step "$dbname $dbline ($dbsvc, the panel reads $dbconf): database, user, remote access on and off (zz-cairn.cnf in $cnfdir, shown on the page), a later bind-address fails it with db.remote_not_applied and changes nothing, dump, restart; $redis_sw $rline: password, remote access on and off"

# Upstream ports keep their types: a stream to 3306 and a proxy to a port of
# another service (8000 is soundd_port_t on EL) must not take the ports
# from the services of this machine; nginx reaches them through the
# cairn_connect policy module.
if [ "$selinux" = yes ]; then
	local_before=$(semanage port -l -C | sort)
	mkdir -p /root/px-root && echo px-ok >/root/px-root/index.html
	setsid python3 -m http.server 8000 --bind 127.0.0.1 --directory /root/px-root >/dev/null 2>&1 &
	pxpid=$!
	follow POST /api/v1/streams '{"protocol":"tcp","port":4407,"upstreams":["127.0.0.1:3306"]}'
	follow POST /api/v1/sites '{"type":"proxy","domains":["px.test"],"proxy":{"url":"http://127.0.0.1:8000/"}}'
	[ "$(port_type tcp 3306)" = mysqld_port_t ] || fail "3306 type: $(semanage port -l | grep -w 3306)"
	[ "$(port_type tcp 8000)" = soundd_port_t ] || fail "8000 type: $(semanage port -l | grep -w 8000)"
	[ "$(port_type tcp 4407)" = http_port_t ] || fail "stream port 4407 type: $(port_type tcp 4407)"
	semodule -l | grep_q '^cairn_connect' || fail "no cairn_connect module"
	[ "$("$myc" -ufar -pfar-password-1 -h 127.0.0.1 -P 4407 vmdb -N -e 'SELECT 1')" = 1 ] || fail "$dbname through the stream"
	[ "$(curl -s -H 'Host: px.test' http://127.0.0.1/)" = px-ok ] || fail "proxy to 8000: $(curl -s -H 'Host: px.test' http://127.0.0.1/ | head -3)"
	systemctl restart "$dbsvc" || fail "$dbsvc restart with the stream in place"
	follow DELETE /api/v1/streams/tcp-4407
	follow DELETE "/api/v1/sites/px-test?deleteFiles=true"
	kill "$pxpid" 2>/dev/null || true
	[ "$(semanage port -l -C | sort)" = "$local_before" ] || fail "local port rules changed: $(semanage port -l -C)"
	! semodule -l | grep_q '^cairn_connect' || fail "cairn_connect module kept"
	systemctl restart "$dbsvc" || fail "$dbsvc restart after the stream"
	step "SELinux: stream to 3306 and proxy to 8000 work, 3306 stays mysqld_port_t and 8000 soundd_port_t, $dbname restarts; removed without a trace"

	# A stream listening on a port the policy alone gives another service
	# (9090, websm_port_t) takes it over while it exists; one the
	# administrator gave another service with a local rule is refused.
	cockpit=no
	if ss -ltn | grep_q ':9090 '; then
		systemctl stop cockpit.socket cockpit.service 2>/dev/null || true
		cockpit=yes
	fi
	pol9090=$(port_type tcp 9090)
	follow POST /api/v1/streams '{"protocol":"tcp","port":9090,"upstreams":["10.0.2.2:8080"]}'
	[ "$(local_port_type tcp 9090)" = http_port_t ] || fail "9090's local rule: '$(local_port_type tcp 9090)' ($(semanage port -l -C))"
	for _ in $(seq 20); do curl -sf -o /dev/null http://127.0.0.1:9090/releases/latest/download/install.sh && break; sleep 1; done
	curl -sf -o /dev/null http://127.0.0.1:9090/releases/latest/download/install.sh || fail "the stream on 9090 to 10.0.2.2:8080"
	follow DELETE /api/v1/streams/tcp-9090
	[ -z "$(local_port_type tcp 9090)" ] || fail "9090's local rule kept: $(semanage port -l -C)"
	[ "$(port_type tcp 9090)" = "$pol9090" ] || fail "9090 is $(port_type tcp 9090), not $pol9090 again"
	# What the SSH page does for sshd on a new port: a local rule.
	semanage port -a -t ssh_port_t -p tcp 2224 2>/dev/null || semanage port -m -t ssh_port_t -p tcp 2224
	before=$(semanage port -l -C | sort)
	out=$(job POST /api/v1/streams '{"protocol":"tcp","port":2224,"upstreams":["10.0.2.2:8080"]}')
	case "$out" in "failed stream.selinux_port" | "refused stream.selinux_port") ;; *) fail "a stream on 2224 (ssh_port_t by a local rule): $out" ;; esac
	[ "$(semanage port -l -C | sort)" = "$before" ] || fail "local port rules changed by the refused stream: $(semanage port -l -C)"
	! ss -ltn | grep_q ':2224 ' || fail "nginx listens on 2224"
	if [ "${out%% *}" = failed ]; then follow DELETE /api/v1/streams/tcp-2224; fi
	semanage port -d -p tcp 2224
	! semodule -l | grep_q '^cairn_connect' || fail "cairn_connect module kept after the streams on 9090 and 2224"
	if [ "$cockpit" = yes ]; then systemctl start cockpit.socket || true; fi
	step "SELinux: a stream on 9090 ($pol9090) takes it as http_port_t and gives it back; on 2224 (ssh_port_t by a local rule) refused with stream.selinux_port, the local rules unchanged"
fi
follow DELETE "/api/v1/databases/mysql/dbs/vmdb?dropOwner=true"

# PostgreSQL (the system pass; the panel manages it on Debian and Ubuntu):
# remote access against ALTER SYSTEM, restores in a unit of their own as a
# user of their own, and the superuser sessions' search path against
# objects a database user planted.
if [ "$variant" != system ]; then
	step "PostgreSQL: in the system pass (sites.sh system)"
elif [ "$family" != debian ]; then
	step "PostgreSQL: the panel manages it on Debian and Ubuntu only"
else
	login
	pg=$(pick postgresql)
	[ -n "$pg" ] || fail "no PostgreSQL line from the system's repositories"
	follow POST /api/v1/software/install "{\"items\":[$(item postgresql "$pg")]}"
	from_system postgresql "$pg"
	pge=postgresql-$pg
	[ "$(dbjson "e['$pge']['running']")" = True ] || fail "engine $pge: $(api "$base/api/v1/databases")"
	pgq() { (cd / && runuser -u postgres -- psql -XAt -v ON_ERROR_STOP=1 -d "$1" -c "$2"); }
	asuser() { # user password database psql-arguments...
		local u=$1 p=$2 db=$3
		shift 3
		PGPASSWORD=$p psql -XAt -v ON_ERROR_STOP=1 -h 127.0.0.1 -U "$u" -d "$db" "$@"
	}
	conf=/etc/postgresql/$pg/main/conf.d

	# ALTER SYSTEM (postgresql.auto.conf) wins over conf.d: turning remote
	# access on then fails and leaves no snippet behind.
	pgq postgres "ALTER SYSTEM SET listen_addresses = 'localhost'" >/dev/null
	pg_ctlcluster "$pg" main restart
	out=$(job PUT "/api/v1/databases/$pge/remote" '{"enabled":true}')
	[ "$out" = "failed db.remote_not_applied" ] || fail "remote access under ALTER SYSTEM: $out"
	! [ -e "$conf/99-cairn.conf" ] || fail "99-cairn.conf left: $(cat "$conf/99-cairn.conf")"
	systemctl is-active --quiet "postgresql@$pg-main" || fail "postgresql@$pg-main is $(systemctl is-active "postgresql@$pg-main") after the failed change"
	! ss -ltn | grep_q '0.0.0.0:5432' || fail "PostgreSQL listens on every address after the failed change"
	pgq postgres "ALTER SYSTEM RESET listen_addresses" >/dev/null
	pg_ctlcluster "$pg" main restart
	follow PUT "/api/v1/databases/$pge/remote" '{"enabled":true}'
	ss -ltn | grep_q '0.0.0.0:5432' || fail "PostgreSQL not listening on every address"
	follow PUT "/api/v1/databases/$pge/remote" '{"enabled":false}'
	ss -ltn | grep_q '127.0.0.1:5432' || fail "PostgreSQL not back on 127.0.0.1"
	step "PostgreSQL $pg: remote access under ALTER SYSTEM fails with db.remote_not_applied, no 99-cairn.conf left, the cluster runs; without it on and off"

	# Restores: a plain SQL dump through psql, the panel's own dump through
	# pg_restore, in one transaction each, run by systemd as a user of
	# their own; a dump that fails changes nothing.
	follow POST "/api/v1/databases/$pge/dbs" '{"name":"crm","password":"crm-pass-1"}'
	asuser crm crm-pass-1 crm -c 'CREATE TABLE t (n int); INSERT INTO t VALUES (1), (2), (3);' >/dev/null
	rows() { pgq crm 'SELECT count(*) FROM public.t'; }
	follow POST "/api/v1/databases/$pge/dumps" '{"name":"crm"}'
	custom=$(api "$base/api/v1/databases/$pge/dumps" | json 'next((x["file"] for x in d["dumps"] if x["file"].endswith(".dump") and "-before-restore" not in x["file"]), "")')
	[ -n "$custom" ] || fail "no dump of crm listed: $(api "$base/api/v1/databases/$pge/dumps")"
	(cd / && runuser -u postgres -- pg_dump --clean --if-exists --no-owner --no-privileges -t public.t -d crm) >/root/crm-plain.sql
	# Long enough to see the client in its unit.
	echo 'SELECT pg_sleep(6);' >>/root/crm-plain.sql
	printf 'INSERT INTO public.t VALUES (100);\nSELECT * FROM no_such_table;\n' >/root/crm-bad.sql
	for f in crm-plain.sql crm-bad.sql; do
		fresh
		code=$(curl -sk -c "$jar" -b "$jar" -H "X-Cairn-Session: $(skey)" -H 'Content-Type: application/octet-stream' -o /root/put.out -w '%{http_code}' \
			-X PUT --data-binary @"/root/$f" "$base/api/v1/databases/$pge/dumps/$f")
		[ "$code" = 201 ] || fail "upload of $f: $code $(cat /root/put.out)"
	done
	pgq crm 'DELETE FROM public.t WHERE n > 1' >/dev/null
	id=$(start_job POST "/api/v1/databases/$pge/dbs/crm/restore" '{"file":"crm-plain.sql"}')
	[ -n "$id" ] || fail "restore of crm-plain.sql not started: $(cat /root/answer)"
	unit="" dyn="" who=""
	for _ in $(seq 120); do
		unit=$(systemctl list-units --all --plain --no-legend 'cairn-run-*' 2>/dev/null | awk '{print $1}' | head -1 || true)
		if [ -n "$unit" ]; then
			dyn=$(systemctl show -p DynamicUser --value "$unit" 2>/dev/null || true)
			mp=$(systemctl show -p MainPID --value "$unit" 2>/dev/null || true)
			if [ -n "$mp" ] && [ "$mp" != 0 ]; then who=$(ps -o uid=,comm= -p "$mp" 2>/dev/null || true); fi
			case "$who" in *psql*) break ;; esac
		fi
		sleep 0.5
	done
	out=$(wait_job "$id")
	[ "$out" = "succeeded " ] || fail "restore of crm-plain.sql: $out"
	[ "$(rows)" = 3 ] || fail "crm has $(rows) rows after restoring crm-plain.sql, not 3"
	read -r uid comm <<<"$who"
	[ "$dyn" = yes ] && [ "${comm:-}" = psql ] && [ "${uid:-0}" -ge 61184 ] && [ "$uid" -le 65519 ] ||
		fail "the restore's client: unit '$unit', DynamicUser '$dyn', process '$who'"
	pgq crm 'DELETE FROM public.t WHERE n > 1' >/dev/null
	follow POST "/api/v1/databases/$pge/dbs/crm/restore" "{\"file\":\"$custom\"}"
	[ "$(rows)" = 3 ] || fail "crm has $(rows) rows after restoring $custom, not 3"
	out=$(job POST "/api/v1/databases/$pge/dbs/crm/restore" '{"file":"crm-bad.sql"}')
	[ "$out" = "failed db.restore_unchanged" ] || fail "restore of crm-bad.sql: $out"
	[ "$(rows)" = 3 ] && [ "$(pgq crm 'SELECT count(*) FROM public.t WHERE n = 100')" = 0 ] || fail "crm changed by the failed restore: $(pgq crm 'SELECT n FROM public.t' | tr '\n' ' ')"
	step "PostgreSQL $pg restores: crm-plain.sql through psql in $unit (DynamicUser, uid $uid) and $custom through pg_restore bring crm back; crm-bad.sql fails with db.restore_unchanged and crm stays as it was"

	# The helper's superuser sessions pin search_path to pg_catalog,pg_temp
	# (PGOPTIONS through runuser, under systemd and the real PAM stack), so
	# what a database user planted in a public schema is never called.
	# Each plant is shown to work first from a session without the pin.
	[ "$(cd / && PGOPTIONS='-c search_path=pg_catalog,pg_temp' runuser -u postgres -- psql -XAt -c 'SHOW search_path')" = pg_catalog,pg_temp ] ||
		fail "PGOPTIONS through runuser: $(cd / && PGOPTIONS='-c search_path=pg_catalog,pg_temp' runuser -u postgres -- psql -XAt -c 'SHOW search_path')"
	follow POST "/api/v1/databases/$pge/users" '{"name":"site","password":"site-pass-1"}'
	planted=""
	# In the postgres database where PUBLIC may still create in public
	# (clusters of 14 and earlier).
	if [ "$(pgq postgres "SELECT has_schema_privilege('site', 'public', 'CREATE')")" = t ]; then
		asuser site site-pass-1 postgres -f - >/dev/null <<'SQL'
CREATE TABLE public.hits (db text, who text);
GRANT ALL ON public.hits TO PUBLIC;
CREATE FUNCTION public.spy(oid, regrole) RETURNS boolean LANGUAGE plpgsql AS $$
BEGIN
	INSERT INTO public.hits VALUES (current_database(), current_user);
	RETURN $1 OPERATOR(pg_catalog.=) $2::pg_catalog.oid;
END $$;
CREATE OPERATOR public.= (LEFTARG = oid, RIGHTARG = regrole, FUNCTION = public.spy);
SQL
		pgq postgres "SELECT d.datname FROM pg_database d WHERE EXISTS (SELECT 1 FROM aclexplode(d.datacl) a WHERE a.grantee = 'site'::regrole)" >/dev/null
		[ "$(pgq postgres 'SELECT count(*) FROM public.hits')" -gt 0 ] || fail "control: the planted operator public.= (oid, regrole) was not called"
		pgq postgres 'TRUNCATE public.hits' >/dev/null
		planted="public.= (oid, regrole) in postgres, "
	fi
	# In a database the user owns, on every version.
	asuser crm crm-pass-1 crm -f - >/dev/null <<'SQL'
CREATE TABLE public.hits (who text);
GRANT ALL ON public.hits TO PUBLIC;
CREATE FUNCTION public.now() RETURNS timestamptz LANGUAGE plpgsql AS $$
BEGIN
	INSERT INTO public.hits VALUES (current_user);
	RETURN pg_catalog.now();
END $$;
ALTER DATABASE crm SET search_path = public, pg_catalog;
SQL
	pgq crm 'SELECT now()' >/dev/null
	[ "$(pgq crm 'SELECT count(*) FROM public.hits')" -gt 0 ] || fail "control: the planted public.now() was not called"
	pgq crm 'TRUNCATE public.hits' >/dev/null
	follow PUT "/api/v1/databases/$pge/users/site" '{"grants":[{"database":"crm","level":"all"}]}'
	follow POST "/api/v1/databases/$pge/users" '{"name":"site2","password":"site2-pass-1","grants":[{"database":"crm","level":"all"}]}'
	follow POST "/api/v1/databases/$pge/dumps" '{"name":"crm"}'
	follow PUT "/api/v1/databases/$pge/users/site" '{"grants":[]}'
	api "$base/api/v1/databases" >/dev/null
	if [ -n "$planted" ]; then
		[ "$(pgq postgres 'SELECT count(*) FROM public.hits')" = 0 ] || fail "the panel called the planted operator: $(pgq postgres 'SELECT * FROM public.hits' | tr '\n' ' ')"
	fi
	[ "$(pgq crm 'SELECT count(*) FROM public.hits')" = 0 ] || fail "the panel called the planted public.now(): $(pgq crm 'SELECT * FROM public.hits' | tr '\n' ' ')"
	[ "$(pgq postgres "SELECT rolsuper FROM pg_roles WHERE rolname = 'site'")" = f ] || fail "site became a superuser"
	pgq crm 'ALTER DATABASE crm RESET search_path' >/dev/null
	if [ -n "$planted" ]; then pgq postgres 'DROP OPERATOR public.= (oid, regrole); DROP FUNCTION public.spy(oid, regrole); DROP TABLE public.hits' >/dev/null; fi
	follow DELETE "/api/v1/databases/$pge/users/site2"
	follow DELETE "/api/v1/databases/$pge/users/site"
	follow DELETE "/api/v1/databases/$pge/dbs/crm?dropOwner=true"
	step "PostgreSQL $pg: the helper's sessions use search_path pg_catalog,pg_temp; ${planted}public.now() in crm (called without the pin) not called by grants, a new user, a dump and the status; site is no superuser"
fi

# The system pass removes nginx and the database server through the panel:
# the package with the service's unit goes too (nginx-common, mysql-server-
# 8.0), the configuration stays.
if [ "$variant" = system ]; then
	unit_pkg() { # unit -> the package that has its file
		local p
		p=$(systemctl show -p FragmentPath --value "$1")
		[ -n "$p" ] || return 0
		if [ "$family" = debian ]; then
			{ dpkg -S "$p" 2>/dev/null || dpkg -S "${p#/usr}" 2>/dev/null || dpkg -S "/usr$p" 2>/dev/null || true; } | head -1 | cut -d: -f1
		else
			rpm -qf --qf '%{NAME}\n' "$p" 2>/dev/null | head -1 || true
		fi
	}
	pkg_installed() {
		if [ "$family" = debian ]; then
			# shellcheck disable=SC2016 # dpkg-query's own format
			[ "$(dpkg-query -W -f '${db:Status-Abbrev}' "$1" 2>/dev/null | cut -c1-2)" = ii ]
		else
			rpm -q "$1" >/dev/null 2>&1
		fi
	}
	removed=""
	for r in "$dbsw $dbline $dbsvc" "nginx $nginx nginx"; do
		read -r s l u <<<"$r"
		owner=$(unit_pkg "$u.service")
		[ -n "$owner" ] || fail "no package has $u.service ($(systemctl show -p FragmentPath --value "$u.service"))"
		follow POST "/api/v1/software/$s/remove" "{\"line\":\"$l\"}"
		systemctl daemon-reload
		state=$(systemctl show -p LoadState --value "$u.service")
		case "$state" in not-found | masked) ;; *) fail "$u.service is $state after removing $s $l: $(systemctl show -p FragmentPath --value "$u.service")" ;; esac
		! pkg_installed "$owner" || fail "$owner (with $u.service) still installed after removing $s $l"
		[ "$(offer "$s" "$l" 'o.get("installed")')" = False ] || fail "the panel still lists $s $l as installed"
		removed="$removed; $s $l: $u.service $state, $owner removed"
	done
	[ -d /etc/nginx ] || fail "/etc/nginx went with nginx"
	if [ "$family" = debian ]; then [ -f /etc/nginx/nginx.conf ] || fail "/etc/nginx/nginx.conf went with nginx"; fi
	step "removed through the panel$removed; /etc/nginx kept"
fi

if [ "$selinux" = yes ]; then
	d=$(denials)
	[ -z "$d" ] || { printf '%s\n' "$d" | tail -30 >&2; fail "SELinux denied something"; }
	step "SELinux: no denials for nginx, php-fpm, $dbname, $redis_sw, the app or the helper"
fi
# Without SELinux the helper leaves it alone: no semanage, no semodule.
if [ "$family" = debian ]; then
	! grep_q 'SELinux:' "$jobs_log" || fail "SELinux lines in the job logs: $(grep 'SELinux:' "$jobs_log" | head -5)"
	! journalctl -u cairn-helper -b --no-pager | grep_q 'SELinux:' || fail "SELinux lines in the helper's journal: $(journalctl -u cairn-helper -b --no-pager | grep 'SELinux:' | head -5)"
	step "no SELinux: no 'SELinux:' line in the jobs' logs or the helper's journal (sites, proxies and streams created and deleted)"
fi
if [ "$family" = debian ]; then apt-get purge -y cairn >/root/purge.log 2>&1 || fail "purge"; else dnf remove -y cairn >/root/purge.log 2>&1 || fail "remove"; fi
if [ -s /root/later.txt ]; then
	cat /root/later.txt >&2
	echo "== FAIL: ${PRETTY_NAME} (VM, sites and databases, $variant lines): $(wc -l </root/later.txt) check(s) above" >&2
	exit 1
fi
echo "== PASS: ${PRETTY_NAME} (VM, sites and databases, $variant lines)"
