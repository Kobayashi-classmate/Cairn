#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
#
# The P1 acceptance, run as root inside the test VM (see run.sh) on every
# tier-1 distribution: deploy a PHP site and a Node.js project, issue their
# certificates (HTTP-01 and DNS-01 from Pebble, Let's Encrypt's test CA),
# extract a 7z archive into the PHP site (Debian and Ubuntu: unar),
# set up databases and a backup to an S3-compatible bucket and restore it,
# and change the firewall without losing SSH (run.sh logs in again after
# this script). Pebble, an authoritative DNS server for "test." (TSIG
# dynamic updates) and the bucket run in the QEMU container, 10.0.2.2 for
# the guest.
#
# Along the way: a session is refused on its cookie alone; an interrupted
# dpkg transaction is finished by the first installation (Debian and
# Ubuntu); the file manager on the real file system (name conflicts, the
# trash, a zip made on Windows, a move to another file system, downloads
# refused for local IPv6 addresses with a zone, one from the internet when
# the guest reaches it); the panel's own certificate, its fallbacks and
# `cairn reset-panel-cert`; restores in place and into another site with
# the sites' owners; configuration files saved with their mode, owner and
# SELinux label, a service that does not start again, and a file swapped
# for a link to /etc/shadow.
#
#   SCRIPT=accept.sh bash test/vm/run.sh <target>
set -euo pipefail
grep_q() { grep "$@" >/dev/null; }
R=http://10.0.2.2:8080/releases
H=10.0.2.2
. /etc/os-release
step() { printf '  - %s\n' "$*"; }
family=debian
case " $ID ${ID_LIKE:-} " in *" rhel "* | *" fedora "* | *" rocky "* | *" almalinux "*) family=el ;; esac
selinux=no
if command -v getenforce >/dev/null && [ "$(getenforce)" = Enforcing ]; then selinux=yes; fi
avcs() {
	{
		ausearch -m AVC,USER_AVC -ts boot 2>/dev/null
		journalctl -b _TRANSPORT=audit --no-pager 2>/dev/null
		journalctl -b -k --no-pager 2>/dev/null
	} | grep -E 'avc: +denied' | sort -u || true
}
fail() {
	printf 'FAIL: %s\n' "$*" >&2
	tail -40 /root/job.log >&2 2>/dev/null || true
	[ "$selinux" = yes ] && avcs | tail -20 >&2
	journalctl -u cairn-helper --no-pager -n 30 >&2 || true
	exit 1
}
export DEBIAN_FRONTEND=noninteractive
echo "== ${PRETTY_NAME} (VM, P1 acceptance; SELinux enforcing: $selinux)"

# Pebble's HTTPS names the host "pebble".
grep_q ' pebble$' /etc/hosts || echo "$H pebble" >>/etc/hosts
curl -fsSL "$R/latest/download/install.sh" -o /root/install.sh
sh /root/install.sh --mirror "$R" --lang zh-CN --yes >/root/install.log 2>&1 || fail "install.sh"
# DNS-01 checks the TXT record at the test zone's server.
printf '\n[acme]\nresolvers = ["%s:53"]\n' "$H" >>/etc/cairn/config.toml
systemctl restart cairn-web.service
systemctl stop cairn-helper.service 2>/dev/null || true
port=$(sed -n 's/^listen = "0.0.0.0:\([0-9]*\)"/\1/p' /etc/cairn/config.toml)
base="https://127.0.0.1:${port}"
for _ in $(seq 120); do curl -sk -o /dev/null "$base/api/v1/meta" && break; sleep 1; done
jar=/root/jar elevated=/root/elevated-at
# A fresh install hides the panel behind a secret entry path: a request
# without the cookie that path sets gets a plain 404 (enough for the loop
# above, which only waits for an answer). enter visits the path once for a
# jar, and again once the jar was removed for a new sign-in; without an
# entry it does nothing.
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
# A step-up lasts 10 minutes, and the software install alone can take
# longer: every call elevates again first once the last step-up is 8
# minutes old (kept in a file: calls run in command substitutions).
api() {
	if [ -s "$elevated" ] && [ $(($(date +%s) - $(cat "$elevated"))) -ge 480 ]; then elevate; fi
	req "$@"
}
json() { python3 -c "import json,sys; d=json.load(sys.stdin); print($1)"; }
pw=vm-test-password-1
token=$(grep -o 'token=[A-Za-z0-9_-]*' /root/install.log | head -1 | cut -d= -f2)
api -X POST "$base/api/v1/setup" -d "{\"token\":\"$token\",\"username\":\"admin\",\"password\":\"$pw\",\"locale\":\"zh-CN\"}" | keep_key | grep_q '"username":"admin"' || fail "setup"
login() {
	rm -f "$jar" "$elevated"
	req -X POST "$base/api/v1/auth/login" -d "{\"username\":\"admin\",\"password\":\"$pw\"}" | keep_key | grep_q '"username":"admin"' || fail "login"
	elevate
}
login
# The installer switched the firewall on (Chinese install log, so ask the
# panel rather than read it).
fw=$(api "$base/api/v1/firewall")
[ "$(printf '%s' "$fw" | json 'd["enabled"] and d["loaded"]')" = True ] || fail "the installer did not switch the firewall on: $fw"
# run_to_end method path [body]: starts a job and follows it to its end,
# whatever that is: sets job_id and job_state, the log in /root/job.log.
run_to_end() {
	local r offset=0
	r=$(api -X "$1" "$base$2" ${3:+-d "$3"})
	job_id=$(printf '%s' "$r" | json 'd.get("job",{}).get("id","")' 2>/dev/null) || job_id=""
	[ -n "$job_id" ] || fail "$1 $2 not started: $r"
	: >/root/job.log
	job_state=""
	for _ in $(seq 400); do
		r=$(api "$base/api/v1/jobs/$job_id/log?offset=$offset&wait=20")
		printf '%s' "$r" | json 'd["log"]' >>/root/job.log
		offset=$(printf '%s' "$r" | json 'd["offset"]')
		job_state=$(printf '%s' "$r" | json 'd["job"]["state"]')
		case "$job_state" in succeeded | failed | canceled | interrupted) break ;; esac
	done
}
follow() {
	run_to_end "$@"
	if [ "$job_state" != succeeded ]; then
		api "$base/api/v1/jobs/$job_id/log?offset=0" | json 'd["log"]' | tail -40 >&2 || true
		fail "$1 $2 ended $job_state: $(api "$base/api/v1/jobs/$job_id")"
	fi
}
# job_err [param]: the error code of the job run_to_end followed last, or
# that parameter of its error.
job_err() {
	api "$base/api/v1/jobs/$job_id" | python3 -c '
import json, sys
e = json.load(sys.stdin)["job"].get("error") or {}
print(e.get("params", {}).get(sys.argv[1], "") if len(sys.argv) > 1 else e.get("code", ""))' "$@"
}
# job_log: the log of that job from its start, its lines whole (the pieces
# follow reads may cut one).
job_log() { api "$base/api/v1/jobs/$job_id/log?offset=0" | json 'd["log"]'; }
# err_code: the error code of the answer on stdin ("" when there is none).
err_code() {
	python3 -c '
import json, sys
try:
    d = json.load(sys.stdin)
except ValueError:
    d = {}
print((d.get("error") or {}).get("code", "") if isinstance(d, dict) else "")'
}
# fattr path: mode, owner and SELinux label ("?" without SELinux).
# shellcheck disable=SC2012 # ls is what shows the label
# fattr PATH: mode, owners and SELinux type ("?" without SELinux). The
# SELinux user is left out: a file made from a root shell has
# unconfined_u, one the helper writes system_u, and the policy goes by the
# type alone.
fattr() { printf '%s %s' "$(stat -c '%a %U:%G' "$1")" "$(ls -Zd "$1" | awk '{n = split($1, c, ":"); print (n >= 3 ? c[3] : $1)}')"; }
# shellcheck disable=SC2012 # likewise
setype() { ls -Zd "$1" | awk '{print $1}' | cut -d: -f3; }
wait_web() {
	for _ in $(seq 120); do curl -sk -o /dev/null "$base/api/v1/meta" && return 0; sleep 1; done
	fail "the panel does not answer: $(journalctl -u cairn-web --no-pager -n 20)"
}
recommended() {
	api "$base/api/v1/software" | python3 -c '
import json, sys
d = json.load(sys.stdin)
r = [o["line"] for s in d["software"] if s["id"] == sys.argv[1] for o in s["offers"] if o["recommended"]]
print(r[0] if r else "")' "$1"
}
newest_cert() { api "$base/api/v1/certs" | json 'sorted(d["certs"], key=lambda c: c["createdAt"])[-1]["id"]'; }
step "installed (firewall on), first-run setup done, the ACME resolver points at the test zone"
# A session takes both halves: the cookie alone, or with a wrong key, is
# refused, and so is the cookie with the header that stands in for a key
# before sign-in (it only passes the CSRF check). The jar's entry cookie
# goes along, so that these reach the API's own check, not the entry's 404.
status_of() { enter; curl -sk -o /dev/null -w '%{http_code}' -b "$jar" "$@" || true; }
s=$(status_of "$base/api/v1/auth/me")
s="$s $(status_of -H 'X-Cairn-Session: not-the-session-key' "$base/api/v1/auth/me")"
s="$s $(status_of -H 'X-Cairn-Request: 1' -H 'Content-Type: application/json' -X POST --data-binary "{\"password\":\"$pw\"}" "$base/api/v1/auth/elevate")"
s="$s $(req -o /dev/null -w '%{http_code}' "$base/api/v1/auth/me")"
[ "$s" = "401 401 401 200" ] || fail "sessions: cookie alone, wrong key, cookie with X-Cairn-Request, cookie with the key answered $s (want 401 401 401 200)"
step "a session needs its key: the cookie alone, with a wrong key or with X-Cairn-Request is refused (401); with the key /auth/me answers 200"

