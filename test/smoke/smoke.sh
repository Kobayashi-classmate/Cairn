#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
#
# Runs inside a throwaway container of one target distribution (see run.sh).
# Installs the package and exercises the first-run flow end to end without
# systemd as PID 1: the root helper and the web server are started by hand,
# the administrator is created through a setup link from `cairn setup-link`,
# and the API is driven with curl. Finally the package is removed.
set -euo pipefail
# grep_q is "grep -q" that reads all of its input: with pipefail, grep -q
# stopping at the first match can kill the writer with SIGPIPE and fail the
# whole pipeline at random.
grep_q() { grep "$@" >/dev/null; }

PKGS=/pkgs
INSTALL_LANG=${SMOKE_LANG:-en}
OTHER_LANG=zh-CN
[ "$INSTALL_LANG" = zh-CN ] && OTHER_LANG=en

. /etc/os-release
step() { printf '  - %s\n' "$*"; }
fail() { printf 'FAIL: %s\n' "$*" >&2; for f in /tmp/install.log /tmp/helper.log /tmp/web.log; do [ -f "$f" ] && { echo "--- $f" >&2; tail -20 "$f" >&2; }; done; exit 1; }
echo "== ${PRETTY_NAME} (install language: ${INSTALL_LANG})"

if command -v apt-get >/dev/null; then
	family=deb
	export DEBIAN_FRONTEND=noninteractive
	apt-get update -qq >/dev/null
	apt-get install -y -qq curl procps >/dev/null
	CAIRN_LANG=$INSTALL_LANG apt-get install -y "$PKGS"/cairn_*_amd64.deb >/tmp/install.log 2>&1 || fail "apt install"
else
	family=rpm
	command -v curl >/dev/null || dnf install -y -q curl >/dev/null
	command -v ps >/dev/null || dnf install -y -q procps-ng >/dev/null
	# runuser is only needed by this test to start cairn-web without systemd.
	command -v runuser >/dev/null || dnf install -y -q util-linux >/dev/null
	CAIRN_LANG=$INSTALL_LANG dnf install -y "$PKGS"/cairn-*.x86_64.rpm >/tmp/install.log 2>&1 || fail "dnf install"
fi
step "package installed"

grep -q "useradd: Warning" /tmp/install.log && fail "useradd warned during install"
# The package says how to get the setup link but does not print it (package
# manager logs keep the output); the link comes from the CLI, as install.sh does.
grep -q "token=" /tmp/install.log && fail "the package printed the setup token into the install log"
grep -q "cairn setup-link" /tmp/install.log || fail "the package did not say how to get the setup link"
cairn setup-link >/tmp/setup-link.log 2>&1 || fail "cairn setup-link"
token=$(grep -o 'token=[A-Za-z0-9_-]*' /tmp/setup-link.log | head -1 | cut -d= -f2)
[ -n "$token" ] || fail "no setup link from cairn setup-link"
step "setup hint printed; setup link from the CLI"

[ "$(stat -c '%U:%G %a' /etc/cairn/config.toml)" = "root:cairn 640" ] || fail "config ownership/mode"
[ "$(stat -c '%U:%G %a' /var/lib/cairn)" = "cairn:cairn 700" ] || fail "data dir ownership/mode"
# The account the helper extracts 7z and RAR archives as: no login shell.
getent passwd cairn-unpack | grep -Eq ':(/usr/sbin/nologin|/sbin/nologin|/bin/false)$' || fail "cairn-unpack account"
grep -q "default_locale = \"$INSTALL_LANG\"" /etc/cairn/config.toml || fail "install language not applied"
port=$(sed -n 's/^listen = "0.0.0.0:\([0-9]*\)"/\1/p' /etc/cairn/config.toml)
{ [ "$port" -ge 20000 ] && [ "$port" -lt 60000 ]; } || fail "port $port out of range"
step "config written: port $port, ownership and modes correct"

