#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
#
# Runs as root inside the test VM (see run.sh): Docker through the panel,
# with the real systemd and (on EL) SELinux enforcing.
#
#   SCRIPT=docker.sh bash test/vm/run.sh debian-13
#   SCRIPT='docker.sh engine' bash test/vm/run.sh rocky-9   (some sections only)
#
# The test is in sections, each a function section_<name> run in the order
# of SECTIONS (arguments name some of them instead); "remove", which
# uninstalls the engine through the panel, always comes last. A section
# leaves the engine running for the next one. The parts of the Docker
# milestone add theirs to SECTIONS:
#
#   engine      Docker installed from its default source through the panel
#               (Docker's repository on Debian and EL, the system's docker.io
#               on Ubuntu); the engine page's status; the default log
#               rotation, on a new container; the settings in daemon.json,
#               with the other keys of the file kept, as docker info shows
#               them; the service stopped and started with its socket; the
#               registry logins
#   remove      the engine uninstalled through the panel
#
# Containers run this host's own programs (probe_image): no registry is
# needed. On EL, nothing Docker or the panel did may be denied by SELinux.
set -euo pipefail
grep_q() { grep "$@" >/dev/null; }
R=http://10.0.2.2:8080/releases
. /etc/os-release
step() { printf '  - %s\n' "$*"; }
SECTIONS=(engine)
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
# The denials that concern the engine and the panel.
denials() {
	[ "$selinux" = yes ] || return 0
	avcs | grep -E 'comm="(dockerd|containerd|containerd-shim[^"]*|runc|docker|docker-proxy|cairn-helper|cairn-web)"' || true
}
fail() {
	printf 'FAIL: %s\n' "$*" >&2
	tail -40 /root/job.log >&2 2>/dev/null || true
	if [ "$selinux" = yes ]; then
		echo "--- AVC denials:" >&2
		denials | tail -30 >&2
	fi
	echo "--- daemon.json:" >&2
	cat /etc/docker/daemon.json >&2 2>/dev/null || true
	systemctl status docker.service docker.socket --no-pager -n 0 >&2 2>/dev/null || true
	journalctl -b -u cairn-helper -u docker --no-pager -n 40 >&2 || true
	exit 1
}
export DEBIAN_FRONTEND=noninteractive

# --- The panel: installed from the test releases, an administrator signed
# in and re-authenticated (the API helpers are those of sites.sh).
pw=vm-test-password-1
jar=/root/jar elevated=/root/elevated-at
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
	printf '%s %s\n' "$state" "$(printf '%s' "$r" | json '(d["job"].get("error") or {}).get("code", "")')"
}
# follow METHOD PATH [BODY]: a job that must succeed.
follow() {
	local id out
	id=$(start_job "$@")
	[ -n "$id" ] || fail "$1 $2 not started: $(cat /root/answer)"
	out=$(wait_job "$id")
	[ "${out%% *}" = succeeded ] || fail "$1 $2 ended $out"
}
# show: prints EXPR (argument 1) over the JSON value d on stdin; a tuple
# space-separated.
show() {
	python3 -c '
import json, sys
d = json.load(sys.stdin)
v = eval(sys.argv[1])
print(" ".join(map(str, v)) if isinstance(v, tuple) else v)' "$1"
}
# status EXPR: EXPR over the engine page's status d.
status() { api "$base/api/v1/docker/status" | show "$1"; }
# offer EXPR: EXPR over Docker's recommended line o in the software list.
offer() {
	api "$base/api/v1/software" | python3 -c '
import json, sys
d = json.load(sys.stdin)
o = next((o for s in d["software"] if s["id"] == "docker" for o in s["offers"] if o["recommended"]), {})
v = eval(sys.argv[1])
print(" ".join(map(str, v)) if isinstance(v, tuple) else v)' "$1"
}
# daemon_json EXPR: EXPR over /etc/docker/daemon.json's keys d.
daemon_json() { show "$1" </etc/docker/daemon.json; }

setup_panel() {
	echo "== ${PRETTY_NAME} (VM, Docker; $family family, SELinux enforcing: $selinux)"
	curl -fsSL "$R/latest/download/install.sh" -o /root/install.sh
	sh /root/install.sh --mirror "$R" --lang en --yes >/root/install.log 2>&1 || { tail -30 /root/install.log >&2; fail "install.sh"; }
	port=$(sed -n 's/^listen = "0.0.0.0:\([0-9]*\)"/\1/p' /etc/cairn/config.toml)
	base="https://127.0.0.1:${port}"
	entry=$(sed -n "s/^entry = [\"']\([A-Za-z0-9_-]*\)[\"']\$/\1/p" /etc/cairn/config.toml)
	for _ in $(seq 120); do curl -sk -o /dev/null "$base/api/v1/meta" && break; sleep 1; done
	local token
	token=$(grep -o 'token=[A-Za-z0-9_-]*' /root/install.log | head -1 | cut -d= -f2)
	req -X POST "$base/api/v1/setup" -d "{\"token\":\"$token\",\"username\":\"admin\",\"password\":\"$pw\",\"locale\":\"en\"}" | keep_key |
		grep_q '"username":"admin"' || fail "setup"
	elevate
	step "panel installed, administrator signed in"
}