# A dpkg transaction cut short (Debian and Ubuntu): a package whose
# configuration step waits while /root/acc-hold exists, its dpkg killed
# there. The software installation below is the panel's first transaction,
# which must finish that one first; so this comes right before it.
interrupted=no
if [ "$family" = debian ]; then
	rm -rf /root/slow && mkdir -p /root/slow/DEBIAN
	printf 'Package: cairn-acc-slow\nVersion: 1.0\nArchitecture: all\nMaintainer: Cairn tests <tests@example.invalid>\nDescription: acceptance test package\n Its configuration waits while /root/acc-hold exists.\n' >/root/slow/DEBIAN/control
	printf '#!/bin/sh\nwhile [ -e /root/acc-hold ]; do sleep 1; done\n' >/root/slow/DEBIAN/postinst
	chmod 755 /root/slow/DEBIAN/postinst
	dpkg-deb --root-owner-group --build /root/slow /root/slow.deb >/dev/null || fail "building the test package"
	# shellcheck disable=SC2016 # a dpkg-query format
	slow_state() { dpkg-query -W -f '${db:Status-Abbrev}' cairn-acc-slow 2>/dev/null | tr -d ' ' || true; }
	touch /root/acc-hold
	dpid=""
	for _ in 1 2 3 4 5; do
		dpkg -i /root/slow.deb >/root/slow.log 2>&1 &
		dpid=$!
		for _ in $(seq 120); do
			[ "$(slow_state)" = iF ] && break
			kill -0 "$dpid" 2>/dev/null || break
			sleep 1
		done
		[ "$(slow_state)" = iF ] && break
		# dpkg ended first: apt's daily run held the lock. Again.
		wait "$dpid" || true
		sleep 15
	done
	[ "$(slow_state)" = iF ] || fail "the test package did not stop half-configured: $(cat /root/slow.log)"
	kill -9 "$dpid" 2>/dev/null || true
	pkill -9 -f 'cairn-acc-slow[.]postinst' || true
	wait "$dpid" 2>/dev/null || true
	rm -f /root/acc-hold
	dpkg --audit | grep_q cairn-acc-slow || fail "dpkg --audit does not report the interrupted package: $(dpkg --audit)"
	interrupted=yes
else
	step "skipped on $ID: the interrupted transaction finished first is dpkg's (Debian and Ubuntu)"
fi

# Software for both sites and the databases, in one go.
php=$(recommended php) node=$(recommended nodejs)
redis_sw=redis
[ -n "$(recommended redis)" ] || redis_sw=valkey
items="{\"software\":\"nginx\",\"line\":\"$(recommended nginx)\"},{\"software\":\"php\",\"line\":\"$php\"},{\"software\":\"nodejs\",\"line\":\"$node\"}"
items="$items,{\"software\":\"mariadb\",\"line\":\"$(recommended mariadb)\"},{\"software\":\"$redis_sw\",\"line\":\"$(recommended $redis_sw)\"}"
pg=""
if [ "$family" = debian ]; then
	pg=$(recommended postgresql)
	items="$items,{\"software\":\"postgresql\",\"line\":\"$pg\"}"
fi
follow POST /api/v1/software/install "{\"items\":[$items]}"
if [ "$interrupted" = yes ]; then
	# What dpkg --audit said, then the repair, then the installation.
	job_log >/root/install-job.log
	python3 - /root/install-job.log <<'PY' || fail "the installation did not finish the interrupted transaction first: $(head -40 /root/install-job.log); dpkg.log: $(grep cairn-acc-slow /var/log/dpkg.log | tail -5)"
import sys
lines = open(sys.argv[1]).read().splitlines()
def at(what, start):
    for i in range(start, len(lines)):
        if what(lines[i]):
            return i
    sys.exit("no line after line %d" % start)
a = at(lambda l: l.startswith("An earlier package manager transaction did not finish:"), 0)
at(lambda l: "cairn-acc-slow" in l, a + 1)
b = at(lambda l: l.strip() == "$ dpkg --configure -a", a + 1)
at(lambda l: l.startswith("$ apt-get ") and " install " in l + " ", b + 1)
PY
	[ -z "$(dpkg --audit)" ] || fail "dpkg --audit after the installation: $(dpkg --audit)"
	[ "$(slow_state)" = ii ] || fail "the interrupted package is $(slow_state), not configured"
	dpkg --purge cairn-acc-slow >/dev/null
	step "an interrupted dpkg transaction: the installation logged what dpkg --audit said, ran dpkg --configure -a, then installed; dpkg --audit is empty"
fi
step "installed through the panel: nginx, PHP $php, Node.js $node, MariaDB, $redis_sw${pg:+, PostgreSQL $pg}"

# The custom CA: Pebble, whose HTTPS is signed by its test root.
root=$(python3 -c 'import json; print(json.dumps(open("/tmp/minica.pem").read()))')
r=$(api -X PUT "$base/api/v1/certs/settings" -d "{\"email\":\"\",\"defaultCa\":\"custom\",\"cas\":{\"custom\":{\"directory\":\"https://pebble:14000/dir\",\"rootPem\":$root}}}")
printf '%s' "$r" | grep_q '"ready":true' || fail "CA settings: $r"
curl -sk https://pebble:15000/roots/0 >/root/pebble-root.pem
curl -sk https://pebble:15000/intermediates/0 >>/root/pebble-root.pem
acct=$(api -X POST "$base/api/v1/dns/accounts" -d "{\"name\":\"bind\",\"provider\":\"rfc2136\",\"fields\":{\"server\":\"$H:53\",\"key_name\":\"cairn.\",\"key\":\"$TSIG_SECRET\",\"key_alg\":\"hmac-sha256\"}}" | json 'd["id"]')