# A first install hides the panel behind a secret entry path, of 12
# characters from an alphabet without look-alikes, which lets a browser in
# for 12 hours; the setup link and the panel's address lead through it. The
# helper may rewrite the file with single quotes, hence both in the pattern.
entry_of() { sed -n "s/^entry = [\"']\([A-Za-z0-9_-]*\)[\"']\$/\1/p" /etc/cairn/config.toml; }
entry=$(entry_of)
printf '%s\n' "$entry" | grep_q -Ex '[abcdefghjkmnpqrstuvwxyz23456789]{12}' || fail "entry path '$entry' in the fresh configuration"
grep -q "/$entry?token=$token" /tmp/setup-link.log || fail "the setup link does not lead through the entry path: $(cat /tmp/setup-link.log)"
cairn panel-url 2>&1 | grep_q "https://.*:$port/$entry\$" || fail "cairn panel-url does not name the entry path: $(cairn panel-url 2>&1)"
grep -q '^entry_hours = 12$' /etc/cairn/config.toml || fail "entry hours in the fresh configuration: $(grep -n entry_hours /etc/cairn/config.toml)"
cairn panel-url --lang en 2>&1 | grep_q "keeps access for 12 hours" || fail "cairn panel-url does not tell the hours: $(cairn panel-url --lang en 2>&1)"
step "entry path chosen at install (12 hours); the setup link and cairn panel-url lead through it"

/usr/lib/cairn/cairn-helper >/tmp/helper.log 2>&1 &
for _ in $(seq 50); do [ -S /run/cairn/helper.sock ] && break; sleep 0.1; done
[ "$(stat -c '%U:%G %a' /run/cairn/helper.sock)" = "root:cairn 660" ] || fail "helper socket ownership/mode"
runuser -u cairn -- /usr/bin/cairn-web >/tmp/web.log 2>&1 &
base="https://127.0.0.1:${port}"
for _ in $(seq 100); do curl -sk -o /dev/null "$base/api/v1/meta" && break; sleep 0.1; done
[ "$(ps -o user= -C cairn-web | head -1)" = cairn ] || fail "cairn-web is not running as cairn"
grep -q "root helper reachable" /tmp/web.log || fail "web could not reach the helper"
step "helper (root) and web (cairn) running, socket handshake ok"

jar=/tmp/jar
# Without the entry path's cookie the panel answers as an nginx with no
# site does, a 404 that does not give itself away and has none of the
# panel's headers (the wait loop above only needs an answer); the path
# answers 303 to "/", keeps the query (the setup link's token) and sets the
# cookie, HttpOnly and Secure, for 12 hours.
for p in / /api/v1/meta /login; do
	code=$(curl -sk -D /tmp/gate.h -o /tmp/gate.body -w '%{http_code}' "$base$p")
	[ "$code" = 404 ] || fail "$p without the entry cookie returned $code"
	if grep_q -i cairn /tmp/gate.body; then fail "the 404 for $p names the panel: $(head -c 200 /tmp/gate.body)"; fi
	grep_q '<hr><center>nginx</center>' /tmp/gate.body || fail "the 404 for $p is not nginx's: $(head -c 200 /tmp/gate.body)"
	if tr -d '\r' </tmp/gate.h | grep_q -iE '^(content-security-policy|strict-transport-security|set-cookie):'; then
		fail "the 404 for $p has the panel's headers: $(cat /tmp/gate.h)"
	fi
done
# Plain HTTP to the TLS port: closed without a byte (curl: "Empty reply
# from server"), not net/http's own 400.
rc=0
rm -f /tmp/gate.body
curl -s -m 10 -o /tmp/gate.body "http://127.0.0.1:$port/" || rc=$?
[ "$rc" = 52 ] && [ ! -s /tmp/gate.body ] || fail "plain HTTP to the panel's port: rc $rc, $(head -c 200 /tmp/gate.body)"
loc=$(curl -sk -o /dev/null -w '%{http_code} %{redirect_url}' "$base/$entry?token=probe")
[ "$loc" = "303 $base/?token=probe" ] || fail "the entry path with a query answered '$loc'"
loc=$(curl -sk -c "$jar" -b "$jar" -D /tmp/gate.h -o /dev/null -w '%{http_code} %{redirect_url}' "$base/$entry")
[ "$loc" = "303 $base/" ] || fail "the entry path answered '$loc'"
grep -q '#HttpOnly_127.0.0.1.*TRUE.*__Host-cairn_entry' "$jar" || fail "entry cookie missing, or not HttpOnly and Secure"
# set_entry HEADERS: the entry cookie an answer set (curl -D), if any.
set_entry() { tr -d '\r' <"$1" | grep -i '^set-cookie: *__Host-cairn_entry=' || true; }
set_entry /tmp/gate.h | grep_q -i 'Max-Age=43200' || fail "the entry cookie does not last 12 hours: $(set_entry /tmp/gate.h)"
step "without the entry cookie: nginx's 404, none of the panel's headers; plain HTTP closed without a byte; the entry path sets the cookie (303)"
# enter gives a jar the entry cookie: once, and again after the jar was
# removed for a new sign-in; without an entry it does nothing.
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
api() { enter; curl -sk -c "$jar" -b "$jar" -H "X-Cairn-Session: $(skey)" -H 'X-Cairn-Request: 1' -H 'Content-Type: application/json' "$@"; }