# probe_image: an image of nothing but the links of a merged /usr
# (cairn-vm/probe:1). Its containers run this host's own programs from
# /usr, mounted read-only: crun runs one.
probe_image() {
	docker image inspect cairn-vm/probe:1 >/dev/null 2>&1 && return 0
	[ -L /bin ] && [ -L /lib ] && [ -L /lib64 ] || fail "/usr is not merged here: the probe image needs it"
	local r d
	r=$(mktemp -d)
	mkdir -p "$r/usr" "$r/etc" "$r/tmp"
	for d in bin sbin lib lib64; do ln -s "usr/$d" "$r/$d"; done
	tar -C "$r" -c . | docker import - cairn-vm/probe:1 >/dev/null || fail "docker import"
	rm -rf "$r"
}
crun() { docker run -v /usr:/usr:ro -v /etc/ld.so.cache:/etc/ld.so.cache:ro "$@"; }

# --- engine -----------------------------------------------------------------
section_engine() {
	local line origin want_origin v cfg r
	[ "$(status 'd["installed"], d["origin"], d["reachable"]')" = "False  False" ] || fail "before the install: $(status 'd')"

	# The default source: the system's docker.io where it has the line
	# (Ubuntu), Docker's repository elsewhere.
	read -r line origin <<<"$(offer 'o.get("line"), o.get("origin")')"
	want_origin=docker
	[ "$ID" != ubuntu ] || want_origin=system
	[ "$line" = 29 ] && [ "$origin" = "$want_origin" ] || fail "Docker's recommended line: $line from $origin, want 29 from $want_origin"
	follow POST /api/v1/software/docker/install "{\"line\":\"$line\"}"
	grep_q 'Wrote /etc/docker/daemon.json' /root/job.log || fail "the install did not write daemon.json: $(tail -20 /root/job.log)"
	systemctl is-active --quiet docker.service || fail "docker.service is not running after the install"
	v=$(docker version --format '{{.Server.Version}}') || fail "docker version"
	case "$v" in 29.*) ;; *) fail "the engine is $v, not 29" ;; esac
	docker compose version >/dev/null || fail "no docker compose"
	docker buildx version >/dev/null || fail "no docker buildx"
	step "Docker $v installed from $origin ($(offer 'o.get("packages")')), running; compose and buildx there"

	# The engine page.
	r=$(status 'd["installed"], d["origin"], d["reachable"], d["supported"], d["service"], d["daemonJson"]["managed"], d["settings"]["logMaxSize"], d["settings"]["logMaxFiles"]')
	[ "$r" = "True $origin True True running True 10m 3" ] || fail "the engine page after the install: $r: $(status 'd')"
	[ "$(daemon_json 'd["log-driver"], d["log-opts"]["max-size"], d["log-opts"]["max-file"]')" = "json-file 10m 3" ] ||
		fail "daemon.json: $(cat /etc/docker/daemon.json)"
	probe_image
	crun -d --name cairn-logs cairn-vm/probe:1 sleep 60 >/dev/null || fail "a container"
	cfg=$(docker inspect cairn-logs --format '{{.HostConfig.LogConfig.Type}} {{index .HostConfig.LogConfig.Config "max-size"}} {{index .HostConfig.LogConfig.Config "max-file"}}')
	[ "$cfg" = "json-file 10m 3" ] || fail "a new container's logs: $cfg"
	docker rm -f cairn-logs >/dev/null
	step "status: $(status 'd["version"], "API", d["apiVersion"], d["storageDriver"], "cgroup", d["cgroupVersion"], d["cgroupDriver"]'); default log rotation (json-file, 10m, 3) on a new container"

	# Settings: merged into daemon.json, keeping a key the panel does not
	# manage; the engine restarted runs with them.
	daemon_json 'json.dumps({**d, "max-concurrent-downloads": 4}, indent=2)' >/root/daemon.json.new
	cp /root/daemon.json.new /etc/docker/daemon.json
	follow PUT /api/v1/docker/settings '{"registryMirrors":["https://mirror.cairn.test"],"logMaxSize":"20m","logMaxFiles":5,"liveRestore":true}'
	grep_q 'Restarting Docker' /root/job.log || fail "the settings did not restart the engine: $(cat /root/job.log)"
	[ "$(daemon_json 'd["max-concurrent-downloads"], d["log-opts"]["max-size"], d["log-opts"]["max-file"], d["live-restore"], d["registry-mirrors"]')" = \
		"4 20m 5 True ['https://mirror.cairn.test']" ] || fail "daemon.json after the settings: $(cat /etc/docker/daemon.json)"
	[ "$(docker info --format '{{.LiveRestoreEnabled}} {{json .RegistryConfig.Mirrors}}')" = 'true ["https://mirror.cairn.test/"]' ] ||
		fail "docker info after the settings: $(docker info --format '{{.LiveRestoreEnabled}} {{json .RegistryConfig.Mirrors}}')"
	r=$(status 'd["settings"]["registryMirrors"], d["settings"]["liveRestore"], d["settings"]["logMaxSize"]')
	[ "$r" = "['https://mirror.cairn.test'] True 20m" ] || fail "the engine page's settings: $r"
	# Refused by the helper before anything changes: rotation for a driver
	# that does not write files.
	cp /etc/docker/daemon.json /root/daemon.json.before
	daemon_json 'json.dumps({**d, "log-driver": "journald", "log-opts": {}}, indent=2)' >/root/daemon.json.new
	cp /root/daemon.json.new /etc/docker/daemon.json
	r=$(wait_job "$(start_job PUT /api/v1/docker/settings '{"registryMirrors":[],"logMaxSize":"10m","logMaxFiles":3,"liveRestore":false}')")
	[ "$r" = "failed docker.log_driver" ] || fail "rotation with journald: $r"
	cp /root/daemon.json.before /etc/docker/daemon.json
	step "settings: mirror, rotation 20m x 5 and live restore in daemon.json (max-concurrent-downloads kept), docker info shows them; rotation refused with journald"

	# The service stops with its socket (which would start it again), and
	# starts with it.
	follow POST /api/v1/docker/service '{"action":"stop"}'
	! systemctl is-active --quiet docker.service || fail "docker.service still runs after the stop"
	! systemctl is-active --quiet docker.socket || fail "docker.socket still listens after the stop"
	[ "$(status 'd["service"], d["reachable"]')" = "stopped False" ] || fail "the engine page while stopped: $(status 'd')"
	systemctl is-active --quiet docker.service && fail "asking the engine page started the engine through its socket"
	follow POST /api/v1/docker/service '{"action":"start"}'
	systemctl is-active --quiet docker.service && systemctl is-active --quiet docker.socket || fail "not running after the start"
	follow POST /api/v1/docker/service '{"action":"restart"}'
	[ "$(status 'd["service"], d["reachable"]')" = "running True" ] || fail "the engine page after the restart: $(status 'd')"
	step "service: stopped with docker.socket (the page did not start it again), started, restarted"

	# Registry logins: none yet; a registry that does not answer refuses
	# the login, which is not kept.
	[ "$(api "$base/api/v1/docker/registries" | json 'len(d["registries"])')" = 0 ] || fail "registries: $(api "$base/api/v1/docker/registries")"
	r=$(api -X POST "$base/api/v1/docker/registries" -d '{"server":"10.0.2.2:5999","username":"cairn","password":"not-a-real-password"}' |
		json '(d.get("error") or {}).get("code", "")')
	[ "$r" = docker.login_failed ] || fail "a login to a registry that does not answer: $r"
	[ "$(api "$base/api/v1/docker/registries" | json 'len(d["registries"])')" = 0 ] || fail "a refused login was kept"
	if [ -d /var/lib/cairn-helper/docker ]; then
		[ "$(stat -c %a /var/lib/cairn-helper/docker)" = 700 ] || fail "/var/lib/cairn-helper/docker is $(stat -c %a /var/lib/cairn-helper/docker)"
	fi
	if grep -rqs not-a-real-password /var/lib/cairn /var/log/journal 2>/dev/null; then
		fail "the password of a refused login was written somewhere"
	fi
	step "registries: none; a login to a registry that does not answer refused and not kept"
	no_denials engine
}