# A PHP site with HTTP-01 (Pebble connects to port 80 through the
# firewall) and HTTPS.
follow POST /api/v1/sites "{\"type\":\"php\",\"domains\":[\"site.test\",\"www.site.test\"],\"php\":\"$php\",\"writable\":[\"uploads\"]}"
runuser -u cw-site-test -- tee /srv/www/site-test/app/index.php >/dev/null <<'PHP'
<?php
$up = @file_put_contents(__DIR__ . '/uploads/x.txt', 'x') !== false ? 'yes' : 'no';
echo "php site, uploads=$up";
PHP
follow POST /api/v1/certs '{"domains":["site.test","www.site.test"],"challenge":"http-01"}'
site_cert=$(newest_cert)
api "$base/api/v1/certs/$site_cert" | json 'd["issuer"]' | grep_q -i pebble || fail "issuer: $(api "$base/api/v1/certs/$site_cert")"
follow PUT /api/v1/sites/site-test "{\"type\":\"php\",\"domains\":[\"site.test\",\"www.site.test\"],\"php\":\"$php\",\"writable\":[\"uploads\"],\"tls\":{\"cert\":\"$site_cert\",\"redirect\":true}}"
out=$(curl -s --cacert /root/pebble-root.pem --resolve site.test:443:127.0.0.1 https://site.test/)
[ "$out" = "php site, uploads=yes" ] || fail "PHP over HTTPS: $out"
step "PHP site site.test: certificate from Pebble over HTTP-01, HTTPS verified against Pebble's root, uploads/ writable"

# A 7z archive extracted through the panel: unar (installed through the
# panel) runs in a transient unit of its own, and what it made goes to the
# site's owner. The names are ones systemd would expand in a unit file.
# unar is not in the EL systems' own repositories.
if [ "$family" = debian ]; then
	follow POST /api/v1/software/install "{\"items\":[{\"software\":\"unar\",\"line\":\"$(recommended unar)\"}]}"
	apt-get install -y -qq p7zip-full >/dev/null 2>&1 || apt-get install -y -qq 7zip >/dev/null 2>&1 || fail "no 7z tool to make the archive"
	# shellcheck disable=SC2016 # literal names
	name='%h-${HOME}' archive='seven-%h-${HOME}.7z'
	rm -rf /root/seven /root/seven.7z && mkdir -p /root/seven/inner && echo seven >"/root/seven/inner/$name"
	(cd /root && { 7z a -bd -y seven.7z seven >/dev/null 2>&1 || 7zz a -bd -y seven.7z seven >/dev/null; }) || fail "making the 7z archive"
	install -o cw-site-test -g "$(stat -c %G /srv/www/site-test/app)" -m 0640 /root/seven.7z "/srv/www/site-test/app/$archive"
	follow POST /api/v1/files/extract "{\"root\":\"sites\",\"path\":\"site-test/app/$archive\",\"dest\":\"site-test/app\"}"
	f="/srv/www/site-test/app/seven/inner/$name"
	[ "$(cat "$f" 2>/dev/null)" = seven ] || fail "7z: $(find /srv/www/site-test/app/seven 2>&1 | head -10)"
	[ "$(stat -c %U:%G "$f")" = "$(stat -c %U:%G /srv/www/site-test/app)" ] && [ "$(stat -c %U "$f")" = cw-site-test ] ||
		fail "7z: extracted as $(stat -c %U:%G "$f"), the site directory is $(stat -c %U:%G /srv/www/site-test/app)"
	[ -z "$(ls -A /var/lib/cairn-unpack)" ] || fail "7z: scratch left: $(ls -A /var/lib/cairn-unpack)"
	step "7z through unar $(recommended unar) in its own unit: extracted for the site owner; archive and entry names with %h and \${HOME} taken as they are"
fi

# The file manager on this system's own file system (XFS on EL, ext4
# elsewhere; the container suite only sees overlayfs and tmpfs), in acc/
# of the PHP site, made by its owner. Here, before the backup below, which
# then holds acc/ too.
sd=/srv/www/site-test acc=/srv/www/site-test/app/acc
grp=$(stat -c %G "$sd/app")
fs_type=$(stat -f -c %T "$sd/app")
as_owner() { runuser -u cw-site-test -- "$@"; }
# shellcheck disable=SC2016 # the shell given the paths expands them
as_owner sh -c 'mkdir -p "$1/src/d" "$1/dst/d" && echo a >"$1/a.txt" && echo b >"$1/b.txt" &&
	echo new >"$1/src/d/marker" && echo old >"$1/dst/d/marker" && echo zip >"$1/taken.zip"' sh "$acc"
# A name that is taken: renaming onto it, and compressing onto it, fail
# with file.exists and leave both alone; a free name works.
r=$(api -X POST "$base/api/v1/files/rename" -d '{"root":"sites","path":"site-test/app/acc/a.txt","name":"b.txt"}')
[ "$(printf '%s' "$r" | err_code)" = file.exists ] || fail "rename onto an existing name: $r"
[ "$(cat "$acc/a.txt") $(cat "$acc/b.txt")" = "a b" ] || fail "rename onto an existing name changed the files"
r=$(api -X POST "$base/api/v1/files/rename" -d '{"root":"sites","path":"site-test/app/acc/a.txt","name":"c.txt"}')
[ "$(cat "$acc/c.txt" 2>/dev/null)" = a ] && [ ! -e "$acc/a.txt" ] || fail "rename to a free name: $r"
run_to_end POST /api/v1/files/compress '{"root":"sites","dir":"site-test/app/acc","names":["b.txt"],"format":"zip","name":"taken.zip"}'
[ "$job_state" = failed ] && [ "$(job_err)" = file.exists ] || fail "compress onto an existing name: $job_state $(job_err)"
[ "$(cat "$acc/taken.zip")" = zip ] || fail "compress onto an existing name replaced it"
follow POST /api/v1/files/compress '{"root":"sites","dir":"site-test/app/acc","names":["b.txt","c.txt"],"format":"zip","name":"made.zip"}'
python3 -c 'import sys, zipfile; n = sorted(zipfile.ZipFile(sys.argv[1]).namelist()); assert n == ["b.txt", "c.txt"], n' "$acc/made.zip" || fail "made.zip"
[ "$(stat -c %U:%G "$acc/made.zip")" = "cw-site-test:$grp" ] || fail "made.zip is $(stat -c %U:%G "$acc/made.zip")"
[ -z "$(find "$acc" -maxdepth 1 -name '.cairn-*')" ] || fail "temporary files left: $(find "$acc" -maxdepth 1 -name '.cairn-*')"
# Copying a directory onto one of the same name: refused, then with
# "replace" done, the one that was there in the trash, and back from it.
run_to_end POST /api/v1/files/copy '{"root":"sites","paths":["site-test/app/acc/src/d"],"dest":"site-test/app/acc/dst"}'
[ "$job_state" = failed ] && [ "$(job_err)" = file.exists ] || fail "copy onto an existing directory: $job_state $(job_err)"
[ "$(cat "$acc/dst/d/marker")" = old ] || fail "copy onto an existing directory without replacing changed it"
trash_ids() { api "$base/api/v1/files/trash?root=sites" | python3 -c 'import json, sys; print(" ".join(e["id"] for e in json.load(sys.stdin)["entries"] if e["path"] == sys.argv[1]))' "$1"; }
[ -z "$(trash_ids site-test/app/acc/dst/d)" ] || fail "the trash already holds site-test/app/acc/dst/d"
follow POST /api/v1/files/copy '{"root":"sites","paths":["site-test/app/acc/src/d"],"dest":"site-test/app/acc/dst","overwrite":true}'
[ "$(cat "$acc/dst/d/marker") $(cat "$acc/src/d/marker")" = "new new" ] || fail "copy with replace: $(cat "$acc/dst/d/marker")"
tid=$(trash_ids site-test/app/acc/dst/d)
[ "$(printf '%s' "$tid" | wc -w)" = 1 ] || fail "the trash after replacing: $(api "$base/api/v1/files/trash?root=sites")"
follow POST /api/v1/files/trash/restore "{\"root\":\"sites\",\"ids\":[\"$tid\"],\"overwrite\":true}"
[ "$(cat "$acc/dst/d/marker")" = old ] || fail "restored from the trash: $(cat "$acc/dst/d/marker")"
[ "$(stat -c %U:%G "$acc/dst/d/marker")" = "cw-site-test:$grp" ] || fail "restored from the trash as $(stat -c %U:%G "$acc/dst/d/marker")"
step "files on $fs_type: rename and compress onto a taken name fail with file.exists, free names work; a directory copied over one (replace) puts that one in the trash, and it comes back"

# A zip made on Windows (MS-DOS attributes, which read as writable by
# everyone) extracts without the group's and others' write permission; a
# Unix entry keeps its execute bits.
python3 - /root/win.zip <<'PY' || fail "making the zip"
import sys, zipfile
z = zipfile.ZipFile(sys.argv[1], "w")
def add(name, data, system, attr):
    i = zipfile.ZipInfo(name)
    i.create_system, i.external_attr = system, attr
    z.writestr(i, data)
add("win/", "", 0, 0x10)                              # a directory, MS-DOS
add("win/f.txt", "x", 0, 0x20 | 0o777 << 16)          # a file, MS-DOS
add("win/run.sh", "#!/bin/sh\n", 3, 0o100775 << 16)  # Unix, group-writable
z.close()
PY
install -o cw-site-test -g "$grp" -m 0640 /root/win.zip "$acc/win.zip"
follow POST /api/v1/files/extract '{"root":"sites","path":"site-test/app/acc/win.zip","dest":"site-test/app/acc"}'
m=$(stat -c '%a %U' "$acc/win" "$acc/win/f.txt" "$acc/win/run.sh" | tr '\n' ' ')
[ "$m" = "755 cw-site-test 644 cw-site-test 755 cw-site-test " ] || fail "extracted the zip made on Windows as $m (want 755, 644, 755, all cw-site-test)"
step "a zip made on Windows: its directory extracted 755, its file 644 (group and others' write dropped), a Unix 775 entry 755"

# A move to another file system (a tmpfs in the site): a directory with a
# FIFO in it, which is not copied, stays whole where it was and the move
# reports file.move_incomplete; one without moves and is gone from there.
xdev="$sd/app/xdev"
# shellcheck disable=SC2016 # the shell given the paths expands them
as_owner sh -c 'mkdir -p "$1/mv1/sub" "$1/mv2/sub" "$2" && echo one >"$1/mv1/sub/f" && mkfifo "$1/mv1/p" &&
	echo two >"$1/mv2/sub/f"' sh "$acc" "$xdev"
mount -t tmpfs -o "size=16m,mode=$(stat -c %a "$sd/app"),uid=$(id -u cw-site-test),gid=$(stat -c %g "$sd/app")" tmpfs "$xdev" || fail "mounting a tmpfs on $xdev"
run_to_end POST /api/v1/files/move '{"root":"sites","paths":["site-test/app/acc/mv1"],"dest":"site-test/app/xdev"}'
[ "$job_state" = failed ] && [ "$(job_err)" = file.move_incomplete ] || fail "moving a directory with a FIFO: $job_state $(job_err)"
src=$(cd "$acc" && find mv1 | LC_ALL=C sort | tr '\n' ' ') dst=$(cd "$xdev" && find mv1 | LC_ALL=C sort | tr '\n' ' ')
[ "$src" = "mv1 mv1/p mv1/sub mv1/sub/f " ] && [ -p "$acc/mv1/p" ] && [ "$(cat "$acc/mv1/sub/f")" = one ] ||
	fail "the source after the incomplete move: $src"
[ "$dst" = "mv1 mv1/sub mv1/sub/f " ] || fail "the copy after the incomplete move: $dst"
follow POST /api/v1/files/move '{"root":"sites","paths":["site-test/app/acc/mv2"],"dest":"site-test/app/xdev"}'
[ ! -e "$acc/mv2" ] && [ "$(cat "$xdev/mv2/sub/f")" = two ] || fail "moving a directory to the tmpfs: $(find "$acc/mv2" "$xdev/mv2" 2>&1 | head)"
[ "$(stat -c %U "$xdev/mv2/sub/f")" = cw-site-test ] || fail "moved as $(stat -c %U:%G "$xdev/mv2/sub/f")"
{ umount "$xdev" && rmdir "$xdev" && rm -rf "$acc/mv1"; } || fail "unmounting $xdev"
step "a move to another file system (tmpfs): with a FIFO inside, file.move_incomplete, the source whole and the rest copied; without, moved and gone from $fs_type"

# "Download from a URL" never connects to this host: not through an IPv6
# literal with a zone either ([::%25<interface>] reaches ::1). A server
# that listens on ::1 only is not asked.
if ip -6 addr show dev lo 2>/dev/null | grep_q 'inet6 ::1'; then
	ifc=$(ip -o route show default 2>/dev/null | sed -n 's/.* dev \([^ ]*\).*/\1/p' | head -1)
	mkdir -p /root/acc-www && echo local-only >/root/acc-www/probe.txt
	python3 -u -m http.server 8099 --bind ::1 --directory /root/acc-www >/root/acc-http.log 2>&1 &
	hpid=$!
	for _ in $(seq 30); do curl -gsf -o /dev/null 'http://[::1]:8099/probe.txt' && break; sleep 1; done
	asked() { grep -c 'GET /probe.txt' /root/acc-http.log || true; }
	n0=$(asked)
	[ "$n0" -ge 1 ] || fail "the test server on [::1]:8099 does not answer: $(cat /root/acc-http.log)"
	for u in "http://[::%25${ifc:-lo}]:8099/probe.txt" 'http://[::1%25lo]:8099/probe.txt'; do
		run_to_end POST /api/v1/files/fetch "{\"root\":\"sites\",\"dir\":\"site-test/app/acc\",\"url\":\"$u\",\"name\":\"zoned.txt\"}"
		d=$(job_err detail)
		[ "$job_state" = failed ] && [ "$(job_err)" = file.fetch_failed ] || fail "download from $u: $job_state $(job_err): $d"
		case "$d" in *"is not allowed"*) ;; *) fail "download from $u failed, but not as refused: $d" ;; esac
		[ ! -e "$acc/zoned.txt" ] || fail "download from $u wrote $acc/zoned.txt"
	done
	n1=$(asked)
	kill "$hpid" 2>/dev/null || true
	[ "$n1" = "$n0" ] || fail "the local-only server was asked $((n1 - n0)) times by the panel: $(cat /root/acc-http.log)"
	step "download from a URL refused for [::%25${ifc:-lo}] and [::1%25lo] (\"connecting to ... is not allowed\"); the server on ::1 was not asked"