api "$base/api/v1/meta" | grep_q '"setupRequired":true' || fail "meta before setup"
out=$(api -X POST "$base/api/v1/setup" -d "{\"token\":\"$token\",\"username\":\"admin\",\"password\":\"smoke-test-password-1\",\"locale\":\"$INSTALL_LANG\"}" | keep_key)
echo "$out" | grep_q '"username":"admin"' || fail "setup: $out"
grep -q '#HttpOnly_127.0.0.1.*TRUE.*__Host-cairn_session' "$jar" || fail "session cookie must be HttpOnly and Secure"
step "administrator created through the setup link"

api "$base/api/v1/system/overview" | grep_q '"cpuCores":[1-9]' || fail "overview"
# With the jar's entry cookie: the panel's page, not the gate's 404.
headers=$(curl -sk -b "$jar" -D - -o /dev/null "$base/")
echo "$headers" | grep_q -i '^content-security-policy:' || fail "CSP header missing"
echo "$headers" | grep_q -i '^x-frame-options: DENY' || fail "X-Frame-Options missing"
step "overview served, security headers present"

code=$(api -o /dev/null -w '%{http_code}' -X PUT "$base/api/v1/settings/default-locale" -d "{\"locale\":\"$OTHER_LANG\"}")
[ "$code" = 204 ] || fail "default-locale via helper returned $code"
grep -qE "default_locale = ['\"]$OTHER_LANG['\"]" /etc/cairn/config.toml || fail "helper did not write the config"
[ "$(stat -c '%U:%G %a' /etc/cairn/config.toml)" = "root:cairn 640" ] || fail "config ownership changed by helper"
api "$base/api/v1/meta" | grep_q "\"defaultLocale\":\"$OTHER_LANG\"" || fail "meta default locale"
grep -q 'action=config.set_default_locale result=ok user=admin' /tmp/helper.log || fail "helper audit line"
[ "$(entry_of)" = "$entry" ] || fail "the helper's rewrite of the config lost the entry path: $(grep -n entry /etc/cairn/config.toml)"
grep -q '^entry_hours = 12$' /etc/cairn/config.toml || fail "the helper's rewrite of the config lost the entry hours: $(grep -n entry /etc/cairn/config.toml)"
step "default language changed through the root helper (audited, entry path kept)"

# The jar's entry cookie goes along: these reach the API's own checks.
code=$(curl -sk -c "$jar" -b "$jar" -H 'Content-Type: application/json' -o /dev/null -w '%{http_code}' -X PUT "$base/api/v1/me/locale" -d '{"locale":"en"}')
[ "$code" = 403 ] || fail "request without CSRF header returned $code"
code=$(curl -sk -b "$jar" -H 'X-Cairn-Request: 1' -o /dev/null -w '%{http_code}' "$base/api/v1/auth/me")
[ "$code" = 401 ] || fail "the session cookie without the session key returned $code"
step "CSRF header enforced; the session cookie alone is refused"

newpw=$(cairn reset-password --lang en | sed -n 's/.*New password: //p')
[ -n "$newpw" ] || fail "reset-password printed no password"
rm -f "$jar"
code=$(api -o /dev/null -w '%{http_code}' -X POST "$base/api/v1/auth/login" -d '{"username":"admin","password":"smoke-test-password-1"}')
[ "$code" = 401 ] || fail "old password still works ($code)"
api -D /tmp/login.h -X POST "$base/api/v1/auth/login" -d "{\"username\":\"admin\",\"password\":\"$newpw\"}" | keep_key | grep_q '"username":"admin"' || fail "login with reset password"
# The sign-in gives the browser's entry cookie anew; other requests do not.
set_entry /tmp/login.h | grep_q -i 'Max-Age=43200' || fail "the sign-in did not renew the entry cookie: $(set_entry /tmp/login.h)"
api -D /tmp/login.h -o /dev/null "$base/api/v1/auth/me"
[ -z "$(set_entry /tmp/login.h)" ] || fail "an ordinary request renewed the entry cookie: $(set_entry /tmp/login.h)"
step "cairn reset-password works, old password rejected; the sign-in renews the entry cookie"