# --- remove -----------------------------------------------------------------
section_remove() {
	local line origin gone=""
	read -r line origin <<<"$(status 'd["line"], d["origin"]')"
	follow POST /api/v1/software/docker/remove "{\"line\":\"$line\"}"
	[ "$(status 'd["installed"], d["reachable"]')" = "False False" ] || fail "after the removal: $(status 'd')"
	if [ "$origin" = docker ]; then
		if ls /etc/apt/sources.list.d/cairn-docker* /etc/yum.repos.d/cairn-docker* >/dev/null 2>&1; then
			fail "Docker's repository left after the removal"
		fi
		gone="; Docker's repository gone"
	fi
	[ -f /etc/docker/daemon.json ] || fail "daemon.json went with the packages"
	step "Docker $line from $origin removed through the panel (daemon.json kept$gone)"
	no_denials remove
}

# no_denials SECTION: on EL, SELinux denied nothing Docker or the panel did.
no_denials() {
	[ "$selinux" = yes ] || return 0
	local d
	d=$(denials)
	[ -z "$d" ] || fail "SELinux denials after $1: $d"
	step "no SELinux denials for Docker or the panel ($1)"
}

setup_panel
sections=("$@")
[ ${#sections[@]} -gt 0 ] || sections=("${SECTIONS[@]}")
for s in "${sections[@]}"; do
	[ "$s" != remove ] || continue
	declare -F "section_$s" >/dev/null || fail "no section $s"
	"section_$s"
done
section_remove
echo "== PASS: ${PRETTY_NAME} (Docker: ${sections[*]})"