else
	step "skipped: no IPv6 loopback address here, so no zone address to refuse"
fi

# Download from a URL that works: a small file from the internet (the
# guest reaches it, as its packages come from there), checked against the
# same file fetched directly, and the site owner's. Skipped when nothing
# answers.
# global HOST: whether every address HOST resolves to here is a public one.
# A resolver that answers with addresses of its own (a proxy's "fake IP"
# range such as 198.18.0.0/15) leaves the panel nothing it may connect to.
global() {
	getent ahosts "$1" | awk '{print $1}' | sort -u | python3 -c '
import ipaddress, sys
a = [ipaddress.ip_address(x.strip()) for x in sys.stdin if x.strip()]
sys.exit(0 if a and all(x.is_global for x in a) else 1)'
}
pub="" local_dns=""
for u in https://nginx.org/keys/nginx_signing.key https://deb.debian.org/debian/README; do
	h=${u#https://} h=${h%%/*}
	if ! global "$h"; then
		local_dns="$h -> $(getent ahosts "$h" | awk '{print $1}' | sort -u | tr '\n' ' ')"
		continue
	fi
	if curl -fsSL --max-time 30 -o /root/acc-public "$u" && [ -s /root/acc-public ]; then pub=$u; break; fi
done
if [ -z "$pub" ] && [ -n "$local_dns" ]; then
	step "skipped: this network resolves public names to non-public addresses ($local_dns), which the panel refuses to fetch from"
elif [ -n "$pub" ]; then
	follow POST /api/v1/files/fetch "{\"root\":\"sites\",\"dir\":\"site-test/app/acc\",\"url\":\"$pub\",\"name\":\"public.txt\"}"
	[ "$(sha256sum <"$acc/public.txt")" = "$(sha256sum </root/acc-public)" ] || fail "the downloaded $pub differs from the one fetched directly"
	[ "$(stat -c %U:%G "$acc/public.txt")" = "cw-site-test:$grp" ] || fail "downloaded as $(stat -c %U:%G "$acc/public.txt")"
	step "download from $pub: the same bytes as fetched directly, the site owner's"
else
	step "skipped: the guest does not reach the internet, so nothing to download from it"
fi

# A Node.js project with DNS-01 (RFC 2136 to the test zone) and HTTPS.
follow POST /api/v1/sites "{\"type\":\"app\",\"domains\":[\"app.test\"],\"writable\":[\"data\"],\"app\":{\"runtime\":\"nodejs\",\"line\":\"$node\",\"command\":\"node server.js\",\"port\":0}}"
runuser -u cw-app-test -- tee /srv/www/app-test/app/server.js >/dev/null <<'JS'
require('http').createServer((req, res) => res.end('node app, ' + process.version + '\n')).listen(process.env.PORT, '127.0.0.1');
JS
follow POST /api/v1/sites/app-test/restart
follow POST /api/v1/certs "{\"domains\":[\"app.test\"],\"challenge\":\"dns-01\",\"dnsAccount\":\"$acct\"}"
app_cert=$(newest_cert)
follow PUT /api/v1/sites/app-test "{\"type\":\"app\",\"domains\":[\"app.test\"],\"writable\":[\"data\"],\"app\":{\"runtime\":\"nodejs\",\"line\":\"$node\",\"command\":\"node server.js\",\"port\":0},\"tls\":{\"cert\":\"$app_cert\",\"redirect\":true}}"
for _ in $(seq 60); do curl -sf -o /dev/null --cacert /root/pebble-root.pem --resolve app.test:443:127.0.0.1 https://app.test/ && break; sleep 1; done
out=$(curl -s --cacert /root/pebble-root.pem --resolve app.test:443:127.0.0.1 https://app.test/)
printf '%s' "$out" | grep_q "^node app, v$node\." || fail "Node.js over HTTPS: $out"
step "Node.js project app.test: certificate over DNS-01 (TXT through RFC 2136), HTTPS verified"

# The panel's own certificate, after the sites' ones: the self-signed one
# names the host and nothing else; an uploaded P-256 certificate set for
# the panel; a deployed file that does not load, then a self-signed pair
# that does not load, each with cairn-web restarted (it starts either way);
# an Ed25519 certificate refused; `cairn reset-panel-cert`, with the helper
# and without; a new self-signed certificate named from the console and
# from the panel, its name kept when the pair is made anew on its own. It
# ends where it began, on the self-signed certificate.
tls=/var/lib/cairn/tls
served() { timeout 30 openssl s_client -connect "127.0.0.1:$port" </dev/null 2>/dev/null | openssl x509 -noout -subject 2>/dev/null || true; }
# SHA-256 fingerprints, "AB:CD:..." (openssl's "... Fingerprint=" cut off):
# of the certificate the panel serves, and of a certificate file.
served_fp() { timeout 30 openssl s_client -connect "127.0.0.1:$port" </dev/null 2>/dev/null | openssl x509 -noout -fingerprint -sha256 2>/dev/null | sed 's/^[^=]*=//' || true; }
file_fp() { openssl x509 -noout -fingerprint -sha256 -in "$1" 2>/dev/null | sed 's/^[^=]*=//' || true; }
# self_served: the panel serves its self-signed certificate, the one in
# cert.pem. Nothing in that certificate names the panel, so it is told by
# its fingerprint.
self_served() {
	local f
	f=$(served_fp)
	[ -n "$f" ] && [ "$f" = "$(file_fp "$tls/cert.pem")" ]
}
# subject_of FILE: the certificate's subject, "CN=..." (RFC 2253).
subject_of() { openssl x509 -noout -subject -nameopt RFC2253 -in "$1" 2>/dev/null | sed 's/^subject= *//'; }
host=$(hostname)
self_served || fail "the panel does not serve its self-signed certificate $tls/cert.pem: $(served)"
[ "$(subject_of "$tls/cert.pem")" = "CN=$host" ] || fail "the self-signed certificate's subject: $(subject_of "$tls/cert.pem")"
[ "$(openssl x509 -noout -issuer -nameopt RFC2253 -in "$tls/cert.pem" | sed 's/^issuer= *//')" = "CN=$host" ] ||
	fail "the self-signed certificate's issuer: $(openssl x509 -noout -issuer -in "$tls/cert.pem")"
# Anywhere in it (the host name aside, should it be called so).
openssl x509 -noout -text -in "$tls/cert.pem" | sed "s/$host//g" | grep_q -i cairn &&
	fail "the self-signed certificate names Cairn: $(openssl x509 -noout -text -in "$tls/cert.pem")"
step "the self-signed certificate is served and names nothing but the host: subject and issuer CN=$host"
upload_body() { python3 -c 'import json, sys; print(json.dumps({"name": sys.argv[1], "certPem": open(sys.argv[2]).read(), "keyPem": open(sys.argv[3]).read()}))' "$@"; }
restart_web() {
	systemctl restart cairn-web.service || fail "cairn-web does not start again: $(journalctl -u cairn-web --no-pager -n 20)"
	wait_web
	systemctl is-active --quiet cairn-web.service || fail "cairn-web is not running: $(journalctl -u cairn-web --no-pager -n 20)"
}
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 30 -subj '/O=Cairn acceptance/CN=panel.test' \
	-addext 'subjectAltName=DNS:panel.test' -keyout /root/p256.key -out /root/p256.crt 2>/dev/null || fail "making the P-256 certificate"
follow POST /api/v1/certs/upload "$(upload_body acc-panel /root/p256.crt /root/p256.key)"
pc=$(api "$base/api/v1/certs" | json '[c["id"] for c in d["certs"] if c["name"] == "acc-panel"][0]') || fail "the uploaded certificate: $(api "$base/api/v1/certs")"
follow PUT /api/v1/certs/panel "{\"id\":\"$pc\"}"
[ "$(find "$tls" -mindepth 1 -maxdepth 1 -printf '%f\n' | LC_ALL=C sort | tr '\n' ' ')" = "cert.pem key.pem panel.pem " ] || fail "$tls holds $(ls -lA "$tls")"
[ "$(stat -c '%A %U %G' "$tls/panel.pem")" = "-rw------- cairn cairn" ] || fail "panel.pem: $(stat -c '%A %U %G' "$tls/panel.pem")"
served | grep_q 'Cairn acceptance' || fail "the panel serves $(served), not the uploaded certificate"
[ "$(api "$base/api/v1/certs" | json 'd["panel"]')" = "$pc" ] || fail "the certificates page: $(api "$base/api/v1/certs" | json 'd["panel"]')"
since=$(date '+%Y-%m-%d %H:%M:%S')
echo junk >"$tls/panel.pem"
restart_web
self_served || fail "with a broken panel.pem the panel serves $(served)"
journalctl -u cairn-web --since "$since" --no-pager | grep_q "panel.s certificate does not load" ||
	fail "no word of the broken panel.pem: $(journalctl -u cairn-web --since "$since" --no-pager | tail -10)"
fp0=$(openssl x509 -noout -fingerprint -sha256 -in "$tls/cert.pem")
since=$(date '+%Y-%m-%d %H:%M:%S')
: >"$tls/key.pem"
rm -f "$tls/panel.pem"
restart_web
[ -s "$tls/key.pem" ] && [ "$(openssl x509 -noout -fingerprint -sha256 -in "$tls/cert.pem")" != "$fp0" ] ||
	fail "no new self-signed pair: $(ls -l "$tls")"
[ "$(stat -c %U "$tls/cert.pem") $(stat -c %U "$tls/key.pem")" = "cairn cairn" ] || fail "the new self-signed pair: $(ls -l "$tls")"
self_served || fail "after an empty key.pem the panel serves $(served)"
[ "$(subject_of "$tls/cert.pem")" = "CN=$host" ] || fail "the new self-signed pair's subject: $(subject_of "$tls/cert.pem")"
journalctl -u cairn-web --since "$since" --no-pager | grep_q "self-signed certificate does not load" ||
	fail "no word of the broken self-signed pair: $(journalctl -u cairn-web --since "$since" --no-pager | tail -10)"
step "panel certificate: an uploaded P-256 one served from $tls/panel.pem (-rw------- cairn); a broken panel.pem and then an empty key.pem leave cairn-web running on a self-signed certificate (made anew the second time)"
openssl req -x509 -newkey ed25519 -nodes -days 30 -subj '/CN=ed.test' -addext 'subjectAltName=DNS:ed.test' \
	-keyout /root/ed.key -out /root/ed.crt 2>/dev/null || fail "making the Ed25519 certificate"
n0=$(api "$base/api/v1/certs" | json 'len(d["certs"])')
run_to_end POST /api/v1/certs/upload "$(upload_body acc-ed25519 /root/ed.crt /root/ed.key)"
[ "$job_state" = failed ] && [ "$(job_err)" = cert.key_unsupported ] && [ "$(job_err keyType)" = ed25519 ] ||
	fail "uploading an Ed25519 certificate: $job_state $(job_err) $(job_err keyType)"
[ "$(api "$base/api/v1/certs" | json 'len(d["certs"])')" = "$n0" ] || fail "the refused Ed25519 certificate was kept"
command -v cairn >/dev/null || fail "no cairn command"
follow PUT /api/v1/certs/panel "{\"id\":\"$pc\"}"
served | grep_q 'Cairn acceptance' || fail "the panel serves $(served), not the uploaded certificate"
[ -e /var/lib/cairn-helper/panel-cert ] || fail "the helper keeps no record of the panel certificate"
t0=$(date +%s)
out=$(cairn reset-panel-cert --lang en 2>&1) || fail "cairn reset-panel-cert: $out"
printf '%s' "$out" | grep_q 'self-signed certificate again' || fail "cairn reset-panel-cert said: $out"
[ ! -e "$tls/panel.pem" ] && [ ! -e /var/lib/cairn-helper/panel-cert ] || fail "left after reset-panel-cert: $(ls -l "$tls" /var/lib/cairn-helper/panel-cert 2>&1)"
for _ in $(seq 30); do self_served && break; sleep 1; done
took=$(($(date +%s) - t0))
self_served || fail "after reset-panel-cert the panel serves $(served)"
[ "$took" -le 15 ] || fail "the self-signed certificate came back only after ${took}s"
api "$base/api/v1/audit?action=cert.panel&limit=1" | python3 -c '
import json, sys
e = json.load(sys.stdin)["entries"][0]
assert e["source"] == "cli" and e["result"] == "ok" and e["params"].get("cert") == "", e' || fail "audit: $(api "$base/api/v1/audit?action=cert.panel&limit=3")"
[ "$(api "$base/api/v1/certs" | json 'd["panel"]')" = "" ] || fail "the certificates page still names a panel certificate"
systemctl stop cairn-helper.service cairn-helper.socket
rc=0
out=$(cairn reset-panel-cert --lang en 2>&1) || rc=$?
systemctl start cairn-helper.socket
[ "$rc" -ne 0 ] || fail "cairn reset-panel-cert without the helper exited 0: $out"
[ "$(api "$base/api/v1/certs" | json 'd["statusAvailable"]')" = True ] || fail "the helper did not come back"
step "an Ed25519 certificate refused (cert.key_unsupported); cairn reset-panel-cert removed panel.pem and the helper's record, self-signed again within ${took}s, audited from the command line; without the helper it exits $rc"

# A new self-signed certificate with a name of one's own, from the console
# (the panel serves it within seconds: cairn-web follows the files) and
# from the panel (served at once). A host name goes into the alternative
# names too. The name is kept in the TLS directory, for the pairs made
# later on their own; empty goes back to the host name. A name with a line
# break is refused before anything changes; the panel refuses while a
# certificate is set for it.
fp1=$(file_fp "$tls/cert.pem")
rc=0
out=$(cairn reset-panel-cert --lang en --name "$(printf 'two\nlines')" 2>&1) || rc=$?
[ "$rc" -ne 0 ] && printf '%s' "$out" | grep_q 'printable' || fail "a name with a line break: exit $rc, $out"
[ "$(file_fp "$tls/cert.pem")" = "$fp1" ] && [ ! -e "$tls/self-signed-name" ] || fail "a refused name changed $tls: $(ls -lA "$tls")"
t0=$(date +%s)
out=$(cairn reset-panel-cert --lang en --name acc-panel.example 2>&1) || fail "cairn reset-panel-cert --name: $out"
fp2=$(file_fp "$tls/cert.pem")
[ -n "$fp2" ] && [ "$fp2" != "$fp1" ] || fail "no new self-signed certificate after --name: $(ls -lA "$tls")"
printf '%s' "$out" | grep_q "named acc-panel.example" && printf '%s' "$out" | grep_q -F "$fp2" ||
	fail "cairn reset-panel-cert --name said: $out (the new certificate: $fp2)"
[ "$(subject_of "$tls/cert.pem")" = CN=acc-panel.example ] || fail "subject after --name: $(subject_of "$tls/cert.pem")"
openssl x509 -noout -text -in "$tls/cert.pem" | grep_q 'DNS:acc-panel.example' ||
	fail "acc-panel.example is not among the names: $(openssl x509 -noout -text -in "$tls/cert.pem" | grep -A1 'Alternative Name')"
[ "$(cat "$tls/self-signed-name")" = acc-panel.example ] && [ "$(stat -c '%a %U' "$tls/self-signed-name")" = "600 cairn" ] &&
	[ "$(stat -c %U "$tls/cert.pem" "$tls/key.pem" | tr '\n' ' ')" = "cairn cairn " ] || fail "after --name: $(ls -lA "$tls")"
for _ in $(seq 30); do self_served && break; sleep 1; done
took=$(($(date +%s) - t0))
self_served || fail "the renamed self-signed certificate is not served: $(served)"
[ "$took" -le 15 ] || fail "the renamed self-signed certificate was served only after ${took}s"
api "$base/api/v1/audit?action=cert.panel_self_signed&limit=1" | python3 -c '
import json, sys
e = json.load(sys.stdin)["entries"][0]
p = e["params"]
assert e["source"] == "cli" and e["result"] == "ok" and p.get("name") == "acc-panel.example" and p.get("custom") is True, e
assert p.get("fingerprint") == sys.argv[1].replace(":", "").lower(), e' "$fp2" || fail "audit: $(api "$base/api/v1/audit?action=cert.panel_self_signed&limit=3")"
: >"$tls/key.pem"
restart_web
[ "$(file_fp "$tls/cert.pem")" != "$fp2" ] && [ "$(subject_of "$tls/cert.pem")" = CN=acc-panel.example ] ||
	fail "made anew on its own: $(subject_of "$tls/cert.pem")"
self_served || fail "after an empty key.pem the panel serves $(served)"
r=$(api -X POST "$base/api/v1/certs/panel/self-signed" -d '{"name":""}')
fp3=$(file_fp "$tls/cert.pem")
[ "$(printf '%s' "$r" | json 'd["name"] + "|" + d["customName"] + "|" + d["fingerprint"]')" = "$host||$(printf '%s' "$fp3" | tr -d : | tr 'A-F' 'a-f')" ] ||
	fail "regenerated from the panel: $r (on disk: $fp3)"
[ "$(subject_of "$tls/cert.pem")" = "CN=$host" ] && [ ! -e "$tls/self-signed-name" ] || fail "back to the host name: $(subject_of "$tls/cert.pem"), $(ls -lA "$tls")"
self_served || fail "the panel does not serve the certificate it made at once: $(served)"
follow PUT /api/v1/certs/panel "{\"id\":\"$pc\"}"
code=$(api -X POST "$base/api/v1/certs/panel/self-signed" -d '{"name":"x.example"}' | err_code)
[ "$code" = cert.panel_not_self_signed ] || fail "regenerating while a certificate is set for the panel: $code"
[ "$(file_fp "$tls/cert.pem")" = "$fp3" ] || fail "the refused request changed the self-signed certificate"
[ "$(api "$base/api/v1/certs" | json 'd["selfSigned"]["inUse"]')" = False ] || fail "the certificates list: $(api "$base/api/v1/certs" | json 'd["selfSigned"]')"
follow PUT /api/v1/certs/panel '{"id":""}'
for _ in $(seq 30); do self_served && break; sleep 1; done
self_served || fail "back on the self-signed certificate, the panel serves $(served)"
step "self-signed certificate named acc-panel.example from the console (also a DNS name, file self-signed-name 600 cairn, served within ${took}s, audited from the command line), kept when made anew on its own; from the panel back to CN=$host, served at once; a name with a line break refused, and the panel refuses while another certificate is set (cert.panel_not_self_signed)"

# Databases.
login
follow POST /api/v1/databases/mysql/dbs '{"name":"shop"}'
follow POST /api/v1/databases/mysql/users '{"name":"shopper","password":"shop-password-1","hosts":["localhost"],"grants":[{"database":"shop","level":"all"}]}'
mariadb -ushopper -pshop-password-1 shop -e "CREATE TABLE t (id int); INSERT INTO t VALUES (1), (2), (3);" || fail "MariaDB as shopper"
if [ -n "$pg" ]; then
	follow POST "/api/v1/databases/postgresql-$pg/dbs" '{"name":"crm"}'
	[ "$(runuser -u postgres -- psql -tAc "SELECT 1 FROM pg_database WHERE datname='crm'")" = 1 ] || fail "PostgreSQL database"
fi
follow PUT /api/v1/databases/redis/config '{"generatePassword":true}'
step "databases: MariaDB shop with its user${pg:+, PostgreSQL crm}, $redis_sw with a password"

# A backup plan to the bucket: the PHP site and the MariaDB database; then
# the site comes back into another directory.
storage="{\"name\":\"bucket\",\"endpoint\":\"$H:8081\",\"bucket\":\"cairn-backups\",\"prefix\":\"$ID-$VERSION_ID\",\"accessKey\":\"TESTKEY\",\"secretKey\":\"TESTSECRET\",\"pathStyle\":true,\"insecure\":true}"
sid=$(api -X POST "$base/api/v1/backups/storages" -d "$storage" | json 'd["id"]') || fail "storage"
plan=$(api -X POST "$base/api/v1/backups/plans" -d "{\"name\":\"nightly\",\"targets\":[{\"kind\":\"site\",\"site\":\"site-test\"},{\"kind\":\"database\",\"engine\":\"mysql\",\"database\":\"shop\"}],\"storageId\":\"$sid\",\"keepLocal\":true,\"retention\":{\"last\":3,\"daily\":0,\"weekly\":0,\"monthly\":0}}" | json 'd["id"]') || fail "plan"
# For the restores in place and into another site further down: a file
# of the site's runner, and a directory shared with the site's group
# (2770) holding a file (660). How these and the site's own entries look
# now is what a restore in place must bring back.
# shellcheck disable=SC2016 # the shell given the path expands it
runuser -u cw-site-test-run -- sh -c 'echo u >"$1"' sh "$sd/app/uploads/u"
# shellcheck disable=SC2016 # likewise
as_owner sh -c 'mkdir -p "$1" && echo s >"$1/f" && chmod 2770 "$1" && chmod 660 "$1/f"' sh "$acc/shared"
site_paths=("$sd" "$sd/app" "$sd/app/index.php" "$sd/app/uploads" "$sd/app/uploads/u" "$sd/app/uploads/x.txt" "$acc/shared" "$acc/shared/f")
site_attrs() { for p in "${site_paths[@]}"; do printf '%s %s\n' "$p" "$(fattr "$p")"; done; }
site_attrs >/root/site-before.txt
follow POST "/api/v1/backups/plans/$plan/run"
api "$base/api/v1/backups/plans/$plan/files" >/root/files.json
python3 - /root/files.json <<'PY' || fail "backups: $(cat /root/files.json)"
import json, sys
d = json.load(open(sys.argv[1]))
t = {f["target"]: f for f in d["files"]}
assert set(t) == {"site-site-test", "db-mysql-shop"}, t
assert all(f["remote"] and f["local"] for f in t.values()), t
PY
site_file=$(python3 -c 'import json; print([f["name"] for f in json.load(open("/root/files.json"))["files"] if f["target"]=="site-site-test"][0])')
api -X POST "$base/api/v1/files/mkdir" -d '{"root":"sites","dir":"","name":"restored"}' >/dev/null
follow POST "/api/v1/backups/plans/$plan/restore" "{\"name\":\"$site_file\",\"dest\":{\"root\":\"sites\",\"path\":\"restored\"}}"
grep -rq "php site" /srv/www/restored || fail "restored site: $(find /srv/www/restored | head -20)"
step "backup plan: site and database to the bucket and locally; the site restored into /srv/www/restored"

# The same backup restored in place over a changed site: index.php
# rewritten, the runner's file and the 660 file removed, the 2770
# directory's group write and setgid taken away. Everything comes back
# with its owner (the runner's file the runner's), mode and, under
# SELinux, the type a file made there directly has; the site's own
# directory is left alone and its settings stay root's.
# shellcheck disable=SC2016 # the shell given the path expands it
as_owner sh -c 'printf "<?php echo \"changed\";\n" >"$1/index.php" && rm -f "$1/acc/shared/f" && chmod g-ws "$1/acc/shared"' sh "$sd/app"
runuser -u cw-site-test-run -- rm -f "$sd/app/uploads/u"
follow POST "/api/v1/backups/plans/$plan/restore" "{\"name\":\"$site_file\",\"dest\":{\"root\":\"sites\",\"path\":\"site-test\"},\"overwrite\":true}"
site_attrs >/root/site-after.txt
diff /root/site-before.txt /root/site-after.txt >&2 || fail "the restore in place left other owners, modes or labels (above: before, after)"
[ "$(stat -c %U:%G "$sd/app/index.php")" = "cw-site-test:$grp" ] && [ "$(stat -c %U:%G "$sd/app/uploads/u")" = "cw-site-test-run:$grp" ] ||
	fail "restored in place: index.php $(stat -c %U:%G "$sd/app/index.php"), uploads/u $(stat -c %U:%G "$sd/app/uploads/u")"
[ "$(stat -c '%U:%G %a' "$sd/.cairn/site.json" 2>&1)" = "root:root 600" ] || fail "restored .cairn/site.json: $(stat -c '%U:%G %a' "$sd/.cairn/site.json" 2>&1)"
[ $((0$(stat -c %a "$sd/app") & 02000)) -ne 0 ] || fail "app/ lost its setgid bit: $(stat -c %a "$sd/app")"
[ "$(stat -c %a "$acc/shared") $(stat -c %a "$acc/shared/f") $(cat "$acc/shared/f")" = "2770 660 s" ] ||
	fail "the shared directory came back as $(stat -c %a "$acc/shared") $(stat -c %a "$acc/shared/f" 2>&1)"
[ -z "$(find "$sd" -name '.cairn-unpack-*')" ] || fail "temporary files left: $(find "$sd" -name '.cairn-unpack-*')"
out=$(curl -s --cacert /root/pebble-root.pem --resolve site.test:443:127.0.0.1 https://site.test/)
[ "$out" = "php site, uploads=yes" ] || fail "PHP site after the restore in place: $out"
runuser -u cw-site-test-run -- touch "$sd/app/uploads/after-restore" || fail "the runner cannot write uploads/ after the restore"
labels=""
[ "$selinux" = yes ] && labels=", SELinux types as made directly ($(setype "$sd/app/index.php"), $(setype "$sd/app/uploads/u"))"
step "restored in place: owners (runner's file to cw-site-test-run), 2770 and 660 modes, app/ setgid$labels as before; site directory untouched, .cairn/site.json root 600; the site serves and its runner writes uploads/"

# The same backup into another site: what was the runner's goes to that
# site's runner, the rest to its owner, all in its group; served from
# there by that site's PHP-FPM, which can write the restored uploads/x.txt.
follow POST /api/v1/sites "{\"type\":\"php\",\"domains\":[\"blog.test\"],\"php\":\"$php\",\"writable\":[\"uploads\"]}"
bd=/srv/www/blog-test
bgrp=$(stat -c %G "$bd/app") broot=$(fattr "$bd")
runuser -u cw-blog-test -- touch "$bd/app/made-here"
runuser -u cw-blog-test-run -- touch "$bd/app/uploads/made-here"
follow POST "/api/v1/backups/plans/$plan/restore" "{\"name\":\"$site_file\",\"dest\":{\"root\":\"sites\",\"path\":\"blog-test\"},\"overwrite\":true}"
o=$(stat -c %U:%G "$bd/app/index.php" "$bd/app/acc/shared" "$bd/app/uploads" "$bd/app/uploads/u" "$bd/app/uploads/x.txt" | tr '\n' ' ')
[ "$o" = "cw-blog-test:$bgrp cw-blog-test:$bgrp cw-blog-test-run:$bgrp cw-blog-test-run:$bgrp cw-blog-test-run:$bgrp " ] ||
	fail "restored into blog-test: index.php, acc/shared, uploads, uploads/u, uploads/x.txt are $o"
[ "$(stat -c '%U:%G %a' "$bd/.cairn/site.json" 2>&1)" = "root:root 600" ] || fail "restored into blog-test: .cairn/site.json $(stat -c '%U:%G %a' "$bd/.cairn/site.json" 2>&1)"
[ "$(fattr "$bd")" = "$broot" ] || fail "the restore changed $bd: $(fattr "$bd"), was $broot"
[ "$(setype "$bd/app/index.php") $(setype "$bd/app/uploads/u")" = "$(setype "$bd/app/made-here") $(setype "$bd/app/uploads/made-here")" ] ||
	fail "restored files have other SELinux types than files made there: $(ls -Z "$bd/app" "$bd/app/uploads")"
out=$(curl -s --resolve blog.test:80:127.0.0.1 http://blog.test/)
[ "$out" = "php site, uploads=yes" ] || fail "blog.test after the restore: $out"
labels=""
[ "$selinux" = yes ] && labels=", SELinux types as made there"
step "restored into another site: cw-blog-test and cw-blog-test-run$labels; blog.test serves it and writes its uploads/"

# Installed lines: services, a PHP extension and configuration files, with
# systemd. A restart that fails with a broken file puts the old one back.
api "$base/api/v1/databases" | python3 -c '
import json, sys
d = json.load(sys.stdin)
shop = [x for e in d["engines"] if e["id"] == "mysql" for x in e["databases"] if x["name"] == "shop"][0]
assert d["backups"] and shop.get("backup", {}).get("lastOkAt"), shop' || fail "database backup column: $(api "$base/api/v1/databases")"
nginx_line=$(recommended nginx)
follow POST /api/v1/software/nginx/service "{\"line\":\"$nginx_line\",\"action\":\"restart\"}"
systemctl is-active --quiet nginx || fail "nginx after restart"
follow POST "/api/v1/software/php/lines/$php/extensions" '{"install":["intl"]}'
php_fpm=$(api "$base/api/v1/software" | python3 -c '
import json, sys
d = json.load(sys.stdin)
o = [o for s in d["software"] if s["id"] == "php" for o in s["offers"] if o["line"] == sys.argv[1]][0]
print(o["units"][0]["name"], o["units"][0]["state"])' "$php")
[ "${php_fpm#* }" = running ] || fail "PHP-FPM after the extension: $php_fpm"
api "$base/api/v1/software/php/lines/$php/extensions" | json '[e for e in d["extensions"] if e["id"] == "intl"][0]' | grep_q "'loaded': True" || fail "intl not loaded"
grep_q "Reloading\|systemctl reload" /root/job.log || fail "PHP-FPM not reloaded: $(tail -5 /root/job.log)"
save_config() { # software line config content-file -> sets job_state
	local url="/api/v1/software/$1/lines/$2/configs/$3" sha body
	sha=$(api "$base$url" | json 'd["sha256"]') || fail "read $3"
	body=$(python3 -c 'import json,sys; print(json.dumps({"content": open(sys.argv[1]).read(), "base": sys.argv[2]}))' "$4" "$sha")
	follow PUT "$url" "$body"
}
# Saved files keep their mode, owner and SELinux label (copied onto the
# new file through its descriptor): nginx.conf here, redis.conf and the
# MariaDB server's file further down.
cp /etc/nginx/nginx.conf /root/nginx.conf.new && printf '\n# acceptance\n' >>/root/nginx.conf.new
a0=$(fattr /etc/nginx/nginx.conf)
save_config nginx "$nginx_line" nginx.conf /root/nginx.conf.new
[ "$(fattr /etc/nginx/nginx.conf)" = "$a0" ] || fail "nginx.conf was $a0, is $(fattr /etc/nginx/nginx.conf) after the save"
grep_q "systemctl reload nginx" /root/job.log || fail "nginx not reloaded: $(tail -5 /root/job.log)"
out=$(curl -s --cacert /root/pebble-root.pem --resolve site.test:443:127.0.0.1 https://site.test/)
[ "$out" = "php site, uploads=yes" ] || fail "PHP site after the nginx.conf change: $out"
redis_line=$(recommended $redis_sw) redis_conf=/etc/redis/redis.conf redis_unit=$(api "$base/api/v1/databases" | json '[e for e in d["engines"] if e["id"] == "redis"][0]["service"]')
[ "$redis_sw" = valkey ] && redis_conf=/etc/valkey/valkey.conf
cp "$redis_conf" /root/redis.orig && { cat /root/redis.orig; printf 'bogus_directive 1\n'; } >/root/redis.bad
url="/api/v1/software/$redis_sw/lines/$redis_line/configs/$(basename "$redis_conf")"
r=$(api -X PUT "$base$url" -d "$(python3 -c 'import json,sys; print(json.dumps({"content": open(sys.argv[1]).read(), "base": sys.argv[2]}))' /root/redis.bad "$(api "$base$url" | json 'd["sha256"]')")")
id=$(printf '%s' "$r" | json 'd["job"]["id"]') || fail "redis config not started: $r"
for _ in $(seq 120); do
	state=$(api "$base/api/v1/jobs/$id" | json 'd["job"]["state"] if "job" in d else d["state"]')
	case "$state" in succeeded | failed) break ;; esac
	sleep 1
done
api "$base/api/v1/jobs/$id/log?offset=0" | json 'd["log"]' >/root/job.log || true
[ "$state" = failed ] || fail "a broken $redis_conf was applied: $state"
cmp -s /root/redis.orig "$redis_conf" || fail "$redis_conf not put back"
systemctl is-active --quiet "$redis_unit" ||
	fail "$redis_unit not running after the rollback: $(systemctl show -p ActiveState -p Result -p Restart -p NRestarts "$redis_unit" | tr '\n' ' ')"
step "installed lines: nginx restarted, PHP $php has intl (PHP-FPM reloaded), nginx.conf saved and reloaded, a broken $(basename "$redis_conf") rolled back with $redis_unit running"

# A good redis.conf and the MariaDB server's file saved, with what
# nginx.conf showed: mode, owner and label as they were. MariaDB's file is
# the one its source has (50-server.cnf, server.cnf or mariadb-server.cnf).
config_body() { python3 -c 'import json, sys; print(json.dumps({"content": open(sys.argv[1]).read(), "base": sys.argv[2]}))' "$1" "$2"; }
cp "$redis_conf" /root/redis.good && printf '\n# acceptance\n' >>/root/redis.good
a0=$(fattr "$redis_conf")
save_config "$redis_sw" "$redis_line" "$(basename "$redis_conf")" /root/redis.good
cmp -s /root/redis.good "$redis_conf" || fail "$redis_conf not saved"
[ "$(fattr "$redis_conf")" = "$a0" ] || fail "$redis_conf was $a0, is $(fattr "$redis_conf") after the save"
systemctl is-active --quiet "$redis_unit" || fail "$redis_unit not running after a good save"
read -r my_line my_conf my_path < <(api "$base/api/v1/software" | python3 -c '
import json, sys
d = json.load(sys.stdin)
o = [o for s in d["software"] if s["id"] == "mariadb" for o in s["offers"] if o["installed"]][0]
print(o["line"], o["configs"][0]["id"], o["configs"][0]["path"])') || fail "the MariaDB server's configuration file: $(api "$base/api/v1/software" | head -c 400)"
cp "$my_path" /root/my.cnf.new && printf '\n# acceptance\n' >>/root/my.cnf.new
a0=$(fattr "$my_path")
save_config mariadb "$my_line" "$my_conf" /root/my.cnf.new
cmp -s /root/my.cnf.new "$my_path" || fail "$my_path not saved"
[ "$(fattr "$my_path")" = "$a0" ] || fail "$my_path was $a0, is $(fattr "$my_path") after the save"
[ "$(mariadb -ushopper -pshop-password-1 shop -Nse 'SELECT count(*) FROM t')" = 3 ] || fail "MariaDB after saving $my_path"
labels="mode and owner"
[ "$selinux" = yes ] && labels="mode, owner and SELinux label"
step "nginx.conf, $(basename "$redis_conf") and $my_path saved with their $labels kept; $redis_unit and MariaDB running"

# A service that does not start again with the previous file either: its
# program unrunnable while a broken file is saved. The file is put back,
# the job says the service is not running (pkg.config_restore_not_running).
redis_bin=$(systemctl show -p ExecStart --value "$redis_unit" | sed -n 's/.*path=\([^ ;]*\).*/\1/p' | head -1)
redis_bin=$(readlink -f "$redis_bin" || true)
[ -f "$redis_bin" ] || fail "the program of $redis_unit: $(systemctl show -p ExecStart "$redis_unit")"
bin_mode=$(stat -c %a "$redis_bin")
{ cat /root/redis.good; printf 'bogus_directive 1\n'; } >/root/redis.bad
url="/api/v1/software/$redis_sw/lines/$redis_line/configs/$(basename "$redis_conf")"
sha=$(api "$base$url" | json 'd["sha256"]')
chmod 000 "$redis_bin"
run_to_end PUT "$url" "$(config_body /root/redis.bad "$sha")"
chmod "$bin_mode" "$redis_bin"
code=$(job_err) svc=$(job_err service)
job_log >/root/job-full.log
systemctl reset-failed "$redis_unit" 2>/dev/null || true
systemctl start "$redis_unit" || true
for _ in $(seq 30); do systemctl is-active --quiet "$redis_unit" && break; sleep 1; done
[ "$job_state" = failed ] && [ "$code" = pkg.config_restore_not_running ] ||
	fail "saving a broken file with $redis_bin unrunnable: $job_state $code; $(tail -20 /root/job-full.log)"
[ "${svc%.service}" = "${redis_unit%.service}" ] || fail "the error names the service $svc, not $redis_unit"
{ grep_q 'with the previous file' /root/job-full.log && grep_q 'did not start again' /root/job-full.log; } ||
	fail "the log does not say the service was started with the previous file and did not start: $(tail -20 /root/job-full.log)"
cmp -s /root/redis.good "$redis_conf" || fail "$redis_conf not put back"
systemctl is-active --quiet "$redis_unit" || fail "$redis_unit does not run again once its program does: $(systemctl status "$redis_unit" --no-pager 2>&1 | tail -10)"
step "a broken $(basename "$redis_conf") while $redis_unit cannot start: the file put back, pkg.config_restore_not_running; running again once its program is"

# The account that owns the configuration's directory swaps the file for
# a link to /etc/shadow: the panel neither reads it nor saves over it
# (pkg.config_unsafe, reason link); /etc/shadow stays as it was.
rdir=$(dirname "$redis_conf")
rown=$(stat -c %U "$rdir")
as_rown() { if [ "$rown" = root ]; then "$@"; else runuser -u "$rown" -- "$@"; fi; }
shadow() { stat -c '%i %a %U:%G %s %Y %Z' /etc/shadow; sha256sum </etc/shadow; }
shadow0=$(shadow)
as_rown mv "$redis_conf" "$rdir/acc.bak"
as_rown ln -s /etc/shadow "$redis_conf"
r1=$(api "$base$url")
r2=$(api -X PUT "$base$url" -d "{\"content\":\"x\\n\",\"base\":\"$(sha256sum </etc/shadow | cut -d' ' -f1)\"}")
as_rown rm -f "$redis_conf"
as_rown mv "$rdir/acc.bak" "$redis_conf"
[ "$(printf '%s' "$r1" | err_code)" = pkg.config_unsafe ] && [ "$(printf '%s' "$r1" | json 'd["error"]["params"]["reason"]')" = link ] ||
	fail "reading $redis_conf as a link to /etc/shadow: $(printf '%s' "$r1" | head -c 300)"
! printf '%s' "$r1" | grep_q 'root:' || fail "the panel showed /etc/shadow"
[ "$(printf '%s' "$r2" | err_code)" = pkg.config_unsafe ] || fail "saving $redis_conf as a link to /etc/shadow: $r2"
[ "$(shadow)" = "$shadow0" ] || fail "/etc/shadow changed: was $shadow0, is $(shadow)"
{ cmp -s /root/redis.good "$redis_conf" && systemctl is-active --quiet "$redis_unit"; } || fail "$redis_conf not back, or $redis_unit not running"
step "$redis_conf swapped for a link to /etc/shadow (as $rown): reading and saving refused (pkg.config_unsafe, link), /etc/shadow untouched"

# The firewall: changes confirmed over a new connection; SSH stays
# reachable (run.sh logs in again afterwards).
confirm() { # pending id -> confirms it as the page does
	local r tries=0
	# Only a connection opened from the second after the change counts:
	# wait a second, then retry while the server asks to (every curl run
	# opens a new connection).
	sleep 1
	while :; do
		r=$(api -X POST "$base/api/v1/firewall/confirm" -d "{\"id\":\"$1\"}")
		printf '%s' "$r" | grep_q '^{}' && return 0
		printf '%s' "$r" | grep_q '"firewall.confirm_retry"' || fail "confirm $1: $r"
		tries=$((tries + 1))
		[ "$tries" -lt 20 ] || fail "confirm $1: still asked to retry after $tries tries: $r"
		sleep 1.5
	done
}
change() { # method path body -> confirms the pending change
	local r id
	r=$(api -X "$1" "$base$2" -d "$3")
	id=$(printf '%s' "$r" | json 'd["pending"]["id"]') || fail "firewall $2: $r"
	confirm "$id"
}
change POST /api/v1/firewall/rules '{"action":"allow","protocol":"tcp","ports":["8081"],"note":"acceptance"}'
change POST /api/v1/firewall/addresses '{"address":"192.0.2.50","action":"deny","note":"acceptance"}'
change PUT /api/v1/firewall/ping '{"block":true}'
api "$base/api/v1/firewall" | json 'd["enabled"] and d["loaded"] and d["pending"] is None' | grep_q True || fail "firewall: $(api "$base/api/v1/firewall")"
step "firewall ($(api "$base/api/v1/firewall" | json 'd["backend"]')): a rule, a blocked address and ping changed and confirmed"

if [ "$selinux" = yes ]; then
	d=$(avcs | grep -E 'comm="(nginx|php-fpm|mariadbd|mysqld|redis-server|valkey-server|node|sh|cairn-helper|cairn-web)"' || true)
	[ -z "$d" ] || { printf '%s\n' "$d" | tail -20 >&2; fail "SELinux denied something"; }
	step "SELinux: no denials"
fi
echo "== PASS: ${PRETTY_NAME} (VM, P1 acceptance)"