newop='{"username":"ops","password":"smoke-operator-password","role":"operator"}'
api -X POST "$base/api/v1/users" -d "$newop" | grep_q '"auth.step_up_required"' || fail "creating a user without step-up"
api -X POST "$base/api/v1/auth/elevate" -d "{\"password\":\"$newpw\"}" | grep_q '"elevatedUntil"' || fail "elevate"
api -X POST "$base/api/v1/users" -d "$newop" | grep_q '"role":"operator"' || fail "create operator"
opjar=/tmp/opjar
enter "$opjar"
curl -sk -c "$opjar" -b "$opjar" -H 'X-Cairn-Request: 1' -H 'Content-Type: application/json' -X POST "$base/api/v1/auth/login" \
	-d '{"username":"ops","password":"smoke-operator-password"}' | keep_key "$opjar" | grep_q '"system.read"' || fail "operator login"
curl -sk -b "$opjar" -H "X-Cairn-Session: $(skey "$opjar")" "$base/api/v1/users" | grep_q '"auth.forbidden"' || fail "operator reached user management"
api "$base/api/v1/audit?action=users.create" | grep_q '"username":"ops"' || fail "audit entry for users.create"
step "roles enforced: step-up for user management, operator denied, change audited"

tok=$(api -X POST "$base/api/v1/me/tokens" -d '{"name":"smoke","permissions":["system.read"],"expiresInDays":1}' | sed -n 's/.*"token":"\(cairn_[A-Za-z0-9_-]*\)".*/\1/p')
[ -n "$tok" ] || fail "create API token"
curl -sk -H "Authorization: Bearer $tok" "$base/api/v1/system/overview" | grep_q '"cpuCores"' || fail "token within scope"
curl -sk -H "Authorization: Bearer $tok" "$base/api/v1/users" | grep_q '"auth.forbidden"' || fail "token outside scope"
# A valid token passes the entry gate without its cookie; any other gets
# the gate's 404, not the API's 401.
code=$(curl -sk -H "Authorization: Bearer ${tok}x" -o /dev/null -w '%{http_code}' "$base/api/v1/system/overview")
[ "$code" = 404 ] || fail "an invalid token without the entry cookie returned $code"
api "$base/api/v1/openapi.json" | grep_q '"openapi":"3.1.0"' || fail "openapi document"
step "API token scoped to system.read works without the entry cookie, an invalid one meets the gate; OpenAPI document served"

api "$base/api/v1/ui/nav" | grep_q '"key":"software"' || fail "menu from the modules"
api "$base/api/v1/software" | grep_q '"supported":true' || fail "software catalog not resolved for this system"
job=$(api -X POST "$base/api/v1/software/refresh" | sed -n 's/.*"job":{"id":"\([0-9a-f]*\)".*/\1/p')
[ -n "$job" ] || fail "refresh job not started"
state=""
for _ in $(seq 150); do
	state=$(api "$base/api/v1/jobs/$job" | grep -o '"state":"[a-z]*"' | head -1 | cut -d'"' -f4)
	case "$state" in succeeded | failed | canceled | interrupted) break ;; esac
	sleep 2
done
[ "$state" = succeeded ] || fail "package index refresh job ended '$state'"
api "$base/api/v1/jobs/$job/log" | grep_q -E '\$ (apt-get update|dnf makecache)' || fail "job log"
step "menu from the enabled modules; catalog resolved; package index refresh ran as a helper operation"

# Something in the backups root, made through the helper, for the purge
# below to keep. Changes outside the sites root take a recent step-up, and
# the package index refresh above may have outlasted the last one.
api -X POST "$base/api/v1/auth/elevate" -d "{\"password\":\"$newpw\"}" | grep_q '"elevatedUntil"' || fail "elevate"
api -X POST "$base/api/v1/files/touch" -d '{"root":"backups","dir":"","name":"note.txt"}' | grep_q '"name":"note.txt"' || fail "file in the backups root"
step "file made in the backups root through the helper"

cairn reset-2fa --username admin --lang en | grep_q "turned off" || fail "cairn reset-2fa"
[ "$(stat -c '%U:%G %a' /var/lib/cairn/master.key)" = "cairn:cairn 600" ] || fail "master key ownership/mode"
step "cairn reset-2fa works; master key is cairn-only (0600)"

pkill -f /usr/bin/cairn-web || true
pkill -f /usr/lib/cairn/cairn-helper || true
sleep 0.5

if [ "${SMOKE_SYSTEMD_VERIFY:-0}" = 1 ]; then
	if ! command -v systemd-analyze >/dev/null; then
		if [ "$family" = deb ]; then
			apt-get install -y -qq systemd >/tmp/systemd-install.log 2>&1 || fail "installing systemd for verification"
		else
			dnf install -y -q systemd >/tmp/systemd-install.log 2>&1 || fail "installing systemd for verification"
		fi
	fi
	# The nftables units (firewall, port forwards on ufw systems, the apps'
	# port guard) name /usr/sbin/nft, which verify wants to exist.
	if ! command -v nft >/dev/null; then
		if [ "$family" = deb ]; then
			apt-get install -y -qq nftables >/tmp/nft-install.log 2>&1 || fail "installing nftables for verification"
		else
			dnf install -y -q nftables >/tmp/nft-install.log 2>&1 || fail "installing nftables for verification"
		fi
	fi
	units="/usr/lib/systemd/system/cairn-helper.socket /usr/lib/systemd/system/cairn-helper.service /usr/lib/systemd/system/cairn-web.service"
	units="$units /usr/lib/systemd/system/cairn-firewall.service /usr/lib/systemd/system/cairn-forward.service"
	units="$units /usr/lib/systemd/system/cairn-appguard.service"
	units="$units /usr/lib/systemd/system/cairn-dockerguard.service /usr/lib/systemd/system/cairn-docker-forward.service"
	units="$units /usr/lib/systemd/system/cairn-firewall-recover.service /usr/lib/systemd/system/cairn-guard.service"
	units="$units /usr/lib/systemd/system/cairn-guard-follow.service"
	# The package itself links the unit that takes over a pending firewall
	# change at boot into multi-user.target.
	[ "$(readlink /usr/lib/systemd/system/multi-user.target.wants/cairn-firewall-recover.service)" = /usr/lib/systemd/system/cairn-firewall-recover.service ] ||
		fail "cairn-firewall-recover.service is not wanted by multi-user.target"
	# And the one that has intrusion prevention load its table again into
	# nftables.service.
	[ "$(readlink /usr/lib/systemd/system/nftables.service.wants/cairn-guard-follow.service)" = /usr/lib/systemd/system/cairn-guard-follow.service ] ||
		fail "cairn-guard-follow.service is not wanted by nftables.service"
	# No output means no findings; a container without systemd as PID 1 adds
	# harmless working-directory noise, which is filtered out.
	# shellcheck disable=SC2086
	systemd-analyze verify $units >/tmp/verify.raw 2>&1 || true
	grep -v 'Failed to setup working directory' /tmp/verify.raw >/tmp/verify.log || true
	if [ -s /tmp/verify.log ]; then
		cat /tmp/verify.log >&2
		fail "systemd-analyze verify reported problems"
	fi
	exposure=$(systemd-analyze security --offline=yes /usr/lib/systemd/system/cairn-web.service 2>/dev/null | tail -1 || true)
	step "systemd units verified (systemd $(systemd-analyze --version | head -1 | awk '{print $2}')); cairn-web ${exposure#→ }"
fi

# Backups as the helper leaves them: a database dump, a backup plan's
# local copy, and empty directories made on first use.
b=/var/lib/cairn/backups
runuser -u cairn -- mkdir -p $b/db/mysql $b/db/redis $b/plans/p1 $b/plans/p2
runuser -u cairn -- sh -c "echo dump >$b/db/mysql/shop.sql.gz && echo plan >$b/plans/p1/dir_x.tar.zst"
# What intrusion prevention leaves (the helper writes the configuration,
# the daemon its record of bans): kept by a remove, deleted by a purge.
install -d -m 0755 /etc/cairn-guard
install -d -m 0700 /var/lib/cairn-guard
echo '{}' >/etc/cairn-guard/config.json
echo '{}' >/var/lib/cairn-guard/state.json

# What remove and purge leave is listed in README.md ("Uninstall").
if [ "$family" = deb ]; then
	apt-get remove -y cairn >/tmp/remove.log 2>&1 || fail "apt remove"
	[ ! -e /usr/bin/cairn-web ] && [ -f /etc/cairn/config.toml ] && [ -f /var/lib/cairn/cairn.db ] && [ -d /var/lib/cairn-helper ] &&
		[ -f /etc/cairn-guard/config.json ] && [ -f /var/lib/cairn-guard/state.json ] || fail "remove did not keep the data"
	grep_q 'configuration and data were kept' /tmp/remove.log || fail "remove did not say what it kept"
	step "removed: binaries gone, configuration and data kept and reported"

	apt-get purge -y cairn >/tmp/purge.log 2>&1 || fail "apt purge"
	[ ! -e /etc/cairn ] && [ ! -e /var/lib/cairn-helper ] && [ ! -e /var/lib/cairn-unpack ] || fail "purge left files behind"
	[ ! -e /etc/cairn-guard ] && [ ! -e /var/lib/cairn-guard ] || fail "purge left intrusion prevention's files behind"
	[ "$(ls -A /var/lib/cairn)" = backups ] || fail "purge kept more than the backups: $(ls -A /var/lib/cairn)"
	[ "$(cd $b && find . -mindepth 1 | sort | tr '\n' ' ')" = "./db ./db/mysql ./db/mysql/shop.sql.gz ./note.txt ./plans ./plans/p1 ./plans/p1/dir_x.tar.zst " ] ||
		fail "purge did not keep exactly the backups: $(cd $b && find . -mindepth 1 | sort | tr '\n' ' ')"
	grep_q "kept in $b" /tmp/purge.log || fail "purge did not say where the backups are"
	step "purged: binaries, configuration and data removed; backups kept and reported"

	# Installed again with a new cairn account (another uid): the kept
	# backups change hands, links in them are not followed, and files of
	# other owners stay theirs.
	old_uid=$(id -u cairn)
	userdel cairn
	if getent group cairn >/dev/null; then groupdel cairn; fi
	useradd --system --no-create-home --uid "$old_uid" cairn-old
	echo secret >/root/target
	ln -s /root/target $b/db/link
	chown -h cairn-old: $b/db/link
	touch $b/rootfile
	CAIRN_LANG=$INSTALL_LANG apt-get install -y "$PKGS"/cairn_*_amd64.deb >/tmp/reinstall.log 2>&1 || fail "apt install after purge"
	[ "$(id -u cairn)" != "$old_uid" ] || fail "the test did not change the cairn uid"
	[ -z "$(find /var/lib/cairn -user "$old_uid")" ] || fail "files left to the old uid: $(find /var/lib/cairn -user "$old_uid")"
	[ "$(stat -c %U /root/target)" = root ] && [ "$(stat -c %U $b/rootfile)" = root ] || fail "ownership changed outside the old account's files"
	runuser -u cairn -- cat $b/db/mysql/shop.sql.gz | grep_q dump || fail "the panel cannot read a kept dump"
	runuser -u cairn -- ls $b/plans/p1 | grep_q dir_x.tar.zst || fail "the panel cannot read a kept backup"
	step "installed again with another cairn uid: kept backups taken over, links not followed"

	CAIRN_PURGE_BACKUPS=1 apt-get purge -y cairn >/tmp/purge2.log 2>&1 || fail "apt purge with CAIRN_PURGE_BACKUPS=1"
	[ ! -e /var/lib/cairn ] && [ ! -e /etc/cairn ] && [ -f /root/target ] || fail "CAIRN_PURGE_BACKUPS=1 did not delete the backups"
	grep_q 'were deleted (CAIRN_PURGE_BACKUPS=1)' /tmp/purge2.log || fail "purge did not say the backups were deleted"
	step "purged with CAIRN_PURGE_BACKUPS=1: backups deleted too"
else
	dnf remove -y cairn >/tmp/remove.log 2>&1 || fail "dnf remove"
	[ ! -e /usr/bin/cairn-web ] || fail "remove left binaries behind"
	[ -f /etc/cairn/config.toml ] && [ -f /var/lib/cairn/cairn.db ] && [ -f $b/db/mysql/shop.sql.gz ] || fail "remove did not keep the data"
	grep_q 'configuration and data were kept' /tmp/remove.log || fail "remove did not say what it kept"
	step "removed: binaries gone, configuration and data kept and reported (RPM has no purge)"
fi
echo "== PASS: ${PRETTY_NAME}"
