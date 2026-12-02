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
#   networks    a bridge network with a subnet and gateway of the panel's
#               choosing (overlaps with another network and with the VM's
#               own 10.0.2.0/24 refused), a container connected with an
#               alias others resolve, the network kept while a container,
#               even a stopped one, is on it, disconnected, removed; an
#               internal network; Docker's own networks kept
#   volumes     a local volume created (a taken name refused), used by a
#               container (its size and user listed), kept while a
#               container, even a stopped one, uses it, removed
#   cleanup     the disk usage and what each cleanup would free; stopped
#               containers, unused networks, dangling images and the build
#               cache removed with volumes kept; then anonymous volumes
#               only; then all unused volumes and images. It removes
#               everything unused on the VM, so it comes after the sections
#               that keep containers, images or volumes for later
#   compose     a Compose project of two services made through the panel
#               (files private, in /srv/docker), deployed, its containers
#               and logs on the page, edited and deployed again, a version
#               restored, stopped and started, taken down and deleted; a
#               project started outside the panel listed and stopped
#               through the engine, its files out of reach; on a locked
#               server (root_access = "never") a privileged service, a
#               bind mount of / and /etc/shadow as an env file refused
#   containers  a container created through the panel from an image that
#               needs no registry, with a port on 127.0.0.1, environment,
#               host directories and a volume, restart policy and limits;
#               start, stop, restart, pause; its logs (followed), resources
#               and processes; a terminal in it over the WebSocket, ended
#               with its shell when closed; rename, removal; a container
#               that does not start is removed again; the overview's count
#   images      the image list and details, removal refused while in use,
#               a pull from a registry that does not answer refused, one
#               small real pull from Docker Hub (skipped, and said so, when
#               the VM cannot reach it), pruning the dangling and then all
#               unused images
#   firewall    published ports and the panel's firewall: closed to other
#               hosts until opened from the firewall page, open after,
#               closed again; a 127.0.0.1 publish never reachable; the host
#               and other containers reach them all along; blocked addresses
#               and rules limited to sources hold; IPv4 and IPv6; a port
#               forward to another host added after Docker switched IPv4
#               forwarding on (and set iptables' FORWARD policy to DROP),
#               across restarts of Docker and of the firewall; the panel's,
#               SSH's and the apps' ports refused (with the container
#               routes). It is run after the other sections and goes on in
#               parts (see below), which probe the ports from outside the VM,
#               reboot it, and end with "remove".
#   remove      the engine uninstalled through the panel
#
# Containers run this host's own programs (probe_image): no registry is
# needed. On EL, nothing Docker or the panel did may be denied by SELinux.
#
# The firewall section ends with "== NEXT probe" (host.sh connects to the
# guest's ports 8095, 8097 and 8098 from outside the VM) and goes on in
# parts, given as the first argument after the sections:
#
#   fw-closed   8095 and 8097 closed from outside, the forward 8098 answers;
#               8095 opened from the firewall page
#   fw-opened   8095 answers from outside, 8097 not; closed again; a reboot
#   fw-booted   after the reboot: the guard and the forwards' rules back in
#               place before anyone asks
#   fw-final    8095 closed from outside, 8098 answers; cleaned up, "remove"
set -euo pipefail
grep_q() { grep "$@" >/dev/null; }
R=http://10.0.2.2:8080/releases
. /etc/os-release
step() { printf '  - %s\n' "$*"; }
SECTIONS=(engine containers images compose networks volumes cleanup firewall)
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
	avcs | grep -E 'comm="(dockerd|containerd|containerd-shim[^"]*|runc|docker|docker-proxy|cairn-helper|cairn-web|nft|iptables|xtables-nft-mul)"' || true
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
	# Run again in a VM kept after a failure (HOLD_ON_FAIL): the panel and
	# its administrator are there already.
	if [ -s /etc/cairn/config.toml ] && [ -s "$jar.key" ]; then
		port=$(sed -n 's/^listen = "0.0.0.0:\([0-9]*\)"/\1/p' /etc/cairn/config.toml)
		base="https://127.0.0.1:${port}"
		entry=$(sed -n "s/^entry = [\"']\([A-Za-z0-9_-]*\)[\"']\$/\1/p" /etc/cairn/config.toml)
		if req "$base/api/v1/auth/me" | grep_q '"username":"admin"'; then
			elevate
			step "panel installed before, administrator signed in again"
			return 0
		fi
	fi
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

# need_engine: Docker installed through the panel and running, for a
# section run without the engine section before it.
need_engine() {
	local line
	[ "$(status 'd["reachable"], d["supported"]')" = "True True" ] && return 0
	line=$(offer 'o.get("line")')
	follow POST /api/v1/software/docker/install "{\"line\":\"$line\"}"
	[ "$(status 'd["reachable"], d["supported"]')" = "True True" ] || fail "Docker does not answer after the install: $(status 'd')"
	step "Docker $line installed through the panel"
}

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

# errcode: the error code of the API's answer on stdin ("" for none).
errcode() { json '(d.get("error") or {}).get("code", "")'; }
# audited ACTION: the results of the audit entries of ACTION (a prefix),
# newest first ("ok docker.network_in_use ...").
audited() { api "$base/api/v1/audit?action=$1&limit=20" | show '" ".join(e["result"] for e in d["entries"])'; }

# --- networks ---------------------------------------------------------------
section_networks() {
	local r ip
	probe_image
	r=$(api "$base/api/v1/docker/networks" | show '" ".join(sorted(n["name"] for n in d["networks"] if n["builtin"]))')
	[ "$r" = "bridge host none" ] || fail "Docker's own networks as listed: $r"

	# Created with a subnet and gateway of the panel's choosing.
	r=$(api -X POST "$base/api/v1/docker/networks" \
		-d '{"name":"cairn-net1","subnet":"172.31.250.0/24","gateway":"172.31.250.254","labels":{"cairn.test":"d4"}}' | show 'd.get("name"), d.get("driver")')
	[ "$r" = "cairn-net1 bridge" ] || fail "creating cairn-net1: $r"
	r=$(docker network inspect cairn-net1 --format '{{range .IPAM.Config}}{{.Subnet}} {{.Gateway}}{{end}} {{.Driver}} {{.Internal}} {{index .Labels "cairn.test"}}')
	[ "$r" = "172.31.250.0/24 172.31.250.254 bridge false d4" ] || fail "cairn-net1 as Docker has it: $r"
	# Refused: a subnet inside cairn-net1's, the VM's own network (QEMU's
	# 10.0.2.0/24), a name taken, Docker's own bridge.
	r=$(api -X POST "$base/api/v1/docker/networks" -d '{"name":"cairn-net2","subnet":"172.31.250.128/25"}' | errcode)
	[ "$r" = docker.subnet_overlap ] || fail "an overlapping subnet: $r"
	r=$(api -X POST "$base/api/v1/docker/networks" -d '{"name":"cairn-net2","subnet":"10.0.0.0/16"}' | errcode)
	[ "$r" = docker.subnet_host ] || fail "a subnet over the VM's own network: $r"
	r=$(api -X POST "$base/api/v1/docker/networks" -d '{"name":"cairn-net1"}' | errcode)
	[ "$r" = docker.network_exists ] || fail "a taken name: $r"
	r=$(api -X DELETE "$base/api/v1/docker/networks/bridge" | errcode)
	[ "$r" = docker.network_builtin ] || fail "removing bridge: $r"
	docker network inspect cairn-net2 >/dev/null 2>&1 && fail "a refused network was created"
	step "networks: cairn-net1 with 172.31.250.0/24 (gateway .254); an overlapping subnet, one over the VM's own 10.0.2.0/24, a taken name and removing bridge refused"

	# A container joins with an alias: an address in the subnet, a name
	# the network's other containers resolve.
	crun -d --name cairn-netc cairn-vm/probe:1 sleep 600 >/dev/null || fail "a container"
	api -X POST "$base/api/v1/docker/networks/cairn-net1/connect" -d '{"container":"cairn-netc","alias":"web"}' >/root/answer
	grep_q '^{}' /root/answer || fail "connecting cairn-netc: $(cat /root/answer)"
	ip=$(docker inspect cairn-netc --format '{{(index .NetworkSettings.Networks "cairn-net1").IPAddress}}')
	case "$ip" in 172.31.250.*) ;; *) fail "cairn-netc's address on cairn-net1: '$ip'" ;; esac
	r=$(api "$base/api/v1/docker/networks" |
		show 'next(((c["name"], c["ipv4"], ",".join(c["aliases"])) for n in d["networks"] if n["name"] == "cairn-net1" for c in n["containers"]), ())')
	case "$r" in "cairn-netc $ip "*web*) ;; *) fail "cairn-net1's containers as listed: $r" ;; esac
	r=$(crun --rm --network cairn-net1 cairn-vm/probe:1 getent hosts web) || fail "the alias web does not resolve on cairn-net1"
	[ "${r%% *}" = "$ip" ] || fail "the alias web resolves to '$r', not $ip"

	# Kept while a container is on it, even a stopped one.
	r=$(api -X DELETE "$base/api/v1/docker/networks/cairn-net1" | errcode)
	[ "$r" = docker.network_in_use ] || fail "removing cairn-net1 with a container on it: $r"
	docker stop -t 1 cairn-netc >/dev/null
	r=$(api -X DELETE "$base/api/v1/docker/networks/cairn-net1" | errcode)
	[ "$r" = docker.network_in_use ] || fail "removing cairn-net1 with a stopped container on it: $r"
	api -X POST "$base/api/v1/docker/networks/cairn-net1/disconnect" -d '{"container":"cairn-netc"}' >/root/answer
	grep_q '^{}' /root/answer || fail "disconnecting cairn-netc: $(cat /root/answer)"
	docker inspect cairn-netc --format '{{json .NetworkSettings.Networks}}' | grep_q '"cairn-net1"' && fail "cairn-netc is still on cairn-net1"
	api -X DELETE "$base/api/v1/docker/networks/cairn-net1" >/root/answer
	grep_q '^{}' /root/answer || fail "removing cairn-net1: $(cat /root/answer)"
	docker network inspect cairn-net1 >/dev/null 2>&1 && fail "cairn-net1 is still there"
	docker rm -f cairn-netc >/dev/null

	# An internal network: no route out.
	r=$(api -X POST "$base/api/v1/docker/networks" -d '{"name":"cairn-net3","internal":true}' | show 'd.get("internal")')
	[ "$r" = True ] || fail "creating an internal network: $r"
	[ "$(docker network inspect cairn-net3 --format '{{.Internal}}')" = true ] || fail "cairn-net3 is not internal"
	api -X DELETE "$base/api/v1/docker/networks/cairn-net3" | grep_q '^{}' || fail "removing cairn-net3"
	r=$(audited docker.network.remove)
	case "$r" in "ok ok docker.network_in_use docker.network_in_use docker.network_builtin"*) ;; *) fail "the audit of the removals: $r" ;; esac
	step "networks: cairn-netc connected with alias web ($ip, resolved by another container), cairn-net1 kept while it was on it (stopped too), disconnected, removed; an internal network; audited"
	no_denials networks
}

# --- volumes ----------------------------------------------------------------
section_volumes() {
	local r
	probe_image
	r=$(api -X POST "$base/api/v1/docker/volumes" -d '{"name":"cairn-vol1","labels":{"cairn.test":"d4"}}' | show 'd.get("name"), d.get("driver")')
	[ "$r" = "cairn-vol1 local" ] || fail "creating cairn-vol1: $r"
	r=$(docker volume inspect cairn-vol1 --format '{{.Driver}} {{index .Labels "cairn.test"}} {{len .Options}}')
	[ "$r" = "local d4 0" ] || fail "cairn-vol1 as Docker has it: $r"
	r=$(api -X POST "$base/api/v1/docker/volumes" -d '{"name":"cairn-vol1"}' | errcode)
	[ "$r" = docker.volume_exists ] || fail "a taken name: $r"
	# Driver options (a bind of a host directory) are not taken at all.
	r=$(api -X POST "$base/api/v1/docker/volumes" -d '{"name":"cairn-vol2","driverOpts":{"type":"none","o":"bind","device":"/"}}' | errcode)
	[ "$r" = request.invalid_json ] || fail "a volume with driver options: $r"
	docker volume inspect cairn-vol2 >/dev/null 2>&1 && fail "cairn-vol2 was created"

	# Used by a container that writes into it: its size and user listed.
	crun -d --name cairn-volc -v cairn-vol1:/data cairn-vm/probe:1 sh -c 'head -c 300000 /dev/zero >/data/blob && sleep 600' >/dev/null ||
		fail "a container on cairn-vol1"
	for _ in $(seq 30); do docker exec cairn-volc test -s /data/blob 2>/dev/null && break; sleep 1; done
	r=$(api "$base/api/v1/docker/volumes" |
		show 'next(((v["refCount"], v["size"] >= 300000, ",".join(u["name"] + ":" + u["destination"] for u in v["users"])) for v in d["volumes"] if v["name"] == "cairn-vol1"), ())')
	[ "$r" = "1 True cairn-volc:/data" ] || fail "cairn-vol1 as listed: $r"

	# Kept while a container uses it, even a stopped one.
	r=$(api -X DELETE "$base/api/v1/docker/volumes/cairn-vol1" | errcode)
	[ "$r" = docker.volume_in_use ] || fail "removing cairn-vol1 in use: $r"
	docker stop -t 1 cairn-volc >/dev/null
	r=$(api -X DELETE "$base/api/v1/docker/volumes/cairn-vol1" | errcode)
	[ "$r" = docker.volume_in_use ] || fail "removing cairn-vol1 used by a stopped container: $r"
	docker volume inspect cairn-vol1 >/dev/null 2>&1 || fail "cairn-vol1 went while in use"
	docker rm -f cairn-volc >/dev/null
	api -X DELETE "$base/api/v1/docker/volumes/cairn-vol1" >/root/answer
	grep_q '^{}' /root/answer || fail "removing cairn-vol1: $(cat /root/answer)"
	docker volume inspect cairn-vol1 >/dev/null 2>&1 && fail "cairn-vol1 is still there"
	r=$(api -X DELETE "$base/api/v1/docker/volumes/cairn-vol1" | errcode)
	[ "$r" = docker.volume_not_found ] || fail "removing cairn-vol1 again: $r"
	r=$(audited docker.volume.remove)
	case "$r" in "docker.volume_not_found ok docker.volume_in_use docker.volume_in_use"*) ;; *) fail "the audit of the removals: $r" ;; esac
	step "volumes: cairn-vol1 created (no driver options taken), used by cairn-volc (size and user listed), kept while used (stopped too), removed; audited"
	no_denials volumes
}

# --- cleanup ----------------------------------------------------------------
section_cleanup() {
	local r anon dangling dir
	probe_image
	# What a cleanup removes: a stopped container, a network nobody is on,
	# a dangling image (a tag imported twice), an anonymous volume left by
	# a removed container, and a named volume nothing uses.
	crun --name cairn-stopped cairn-vm/probe:1 true || fail "a stopped container"
	crun --name cairn-anon -v /anon cairn-vm/probe:1 true || fail "a container with an anonymous volume"
	anon=$(docker inspect cairn-anon --format '{{range .Mounts}}{{.Name}}{{end}}')
	docker rm cairn-anon >/dev/null
	docker volume inspect "$anon" --format '{{index .Labels "com.docker.volume.anonymous"}}' >/dev/null || fail "no anonymous volume $anon"
	docker volume create cairn-keep >/dev/null
	docker network create cairn-unused >/dev/null
	dir=$(mktemp -d)
	printf one >"$dir/f"
	dangling=$(tar -C "$dir" -c . | docker import - cairn-vm/dangling:1) || fail "docker import"
	printf two >"$dir/f"
	tar -C "$dir" -c . | docker import - cairn-vm/dangling:1 >/dev/null || fail "docker import"
	rm -rf "$dir"
	[ -z "$(docker image inspect "$dangling" --format '{{join .RepoTags ","}}' | grep -v '<none>')" ] || fail "$dangling still has a tag"

	r=$(api "$base/api/v1/docker/cleanup" | show '(d["prune"]["containers"]["count"] >= 1, d["prune"]["networks"]["count"] >= 1,
		d["prune"]["danglingImages"]["count"] >= 1, d["prune"]["anonymousVolumes"]["count"] >= 1, d["prune"]["unusedVolumes"]["count"] >= 2,
		d["volumes"]["count"] >= 2, d["images"]["count"] >= 2)')
	[ "$r" = "True True True True True True True" ] || fail "the cleanup preview: $(api "$base/api/v1/docker/cleanup")"
	step "cleanup preview: $(api "$base/api/v1/docker/cleanup" | show '" · ".join(k + " " + str(v["count"]) for k, v in d["prune"].items())')"

	# Stopped containers, unused networks, dangling images, the build
	# cache; volumes kept.
	follow POST /api/v1/docker/cleanup '{"containers":true,"networks":true,"images":"dangling","buildCache":true,"volumes":""}'
	grep_q 'cairn-stopped' /root/job.log || fail "the cleanup's log does not name cairn-stopped: $(cat /root/job.log)"
	grep_q 'Freed .* in all' /root/job.log || fail "the cleanup's log does not say what it freed: $(cat /root/job.log)"
	docker container inspect cairn-stopped >/dev/null 2>&1 && fail "cairn-stopped is still there"
	docker network inspect cairn-unused >/dev/null 2>&1 && fail "cairn-unused is still there"
	docker image inspect "$dangling" >/dev/null 2>&1 && fail "the dangling image $dangling is still there"
	docker image inspect cairn-vm/probe:1 >/dev/null 2>&1 || fail "removing dangling images took a tagged one"
	docker volume inspect "$anon" >/dev/null 2>&1 || fail "volumes went without being asked for"
	docker volume inspect cairn-keep >/dev/null 2>&1 || fail "cairn-keep went without being asked for"
	step "cleanup: stopped containers, unused networks, dangling images and the build cache removed ($(sed -n 's/.*Freed \(.*\) in all.*/\1/p' /root/job.log)); volumes and tagged images kept"

	# Anonymous volumes only: the named one stays.
	follow POST /api/v1/docker/cleanup '{"containers":false,"networks":false,"images":"","buildCache":false,"volumes":"anonymous"}'
	docker volume inspect "$anon" >/dev/null 2>&1 && fail "the anonymous volume is still there"
	docker volume inspect cairn-keep >/dev/null 2>&1 || fail "a named volume went with the anonymous ones"
	# All unused volumes (Docker 23 and later keep named ones unless told
	# "all") and all unused images.
	follow POST /api/v1/docker/cleanup '{"containers":false,"networks":false,"images":"all","buildCache":false,"volumes":"all"}'
	grep_q 'named ones too' /root/job.log || fail "the cleanup's log: $(cat /root/job.log)"
	docker volume inspect cairn-keep >/dev/null 2>&1 && fail "cairn-keep is still there"
	docker image inspect cairn-vm/probe:1 >/dev/null 2>&1 && fail "an unused tagged image survived the cleanup of all unused images"
	r=$(api "$base/api/v1/audit?action=docker.prune&limit=3" | show 'len([e for e in d["entries"] if e["result"] == "ok"])')
	[ "$r" = 3 ] || fail "the cleanups' audit: $(api "$base/api/v1/audit?action=docker.prune&limit=3")"
	step "cleanup: anonymous volumes only (cairn-keep kept), then all unused volumes and images; audited"
	no_denials cleanup
}

# --- compose ----------------------------------------------------------------
# compose_body NAME FILE ENV [BASE]: the JSON body of a project's files:
# its name (left out when ""), the compose file's content, .env's text and
# the hash the files were read with (left out when "").
compose_body() {
	python3 -c 'import json, sys
name, path, env, base = sys.argv[1:5]
body = {"compose": open(path).read(), "env": env}
if name:
    body["name"] = name
if base:
    body["base"] = base
print(json.dumps(body))' "$1" "$2" "$3" "${4:-}"
}
# project NAME EXPR: EXPR over the project p of the list (None when it is
# not listed).
project() {
	api "$base/api/v1/docker/compose" | python3 -c '
import json, sys
p = next((p for p in json.load(sys.stdin)["projects"] if p["name"] == sys.argv[1]), None)
v = eval(sys.argv[2])
print(" ".join(map(str, v)) if isinstance(v, tuple) else v)' "$1" "$2"
}
# states NAME: the project's containers, service=state, by service.
states() { docker ps -a --filter "label=com.docker.compose.project=$1" --format '{{.Label "com.docker.compose.service"}}={{.State}}' | sort | tr '\n' ' '; }
# compose_logs NAME QUERY: the project's log lines on the page, "service text".
compose_logs() { api "$base/api/v1/docker/compose/$1/logs?$2" | show '"\n".join(l["service"] + " " + l["text"] for l in d["lines"])'; }
# wait_log NAME SERVICE TEXT: until the service's log on the page has TEXT.
wait_log() {
	for _ in $(seq 30); do
		compose_logs "$1" "service=$2&tail=20" | grep_q "$3" && return 0
		sleep 1
	done
	fail "$1's $2 did not log $3: $(compose_logs "$1" "service=$2&tail=20")"
}
# locked_refusal FILE: what the panel answers to a new project of that
# compose file: "<error code> <what>".
locked_refusal() {
	api -X POST "$base/api/v1/docker/compose" -d "$(compose_body locked "$1" '')" | show '(d["error"]["code"], d["error"]["params"].get("what"))'
}
# root_access VALUE: [security] root_access in the panel's configuration
# ("" removes it); the helper restarts to read it.
root_access() {
	sed -i '/^root_access = /d' /etc/cairn/config.toml
	if [ -n "$1" ]; then
		if grep -q '^\[security\]' /etc/cairn/config.toml; then
			sed -i "/^\[security\]/a root_access = \"$1\"" /etc/cairn/config.toml
		else
			printf '\n[security]\nroot_access = "%s"\n' "$1" >>/etc/cairn/config.toml
		fi
	fi
	systemctl restart cairn-helper.service
	for _ in $(seq 30); do
		api "$base/api/v1/docker/compose" | grep_q '"projects"' && return 0
		sleep 1
	done
	fail "the Compose list does not answer after the helper's restart"
}

section_compose() {
	local r base0 id dir=/srv/docker/shop
	need_engine
	probe_image
	# Two services of the host's own programs (no registry): a web server
	# published on 127.0.0.1 and a worker that logs what .env says.
	mkdir -p /root/compose
	cat >/root/compose/shop.yaml <<'EOF'
services:
  web:
    image: cairn-vm/probe:1
    pull_policy: never
    command: ["python3", "-m", "http.server", "8000", "--bind", "0.0.0.0", "--directory", "/www"]
    ports:
      - "127.0.0.1:18080:8000"
    volumes:
      - /usr:/usr:ro
      - /etc/ld.so.cache:/etc/ld.so.cache:ro
      - ./www:/www:ro
  worker:
    image: cairn-vm/probe:1
    pull_policy: never
    command: ["sh", "-c", "while :; do echo \"worker says $${MSG}\"; sleep 1; done"]
    environment:
      MSG: ${MSG}
    volumes:
      - /usr:/usr:ro
      - /etc/ld.so.cache:/etc/ld.so.cache:ro
EOF
	sed 's/worker says/worker now says/' /root/compose/shop.yaml >/root/compose/shop2.yaml

	# Made through the panel: its directory and files root's, .env private.
	r=$(api -X POST "$base/api/v1/docker/compose" -d "$(compose_body shop /root/compose/shop.yaml $'MSG=tick\n')")
	printf '%s' "$r" | grep_q '"hash"' || fail "create: $r"
	[ "$(stat -c '%U %a' $dir) $(stat -c %a $dir/compose.yaml) $(stat -c %a $dir/.env)" = "root 750 640 600" ] ||
		fail "the project's files: $(stat -c '%n %U %a' $dir $dir/compose.yaml $dir/.env)"
	[ "$(stat -c %a /var/lib/cairn-helper/compose)" = 700 ] || fail "/var/lib/cairn-helper/compose is $(stat -c %a /var/lib/cairn-helper/compose)"
	mkdir -p $dir/www
	echo cairn-compose >$dir/www/index.html
	[ "$(project shop 'p["panel"], p["state"], [s["name"] for s in p["services"]]')" = "True none ['web', 'worker']" ] ||
		fail "the new project: $(project shop 'p')"
	# A directory the panel did not make is not taken over.
	mkdir -p /srv/docker/other
	r=$(api -X POST "$base/api/v1/docker/compose" -d '{"name":"other","compose":"services: {}\n","env":""}' | show 'd["error"]["code"]')
	[ "$r" = docker.compose_dir_exists ] || fail "a directory there already: $r"
	rmdir /srv/docker/other
	# Compose refuses a broken file; nothing changes.
	base0=$(api "$base/api/v1/docker/compose/shop" | show 'd["hash"]')
	printf 'services:\n  web: [\n' >/root/compose/bad.yaml
	r=$(api -X PUT "$base/api/v1/docker/compose/shop" -d "$(compose_body '' /root/compose/bad.yaml '' "$base0")" | show 'd["error"]["code"]')
	[ "$r" = docker.compose_invalid ] || fail "a broken file: $r"
	[ "$(api "$base/api/v1/docker/compose/shop" | show 'd["hash"], len(d["versions"])')" = "$base0 0" ] || fail "the broken file changed something"
	step "project shop made through the panel ($dir root's 0750, .env 0600); a directory not made by the panel and a broken file refused"

	follow POST /api/v1/docker/compose/shop/deploy '{"pull":false,"recreate":false,"openPorts":false}'
	grep_q 'Checking /srv/docker/shop/compose.yaml' /root/job.log || fail "the deployment did not check the files: $(cat /root/job.log)"
	[ "$(states shop)" = "web=running worker=running " ] || fail "after the deployment: $(states shop)"
	[ "$(project shop 'p["state"], p["running"], p["total"], p.get("changed", False)')" = "running 2 2 False" ] || fail "the list: $(project shop 'p')"
	r=$(docker ps -q --filter label=com.docker.compose.project=shop --filter label=com.docker.compose.service=web)
	[ "$(docker inspect "$r" --format '{{index .Config.Labels "com.docker.compose.project.working_dir"}}')" = $dir ] || fail "the working directory label"
	for _ in $(seq 30); do
		[ "$(curl -s -m 2 http://127.0.0.1:18080/ || true)" = cairn-compose ] && break
		sleep 1
	done
	[ "$(curl -s -m 2 http://127.0.0.1:18080/ || true)" = cairn-compose ] || fail "the published port does not answer"
	wait_log shop worker 'worker says tick'
	compose_logs shop "tail=50" | grep_q '^web .*GET / ' || fail "the web server's log: $(compose_logs shop tail=50)"
	step "deployed: web on 127.0.0.1:18080 and worker running, the logs of both on the page"

	# Edited and deployed again; the earlier files are kept as a version.
	r=$(api -X PUT "$base/api/v1/docker/compose/shop" -d "$(compose_body '' /root/compose/shop2.yaml $'MSG=tock\n' "$base0")")
	printf '%s' "$r" | grep_q '"changed":true' || fail "save: $r"
	[ "$(project shop 'p.get("changed", False)')" = True ] || fail "not marked changed: $(project shop 'p')"
	r=$(api -X PUT "$base/api/v1/docker/compose/shop" -d "$(compose_body '' /root/compose/shop2.yaml '' "$base0")" | show 'd["error"]["code"]')
	[ "$r" = docker.compose_changed ] || fail "a save from stale files: $r"
	follow POST /api/v1/docker/compose/shop/deploy '{"pull":false,"recreate":false,"openPorts":false}'
	wait_log shop worker 'worker now says tock'
	[ "$(project shop 'p.get("changed", False)')" = False ] || fail "still marked changed after the deployment"
	id=$(api "$base/api/v1/docker/compose/shop" | show 'd["versions"][0]["id"]')
	r=$(api "$base/api/v1/docker/compose/shop/versions/$id" | show 'd["env"]')
	[ "$r" = "MSG=tick" ] || fail "the kept version's .env: $r"
	# Restored (checked as a save is), deployed again.
	r=$(api -X POST "$base/api/v1/docker/compose/shop/versions/$id/restore" -d "{\"base\":\"$(api "$base/api/v1/docker/compose/shop" | show 'd["hash"]')\"}")
	printf '%s' "$r" | grep_q '"changed":true' || fail "restore: $r"
	follow POST /api/v1/docker/compose/shop/deploy '{"pull":false,"recreate":true,"openPorts":false}'
	wait_log shop worker 'worker says tick'
	[ "$(api "$base/api/v1/docker/compose/shop" | show 'len(d["versions"])')" = 2 ] || fail "the versions after the restore"
	step "edited and deployed again (worker now says tock), a save from stale files refused, the first version restored and deployed"

	follow POST /api/v1/docker/compose/shop/control '{"action":"stop"}'
	[ "$(states shop)" = "web=exited worker=exited " ] || fail "after the stop: $(states shop)"
	[ "$(project shop 'p["state"]')" = stopped ] || fail "the list after the stop: $(project shop 'p')"
	follow POST /api/v1/docker/compose/shop/control '{"action":"start"}'
	[ "$(states shop)" = "web=running worker=running " ] || fail "after the start: $(states shop)"
	follow POST /api/v1/docker/compose/shop/control '{"action":"restart"}'
	[ "$(states shop)" = "web=running worker=running " ] || fail "after the restart: $(states shop)"
	step "stopped, started and restarted"

	# A project started outside the panel: listed, stopped through the
	# engine; its files are not the panel's to change.
	mkdir -p /root/legacy
	sed -n '/^  worker:/,$p' /root/compose/shop.yaml | sed '1i services:' >/root/legacy/compose.yaml
	MSG=legacy docker compose -p legacy -f /root/legacy/compose.yaml up -d >/root/legacy.log 2>&1 || fail "docker compose up of legacy: $(cat /root/legacy.log)"
	[ "$(project legacy 'p["panel"], p["dir"], p["running"]')" = "False /root/legacy 1" ] || fail "the project started outside: $(project legacy 'p')"
	r=$(api -X PUT "$base/api/v1/docker/compose/legacy" -d "$(compose_body '' /root/legacy/compose.yaml '' "$base0")" | show 'd["error"]["code"]')
	[ "$r" = docker.compose_external ] || fail "saving the project started outside: $r"
	follow POST /api/v1/docker/compose/legacy/control '{"action":"stop"}'
	[ "$(states legacy)" = "worker=exited " ] || fail "the project started outside after the stop: $(states legacy)"
	docker compose -p legacy -f /root/legacy/compose.yaml down >/dev/null 2>&1 || true
	step "a project started outside the panel listed and stopped through the engine; saving its files refused"

	# Down, then delete: the containers, the directory and the versions go.
	follow POST /api/v1/docker/compose/shop/down '{"volumes":true}'
	[ -z "$(states shop)" ] || fail "containers left after the down: $(states shop)"
	[ "$(project shop 'p["state"]')" = none ] || fail "the list after the down: $(project shop 'p')"
	follow DELETE "/api/v1/docker/compose/shop?volumes=true"
	[ ! -e $dir ] && [ ! -e /var/lib/cairn-helper/compose/shop ] || fail "left after the delete: $(ls -d $dir /var/lib/cairn-helper/compose/shop 2>&1)"
	[ "$(project shop 'p')" = None ] || fail "still listed after the delete"
	step "taken down (containers and networks gone), deleted (directory and versions gone)"

	# A locked server refuses what would give root on the host.
	root_access never
	printf 'services:\n  x:\n    image: cairn-vm/probe:1\n    privileged: true\n' >/root/compose/privileged.yaml
	printf 'services:\n  x:\n    image: cairn-vm/probe:1\n    volumes:\n      - /:/host\n' >/root/compose/root.yaml
	printf 'services:\n  x:\n    image: cairn-vm/probe:1\n    env_file: /etc/shadow\n' >/root/compose/shadow.yaml
	r=$(locked_refusal /root/compose/privileged.yaml)
	[ "$r" = "docker.compose_locked privileged" ] || fail "locked, a privileged service: $r"
	r=$(locked_refusal /root/compose/root.yaml)
	[ "$r" = "docker.compose_locked mount" ] || fail "locked, a bind mount of /: $r"
	r=$(locked_refusal /root/compose/shadow.yaml)
	[ "$r" = "docker.compose_locked env_file" ] || fail "locked, /etc/shadow as an env file: $r"
	[ ! -e /srv/docker/locked ] || fail "a refused project left its directory"
	root_access ""
	step "root_access = never: a privileged service, a bind mount of / and /etc/shadow as an env file refused"
	no_denials compose
}

# ticket PATH: PATH with a one-time ticket, as the page opens a WebSocket.
ticket() { printf '%s?ticket=%s' "$1" "$(api -X POST "$base/api/v1/auth/tickets" -d "{\"path\":\"$1\"}" | json 'd["ticket"]')"; }
# container NAME EXPR: EXPR over the panel's list entry c of the container
# NAME ("" when there is none).
container() {
	api "$base/api/v1/docker/containers" | python3 -c '
import json, sys
d = json.load(sys.stdin)
c = next((c for c in d.get("containers", []) if c["name"] == sys.argv[1]), None)
v = eval(sys.argv[2]) if c else ""
print(" ".join(map(str, v)) if isinstance(v, tuple) else v)' "$1" "$2"
}
# no_error WHAT ANSWER: the panel's answer carries no error.
no_error() {
	case "$2" in *'"error"'*) fail "$1: $2" ;; esac
}
# The mounts that let the probe image run this host's programs.
probe_mounts='{"type":"bind","source":"/usr","target":"/usr","readOnly":true},{"type":"bind","source":"/etc/ld.so.cache","target":"/etc/ld.so.cache","readOnly":true}'

# --- containers -------------------------------------------------------------
section_containers() {
	local id r sid out cfg started last want_run want_all
	need_engine
	probe_image
	mkdir -p /srv/docker/cairn-test/www
	echo cairn-test-page >/srv/docker/cairn-test/www/index.html

	# Created through the panel: a web server on 127.0.0.1:18080 serving a
	# host directory, with environment, a named volume, restart policy,
	# limits and a label.
	follow POST /api/v1/docker/containers '{"image":"cairn-vm/probe:1","name":"cairn-web",
		"command":["python3","-m","http.server","8000","--directory","/www"],
		"env":["CAIRN_TEST=hello-env","CAIRN_SECRET=vm-secret-value-1"],
		"ports":[{"hostIp":"127.0.0.1","hostPort":18080,"containerPort":8000,"protocol":"tcp"}],
		"mounts":['"$probe_mounts"',{"type":"bind","source":"/srv/docker/cairn-test/www","target":"/www","readOnly":true},
			{"type":"volume","source":"cairn-test-data","target":"/data"}],
		"restart":"unless-stopped","memory":134217728,"cpus":0.5,"labels":{"org.cairn.test":"containers"},"start":true}'
	read -r id r <<<"$(container cairn-web 'c["id"], c["state"]')"
	[ -n "$id" ] && [ "$r" = running ] || fail "the new container in the panel's list: $id $r"
	[ "$(container cairn-web '[(p.get("ip"), p.get("publicPort"), p["privatePort"]) for p in c["ports"]]')" = "[('127.0.0.1', 18080, 8000)]" ] ||
		fail "its ports: $(container cairn-web 'c["ports"]')"
	for _ in $(seq 30); do curl -fs -m 3 http://127.0.0.1:18080/ | grep_q cairn-test-page && break; sleep 1; done
	curl -fs -m 3 http://127.0.0.1:18080/ | grep_q cairn-test-page || fail "the published port does not serve the host directory"
	cfg=$(docker inspect cairn-web --format '{{.HostConfig.RestartPolicy.Name}} {{.HostConfig.Memory}} {{.HostConfig.NanoCpus}} {{index .Config.Labels "org.cairn.test"}} {{.HostConfig.Privileged}} {{if .HostConfig.CapAdd}}{{len .HostConfig.CapAdd}}{{else}}0{{end}}')
	[ "$cfg" = "unless-stopped 134217728 500000000 containers false 0" ] || fail "the container as Docker has it: $cfg"
	[ "$(docker exec cairn-web printenv CAIRN_TEST)" = hello-env ] || fail "its environment"
	docker volume inspect cairn-test-data >/dev/null || fail "the named volume was not made"
	r=$(api "$base/api/v1/docker/containers/$id" | show '"CAIRN_SECRET=vm-secret-value-1" in d["env"], len(d["mounts"]), d["restartPolicy"]')
	[ "$r" = "True 4 unless-stopped" ] || fail "the container's details: $r"
	step "created through the panel: a web server on 127.0.0.1:18080 from a host directory, environment, a named volume, restart unless stopped, 128 MiB and half a CPU"

	# Start, stop and the rest.
	act() {
		no_error "container $1" "$(api -X POST "$base/api/v1/docker/containers/$id/action" -d "{\"action\":\"$1\"${2:+,\"timeout\":$2}}")"
	}
	dstate() { docker inspect cairn-web --format '{{.State.Status}}'; }
	act stop 5
	[ "$(dstate)" = exited ] && [ "$(container cairn-web 'c["state"]')" = exited ] || fail "after the stop: $(dstate)"
	act start
	[ "$(dstate)" = running ] || fail "after the start: $(dstate)"
	started=$(docker inspect cairn-web --format '{{.State.StartedAt}}')
	act restart 2
	[ "$(docker inspect cairn-web --format '{{.State.StartedAt}}')" != "$started" ] || fail "the restart did not restart it"
	act pause
	[ "$(dstate)" = paused ] && [ "$(container cairn-web 'c["state"]')" = paused ] || fail "after the pause: $(dstate)"
	! curl -fs -m 3 -o /dev/null http://127.0.0.1:18080/ || fail "a paused container answered"
	act unpause
	[ "$(dstate)" = running ] || fail "after resuming: $(dstate)"
	for _ in $(seq 30); do curl -fs -m 3 -o /dev/null http://127.0.0.1:18080/ && break; sleep 1; done
	step "stop (5 s timeout), start, restart, pause and resume through the panel"

	# Logs: the server logs each request to stderr; following asks for
	# what came after the last line.
	curl -fs -m 3 -o /dev/null http://127.0.0.1:18080/?first=1 || fail "the server after resuming"
	r=$(api "$base/api/v1/docker/containers/$id/logs?tail=100")
	[ "$(printf '%s' "$r" | show 'any(l["stream"] == "stderr" and "GET /?first=1" in l["text"] and l["time"] for l in d["lines"])')" = True ] ||
		fail "the logs: $r"
	last=$(printf '%s' "$r" | show 'd["lines"][-1]["time"]')
	sleep 1
	curl -fs -m 3 -o /dev/null http://127.0.0.1:18080/?follow=1 || true
	sleep 1
	r=$(api "$base/api/v1/docker/containers/$id/logs?since=$last")
	[ "$(printf '%s' "$r" | show "any('follow=1' in l['text'] for l in d['lines']) and all(l['time'] > '$last' for l in d['lines'])")" = True ] ||
		fail "following the logs from $last: $r"
	step "logs with their times and streams; following from the last line"

	# Resources and processes.
	r=$(api "$base/api/v1/docker/containers/$id/stats" | show 'd["running"], d["memoryLimit"], d["pids"] > 0, d["onlineCpus"] > 0')
	[ "$r" = "True 134217728 True True" ] || fail "the resources: $r"
	r=$(api "$base/api/v1/docker/containers/$id/processes" | show 'any("http.server" in " ".join(p) for p in d["processes"])')
	[ "$r" = True ] || fail "the processes: $(api "$base/api/v1/docker/containers/$id/processes")"
	step "resources (memory limit 128 MiB) and processes"

	# A terminal in the container, over the WebSocket as the page opens it;
	# closing it ends its shell, which the engine would leave running.
	sid=$(api -X POST "$base/api/v1/docker/containers/$id/terminals" -d '{"shell":"/bin/sh","cols":80,"rows":24}' | json 'd.get("id", "")')
	[ -n "$sid" ] || fail "no terminal: $(api "$base/api/v1/docker/terminals")"
	out=$(python3 -I /tmp/ws.py "${base/https:/wss:}$(ticket "/api/v1/docker/terminals/$sid/ws")" "$jar" 'echo "x${CAIRN_TEST}x"\n' 'xhello-envx') ||
		fail "the container terminal: $out"
	docker top cairn-web -o pid,args | grep_q '/bin/sh' || fail "no shell in the container while the terminal is open"
	api -X DELETE "$base/api/v1/docker/terminals/$sid" >/dev/null
	for _ in $(seq 20); do docker top cairn-web -o pid,args | grep_q '/bin/sh' || break; sleep 1; done
	! docker top cairn-web -o pid,args | grep_q '/bin/sh' || fail "the terminal's shell outlived it: $(docker top cairn-web -o pid,args)"
	step "a terminal in the container over the WebSocket; closed with its shell"

	# Renamed; a container that does not start (its port is taken) is
	# removed again.
	no_error rename "$(api -X POST "$base/api/v1/docker/containers/$id/rename" -d '{"name":"cairn-web-renamed"}')"
	docker inspect cairn-web-renamed >/dev/null 2>&1 || fail "not renamed"
	r=$(wait_job "$(start_job POST /api/v1/docker/containers '{"image":"cairn-vm/probe:1","name":"cairn-clash","command":["sleep","60"],
		"mounts":['"$probe_mounts"'],"ports":[{"hostIp":"127.0.0.1","hostPort":18080,"containerPort":8000,"protocol":"tcp"}],"start":true}')")
	[ "$r" = "failed docker.container_start_failed" ] || fail "a container on a taken port: $r"
	! docker inspect cairn-clash >/dev/null 2>&1 || fail "a container that did not start was left behind"
	step "renamed; a container whose port is taken did not start and was removed again"

	# The overview counts the containers.
	want_run=$(docker ps -q | wc -l) want_all=$(docker ps -aq | wc -l)
	r=$(api "$base/api/v1/overview" | show 'next(((c["params"]["running"], c["params"]["count"]) for c in d["counts"] if c["code"] == "docker.containers"), "none")')
	[ "$r" = "$want_run $want_all" ] || fail "the overview's count: $r, Docker has $want_run of $want_all running"

	# Removed by force with its anonymous volumes; the named one stays.
	no_error remove "$(api -X DELETE "$base/api/v1/docker/containers/$id?force=1&volumes=1")"
	! docker inspect "$id" >/dev/null 2>&1 || fail "the container is still there"
	docker volume inspect cairn-test-data >/dev/null || fail "the named volume went with the container"
	docker volume rm cairn-test-data >/dev/null
	rm -rf /srv/docker/cairn-test
	if grep -rqs vm-secret-value-1 /var/lib/cairn /var/lib/cairn-helper /var/log/journal 2>/dev/null; then
		fail "an environment variable's value was written to the panel's data or the journal"
	fi
	step "overview: $want_run of $want_all running; removed (running, by force), the named volume kept; no environment value in the panel's data"
	no_denials containers
}

# --- images -----------------------------------------------------------------
section_images() {
	local r id dir jid msg
	need_engine
	probe_image
	# A dangling image: a second import under a tag takes it from the first.
	dir=$(mktemp -d)
	mkdir -p "$dir/etc"
	echo one >"$dir/etc/cairn"
	tar -C "$dir" -c . | docker import - cairn-vm/dangle:1 >/dev/null
	echo two >"$dir/etc/cairn"
	tar -C "$dir" -c . | docker import - cairn-vm/dangle:1 >/dev/null
	rm -rf "$dir"
	r=$(api "$base/api/v1/docker/images")
	id=$(printf '%s' "$r" | show 'next(i["id"] for i in d["images"] if "cairn-vm/probe:1" in i["tags"])')
	[ "$(printf '%s' "$r" | show 'sum(1 for i in d["images"] if i["dangling"]) >= 1')" = True ] || fail "no dangling image in the list: $r"
	r=$(api "$base/api/v1/docker/images/cairn-vm%2Fprobe%3A1" | show 'd["id"], len(d["history"]) > 0, d["os"]')
	[ "$r" = "$id True linux" ] || fail "the image's details: $r"

	# Removal: refused while a container uses it; a tag goes by itself.
	docker create --name cairn-user cairn-vm/probe:1 true >/dev/null
	r=$(api -X DELETE "$base/api/v1/docker/images/cairn-vm%2Fprobe%3A1" | json '(d.get("error") or {}).get("code", "")')
	[ "$r" = docker.image_in_use ] || fail "removing an image in use: $r"
	docker image inspect cairn-vm/probe:1 >/dev/null || fail "an image in use was removed"
	docker rm cairn-user >/dev/null
	docker tag cairn-vm/probe:1 cairn-vm/probe:extra
	r=$(api -X DELETE "$base/api/v1/docker/images/cairn-vm%2Fprobe%3Aextra" | show 'd["untagged"]')
	[ "$r" = "['cairn-vm/probe:extra']" ] || fail "removing a tag: $r"
	docker image inspect cairn-vm/probe:1 >/dev/null || fail "removing a tag removed the image"
	step "list (a dangling image), details with history; removal refused while a container uses it; a tag removed alone"

	# Pulls: a registry that does not answer; one small real pull from
	# Docker Hub, which a VM without access to it skips (and says so).
	r=$(wait_job "$(start_job POST /api/v1/docker/images/pull '{"image":"10.0.2.2:5999/cairn/none:1"}')")
	[ "$r" = "failed docker.pull_failed" ] || fail "a pull from a registry that does not answer: $r"
	jid=$(start_job POST /api/v1/docker/images/pull '{"image":"busybox:1.37"}')
	[ -n "$jid" ] || fail "the pull did not start: $(cat /root/answer)"
	r=$(wait_job "$jid")
	if [ "${r%% *}" = succeeded ]; then
		docker image inspect busybox:1.37 >/dev/null || fail "busybox:1.37 is not there after the pull"
		grep_q 'Pulled busybox:1.37' /root/job.log || fail "the pull's log: $(cat /root/job.log)"
		step "pulled busybox:1.37 from Docker Hub, its progress in the job's log"
	else
		msg=$(api "$base/api/v1/jobs/$jid/log?offset=0" | show '(d["job"].get("error") or {}).get("params", {}).get("message", "")')
		[ "$r" = "failed docker.pull_failed" ] || fail "the real pull: $r $msg"
		printf '%s' "$msg" | grep -E -q 'dial tcp|i/o timeout|TLS handshake|no such host|connection refused|connection reset|deadline exceeded|Client.Timeout|network is unreachable|toomanyrequests' ||
			fail "the real pull failed for another reason than the network: $msg"
		step "SKIPPED the real pull: Docker Hub cannot be reached from this VM ($msg)"
	fi

	# Pruning: the dangling images, then everything unused.
	follow POST /api/v1/docker/images/prune '{"all":false}'
	[ "$(api "$base/api/v1/docker/images" | show 'sum(1 for i in d["images"] if i["dangling"])')" = 0 ] || fail "dangling images left after the prune"
	docker image inspect cairn-vm/probe:1 >/dev/null || fail "pruning the dangling images removed a tagged one"
	follow POST /api/v1/docker/images/prune '{"all":true}'
	grep_q 'Reclaimed' /root/job.log || fail "the prune's log: $(cat /root/job.log)"
	! docker image inspect cairn-vm/dangle:1 >/dev/null 2>&1 || fail "an unused image survived pruning all"
	step "pruned the dangling images, then all unused ones ($(grep -c '^Deleted' /root/job.log) deleted)"
	no_denials images
}

# --- firewall ---------------------------------------------------------------
# Published ports and the panel's firewall (P2 plan 1.5). Another host is
# the network namespace cairn-probe (10.99.0.2 and fd00:99::2), which
# reaches this host at 10.99.0.1 and fd00:99::1; the parts after this
# section probe from outside the VM as well (QEMU forwards 8095, 8097 and
# 8098 to the guest).
#
#   8095  cairn-fw-all: published on every address (IPv4 and IPv6)
#   8096  cairn-fw-v6: on an IPv6 network of its own, every address
#   8097  cairn-fw-local: published on 127.0.0.1 only
#   8098  a port forward of the panel's to 10.0.2.2:8080 (another host),
#         added after Docker switched IPv4 forwarding on itself
#
# The containers serve the directory listing of their /tmp.

# panel_again: the panel's address and a fresh sign-in, in a part.
panel_again() {
	port=$(sed -n 's/^listen = "0.0.0.0:\([0-9]*\)"/\1/p' /etc/cairn/config.toml)
	base="https://127.0.0.1:${port}"
	entry=$(sed -n "s/^entry = [\"']\([A-Za-z0-9_-]*\)[\"']\$/\1/p" /etc/cairn/config.toml)
	for _ in $(seq 300); do curl -sk -o /dev/null "$base/api/v1/meta" && break; sleep 1; done
	rm -f "$jar" "$jar.key" "$elevated"
	req -X POST "$base/api/v1/auth/login" -d "{\"username\":\"admin\",\"password\":\"$pw\"}" | keep_key | grep_q '"username":"admin"' ||
		fail "login"
	elevate
}
# outside PORT: what host.sh got from outside the VM ("000": no answer).
outside() {
	local a
	for a in "${probes[@]}"; do
		[ "${a%%=*}" != "$1" ] || { printf '%s\n' "${a#*=}"; return 0; }
	done
	echo none
}
# confirm ID WHAT: a firewall change kept, over a connection opened after
# it, as the page does.
confirm() {
	local r tries
	sleep 1
	for tries in $(seq 20); do
		r=$(api -X POST "$base/api/v1/firewall/confirm" -d "{\"id\":\"$1\"}")
		printf '%s' "$r" | grep_q '^{}' && return 0
		printf '%s' "$r" | grep_q '"firewall.confirm_retry"' || fw_fail "$2: confirm: $r"
		sleep 1.5
	done
	fw_fail "$2: still asked to retry the confirmation after $tries tries: $r"
}
# change METHOD PATH BODY WHAT: a firewall change, confirmed; its answer
# is left in $answer.
change() {
	local id
	answer=$(api -X "$1" "$base$2" ${3:+-d "$3"})
	id=$(printf '%s' "$answer" | json 'd["pending"]["id"]') || fw_fail "$4: $answer"
	confirm "$id" "$4"
}
fw_fail() {
	{
		echo "--- table inet cairn_docker:"
		nft list table inet cairn_docker 2>&1 || true
		echo "--- iptables FORWARD and DOCKER-USER:"
		iptables -S FORWARD 2>&1 | head -5 || true
		iptables -S DOCKER-USER 2>&1 || true
		echo "--- ip_forward=$(cat /proc/sys/net/ipv4/ip_forward), IPv6 forwarding=$(cat /proc/sys/net/ipv6/conf/all/forwarding)"
		echo "--- the firewall page's containers:"
		api "$base/api/v1/firewall/docker" 2>&1 || true
		echo
		docker ps -a 2>&1 || true
		journalctl -b -u cairn-dockerguard -u cairn-docker-forward --no-pager -n 20 2>&1 || true
	} >&2
	fail "$@"
}
# The other host, on a network of its own.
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
# from_ns URL: what it answers the other host (nothing when nothing
# answers).
from_ns() { ns curl -gs -m 5 "$1" 2>/dev/null || true; }
# answers URL: the other host gets the directory listing.
answers() { from_ns "$1" | grep_q 'Directory listing'; }
# exposure CONTAINER PORT: what the firewall page says of the port the
# container publishes on 0.0.0.0 or 127.0.0.1 ("closed", "open managed").
exposure() {
	api "$base/api/v1/firewall/docker" | show "next((p['exposure'] + (' managed' if p.get('managed') else '')
		for p in d['ports'] if p['container'] == '$1' and p['hostPort'] == $2 and p['hostIp'] in ('0.0.0.0', '127.0.0.1')), 'none')"
}
# fw_run NAME ARGS...: a container serving its /tmp on port 80; the one on
# the IPv6 network on IPv6 as well (python binds IPv4 only unless told).
fw_run() {
	local name=$1 bind=()
	shift
	[ "$name" != cairn-fw-v6 ] || bind=(--bind ::)
	crun -d --name "$name" "$@" cairn-vm/probe:1 python3 -m http.server 80 ${bind[@]+"${bind[@]}"} --directory /tmp >/dev/null ||
		fw_fail "the container $name"
}
# wait_local PORT: the published port answers on this host.
wait_local() {
	for _ in $(seq 60); do
		curl -gs -m 2 "http://127.0.0.1:$1/" | grep_q 'Directory listing' && return 0
		sleep 1
	done
	fw_fail "the published port $1 does not answer on this host: $(docker ps -a 2>&1)"
}
host_ip() { ip -4 route get 10.0.2.2 | sed -n 's/.* src \([0-9.]*\).*/\1/p'; }
# containers_work WHEN: this host reaches the published ports (whatever
# the firewall says), a container reaches another on the default bridge by
# its address and one on a user network by name, and a container reaches
# out. (A container that connects to a published port through this host's
# address, from the bridge of the container behind it, meets docker-proxy
# in the input chain: the firewall's rules for the port hold for it as for
# any other host, guard or not.)
containers_work() {
	local out ip peer
	ip=$(host_ip)
	curl -s -m 5 "http://127.0.0.1:8095/" | grep_q 'Directory listing' || fw_fail "this host does not reach 8095 on 127.0.0.1 ($1)"
	curl -s -m 5 "http://$ip:8095/" | grep_q 'Directory listing' || fw_fail "this host does not reach 8095 on $ip ($1)"
	curl -s -m 5 "http://127.0.0.1:8097/" | grep_q 'Directory listing' || fw_fail "this host does not reach 8097 on 127.0.0.1 ($1)"
	peer=$(docker inspect -f '{{.NetworkSettings.Networks.bridge.IPAddress}}' cairn-fw-all)
	out=$(crun --rm cairn-vm/probe:1 curl -s -m 10 --retry 3 --retry-connrefused "http://$peer/" 2>&1 || true)
	printf '%s' "$out" | grep_q 'Directory listing' || fw_fail "a container does not reach another on the default bridge at $peer ($1): $out"
	out=$(crun --rm --network cairn-fw-net cairn-vm/probe:1 curl -s -m 10 --retry 5 --retry-connrefused http://cairn-fw-b/ 2>&1 || true)
	printf '%s' "$out" | grep_q 'Directory listing' || fw_fail "a container does not reach another by name on a user network ($1): $out"
	out=$(crun --rm cairn-vm/probe:1 curl -s -m 10 -o /dev/null -w '%{http_code}' http://10.0.2.2:8080/ 2>&1 || true)
	[ "$out" = 200 ] || fw_fail "a container's connection out to 10.0.2.2:8080 ($1): '$out'"
}
# docker_user: whether Docker's DOCKER-USER chain has the forward's rule
# ("none": Docker has no such chain, with its nftables backend).
docker_user() {
	local s
	s=$(iptables -S DOCKER-USER 2>/dev/null) || { echo none; return 0; }
	if printf '%s' "$s" | grep -- '--ctorigdstport 8098' | grep_q 'cairn:'; then echo yes; else echo no; fi
}
fw_reboot() { # the part after the boot
	local r=""
	for _ in $(seq 30); do
		r=$(api -X POST "$base/api/v1/host/reboot")
		printf '%s' "$r" | grep_q '"at"' && break
		printf '%s' "$r" | grep_q '"host.reboot_busy"' || fw_fail "reboot: $r"
		sleep 2
	done
	printf '%s' "$r" | grep_q '"at"' || fw_fail "reboot: $r"
	step "the machine restarts (through the panel)"
	echo "== NEXT reboot $1 $(cat /proc/sys/kernel/random/boot_id)"
}

section_firewall() {
	local fw backend r id policy ip6 rule what refused
	fw=$(api "$base/api/v1/firewall")
	backend=$(printf '%s' "$fw" | json 'd["backend"] if d["enabled"] and d["loaded"] else ""')
	case "$backend" in nftables | ufw | firewalld) ;; *) fw_fail "the installer did not switch the firewall on: $fw" ;; esac
	printf '%s\n' "$backend" >/root/fw-backend
	# Docker came with the engine section: the guard came with it.
	[ "$(printf '%s' "$fw" | json 'd["dockerGuard"]["docker"], d["dockerGuard"]["active"], d["dockerGuard"].get("stale", False)')" = "True True False" ] ||
		fw_fail "the guard after Docker's installation: $(printf '%s' "$fw" | json 'd["dockerGuard"]')"
	nft list table inet cairn_docker >/dev/null 2>&1 || fw_fail "no table inet cairn_docker"
	[ "$(systemctl is-enabled cairn-dockerguard.service)" = enabled ] || fw_fail "cairn-dockerguard.service is not enabled"
	step "firewall on ($backend): the guard of the published ports (table inet cairn_docker) came with Docker, loaded at boot by cairn-dockerguard.service"

	probe_image
	docker network create cairn-fw-net >/dev/null || fw_fail "docker network create"
	# With nftables rules (EL 10) Docker switches no forwarding on, and
	# refuses an IPv6 network without IPv6 forwarding; the panel switches
	# on IPv4 forwarding only (IPv6 forwarding would stop the host taking
	# router advertisements), so here the test does it, as an
	# administrator who wants IPv6 networks would.
	ip6pre=""
	if grep -qs '"firewall-backend": *"nftables"' /etc/docker/daemon.json && [ "$(cat /proc/sys/net/ipv6/conf/all/forwarding)" != 1 ]; then
		r=$(docker network create --ipv6 --subnet fd00:cafe::/64 cairn-fw-v6 2>&1) && fw_fail "an IPv6 network without IPv6 forwarding under nftables rules"
		case "$r" in *"IPv6 global forwarding is disabled"*) ;; *) fw_fail "an IPv6 network without IPv6 forwarding: $r" ;; esac
		sysctl -qw net.ipv6.conf.all.forwarding=1 net.ipv6.conf.default.forwarding=1
		# Also after the reboot below, when Docker starts the network again.
		printf 'net.ipv6.conf.all.forwarding = 1\nnet.ipv6.conf.default.forwarding = 1\n' >/etc/sysctl.d/99-cairn-test-ipv6.conf
		ip6pre="switched on by the test before the network (nftables rules: Docker refused the network without it)"
	fi
	docker network create --ipv6 --subnet fd00:cafe::/64 cairn-fw-v6 >/dev/null || fw_fail "docker network create --ipv6"
	fw_run cairn-fw-all -p 8095:80
	fw_run cairn-fw-local -p 127.0.0.1:8097:80
	fw_run cairn-fw-b --network cairn-fw-net
	fw_run cairn-fw-v6 --network cairn-fw-v6 -p 8096:80
	wait_local 8095
	wait_local 8096
	wait_local 8097
	r=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.GlobalIPv6Address}}{{end}}' cairn-fw-v6)
	curl -gs -m 5 "http://[$r]/" | grep_q 'Directory listing' || fw_fail "the container on the IPv6 network does not answer at $r"
	ip6=$(cat /proc/sys/net/ipv6/conf/all/forwarding)
	if [ -n "$ip6pre" ]; then
		ip6=$ip6pre
	elif [ "$ip6" != 1 ]; then
		# The connections to the IPv6 network's published port from
		# another host are routed: the test needs IPv6 forwarding.
		sysctl -qw net.ipv6.conf.all.forwarding=1
		ip6="switched on by the test"
	else
		ip6="on (Docker)"
	fi
	netns_up
	! answers http://10.99.0.1:8095/ || fw_fail "8095 answers another host before it was opened"
	! answers 'http://[fd00:99::1]:8095/' || fw_fail "8095 answers another host over IPv6 before it was opened"
	! answers 'http://[fd00:99::1]:8096/' || fw_fail "8096 (an IPv6 network) answers another host over IPv6 before it was opened"
	! answers http://10.99.0.1:8096/ || fw_fail "8096 answers another host before it was opened"
	! answers http://10.99.0.1:8097/ || fw_fail "8097 (127.0.0.1 only) answers another host"
	[ "$(exposure cairn-fw-all 8095)" = closed ] && [ "$(exposure cairn-fw-local 8097)" = local ] ||
		fw_fail "the firewall page: 8095 $(exposure cairn-fw-all 8095), 8097 $(exposure cairn-fw-local 8097)"
	[ "$(api "$base/api/v1/docker/exposure" | json 'len([p for p in d["ports"] if p["exposure"] == "closed"]) >= 3')" = True ] ||
		fw_fail "the Docker page's exposure: $(api "$base/api/v1/docker/exposure")"
	containers_work "with the ports closed"
	step "published on every address (8095; 8096 on an IPv6 network, IPv6 forwarding $ip6) and on 127.0.0.1 (8097): none answers another host (IPv4 and IPv6); the firewall page says closed and local; this host reaches them, containers reach each other and out"

	# Refused publishes, through the container routes (D2) where they are.
	refused=""
	for r in 22 "$port" 20000; do
		id=$(start_job POST /api/v1/docker/containers "{\"image\":\"cairn-vm/probe:1\",\"name\":\"cairn-fw-bad\",\"command\":[\"sleep\",\"60\"],\"ports\":[{\"hostPort\":$r,\"containerPort\":80,\"protocol\":\"tcp\"}],\"start\":false}")
		if [ -z "$id" ]; then
			grep_q -E '"request.not_found"|404 page not found|"code":"not_found"' /root/answer || fw_fail "publishing $r: $(cat /root/answer)"
			refused="skipped (no container routes in this build)"
			break
		fi
		what=$(wait_job "$id")
		case "$r:$what" in
			"22:failed docker.port_ssh" | "$port:failed docker.port_panel" | "20000:failed docker.port_app_range") ;;
			*) fw_fail "publishing $r ended $what" ;;
		esac
		refused="${refused:+$refused, }$r (${what#failed })"
	done
	docker rm -f cairn-fw-bad >/dev/null 2>&1 || true
	step "publishing the SSH, panel and app ports: $refused"

	# Opened from the firewall page: a rule of the container's, confirmed.
	change POST /api/v1/firewall/docker/open '{"container":"cairn-fw-all","port":8095,"protocol":"tcp"}' "opening 8095"
	answers http://10.99.0.1:8095/ || fw_fail "8095 does not answer another host once opened"
	answers 'http://[fd00:99::1]:8095/' || fw_fail "8095 does not answer another host over IPv6 once opened"
	! answers http://10.99.0.1:8097/ || fw_fail "8097 answers another host"
	[ "$(exposure cairn-fw-all 8095)" = "open managed" ] || fw_fail "the firewall page once 8095 was opened: $(exposure cairn-fw-all 8095)"
	rule=$(api "$base/api/v1/firewall" | json '[r["id"] for r in d["rules"] if r.get("owner") == "docker:container:cairn-fw-all" and r["ports"] == ["8095"]][0]') ||
		fw_fail "no rule of docker:container:cairn-fw-all: $(api "$base/api/v1/firewall")"
	change POST /api/v1/firewall/docker/open '{"container":"cairn-fw-v6","port":8096,"protocol":"tcp"}' "opening 8096"
	answers 'http://[fd00:99::1]:8096/' || fw_fail "8096 (an IPv6 network) does not answer another host over IPv6 once opened"
	answers http://10.99.0.1:8096/ || fw_fail "8096 does not answer another host once opened"
	containers_work "with the ports open"
	r=$(crun --rm cairn-vm/probe:1 curl -s -m 10 --retry 3 --retry-connrefused "http://$(host_ip):8095/" 2>&1 || true)
	printf '%s' "$r" | grep_q 'Directory listing' || fw_fail "a container does not reach the opened port 8095 through this host's address: $r"
	step "8095 and 8096 opened from the firewall page (rules of docker:container:cairn-fw-all and docker:container:cairn-fw-v6, confirmed): they answer another host over IPv4 and IPv6, and a container through this host's address; 8097 still does not"

	# The same sources and blocked addresses as every other port.
	r=$(api -X POST "$base/api/v1/firewall/addresses" -d '{"address":"10.99.0.2","action":"deny","note":"vm docker"}')
	id=$(printf '%s' "$r" | json 'd["pending"]["id"]') || fw_fail "blocking 10.99.0.2: $r"
	! answers http://10.99.0.1:8095/ || fw_fail "a blocked address reaches 8095"
	answers 'http://[fd00:99::1]:8095/' || fw_fail "blocking 10.99.0.2 closed 8095 to fd00:99::2"
	r=$(api -X POST "$base/api/v1/firewall/rollback" -d "{\"id\":\"$id\"}")
	printf '%s' "$r" | grep_q '^{}' || fw_fail "rolling the block back: $r"
	answers http://10.99.0.1:8095/ || fw_fail "8095 closed after the block was rolled back"
	change PUT "/api/v1/firewall/rules/$rule" '{"action":"allow","protocol":"tcp","ports":["8095"],"sources":["fd00:99::2"]}' "limiting 8095"
	! answers http://10.99.0.1:8095/ || fw_fail "8095 limited to fd00:99::2 answers 10.99.0.2"
	answers 'http://[fd00:99::1]:8095/' || fw_fail "8095 limited to fd00:99::2 does not answer it"
	[ "$(exposure cairn-fw-all 8095)" = "limited managed" ] || fw_fail "the firewall page with 8095 limited: $(exposure cairn-fw-all 8095)"
	change PUT "/api/v1/firewall/rules/$rule" '{"action":"allow","protocol":"tcp","ports":["8095"],"sources":[]}' "8095 for every host"
	answers http://10.99.0.1:8095/ || fw_fail "8095 does not answer 10.99.0.2 again"
	step "8095 from a blocked address: not answered while the block waited (fd00:99::2 still was), again once it was rolled back; limited to fd00:99::2 on the rule: only that source"

	change POST /api/v1/firewall/docker/close '{"container":"cairn-fw-all","port":8095,"protocol":"tcp"}' "closing 8095"
	change POST /api/v1/firewall/docker/close '{"container":"cairn-fw-v6","port":8096,"protocol":"tcp"}' "closing 8096"
	! answers http://10.99.0.1:8095/ || fw_fail "8095 answers another host once closed"
	! answers 'http://[fd00:99::1]:8096/' || fw_fail "8096 answers another host over IPv6 once closed"
	[ "$(exposure cairn-fw-all 8095)" = closed ] || fw_fail "the firewall page once 8095 was closed: $(exposure cairn-fw-all 8095)"
	[ "$(api "$base/api/v1/firewall" | json 'len([r for r in d["rules"] if r.get("owner", "").startswith("docker:")])')" = 0 ] ||
		fw_fail "rules of containers left: $(api "$base/api/v1/firewall")"
	step "8095 and 8096 closed from the firewall page: they do not answer another host, their rules are gone"

	# A port forward to another host, added after Docker switched IPv4
	# forwarding on (and, with iptables, set FORWARD's policy to DROP).
	[ "$(cat /proc/sys/net/ipv4/ip_forward)" = 1 ] || fw_fail "Docker did not switch IPv4 forwarding on"
	[ ! -e /var/lib/cairn-helper/firewall/ip-forward-on ] || fw_fail "the panel took IPv4 forwarding as its own before any forward"
	policy=$(iptables -S FORWARD 2>/dev/null | sed -n 1p || true)
	printf '%s\n' "${policy:-no iptables}" >/root/fw-policy
	change POST /api/v1/firewall/forwards '{"protocol":"tcp","port":8098,"toAddress":"10.0.2.2","toPort":8080,"note":"vm docker"}' "forward 8098"
	answers http://10.99.0.1:8098/ || fw_fail "the forward to another host does not answer, with Docker's \"$policy\""
	r=$(docker_user)
	case "$r" in
		yes) [ "$(systemctl is-enabled cairn-docker-forward.service)" = enabled ] || fw_fail "cairn-docker-forward.service is not enabled" ;;
		none) ;;
		*) fw_fail "no rule of the forward in DOCKER-USER: $(iptables -S DOCKER-USER)" ;;
	esac
	step "a forward to another host (8098 to 10.0.2.2:8080) after Docker switched forwarding on (iptables: ${policy:-none}): it answers another host; its rule in DOCKER-USER: $r"
	systemctl restart docker.service
	for _ in $(seq 60); do systemctl is-active --quiet docker.service && break; sleep 1; done
	docker start cairn-fw-all cairn-fw-local cairn-fw-b cairn-fw-v6 >/dev/null || fw_fail "starting the containers again"
	wait_local 8095
	[ "$(docker_user)" = "$r" ] || fw_fail "DOCKER-USER after Docker restarted: $(docker_user)"
	answers http://10.99.0.1:8098/ || fw_fail "the forward does not answer after Docker restarted"
	! answers http://10.99.0.1:8095/ || fw_fail "8095 answers another host after Docker restarted"
	containers_work "after Docker restarted"
	case "$backend" in
		nftables) systemctl restart cairn-firewall.service; what="cairn-firewall.service restarted" ;;
		ufw) ufw reload >/dev/null; what="ufw reloaded" ;;
		firewalld)
			systemctl restart firewalld.service
			what="firewalld restarted"
			;;
	esac
	# Docker puts its zone back into firewalld when that restarts.
	for _ in $(seq 30); do
		[ "$(crun --rm cairn-vm/probe:1 curl -s -m 5 -o /dev/null -w '%{http_code}' http://10.0.2.2:8080/ 2>/dev/null || true)" = 200 ] && break
		sleep 2
	done
	nft list table inet cairn_docker >/dev/null 2>&1 || fw_fail "the guard went when the firewall restarted ($what)"
	! answers http://10.99.0.1:8095/ || fw_fail "8095 answers another host after: $what"
	for _ in $(seq 20); do answers http://10.99.0.1:8098/ && break; sleep 1; done
	answers http://10.99.0.1:8098/ || fw_fail "the forward does not answer after: $what"
	containers_work "after: $what"
	step "Docker restarted, then $what: the guard and the forward's rule stay, 8095 stays closed, the forward and the containers work"
	no_denials firewall
	echo "== NEXT probe fw-closed 8095 8097 8098"
}

part_fw_closed() {
	[ "$(outside 8095)" = 000 ] && [ "$(outside 8097)" = 000 ] ||
		fw_fail "from outside the VM 8095 answered $(outside 8095), 8097 $(outside 8097) (want none)"
	[ "$(outside 8098)" = 200 ] || fw_fail "from outside the VM the forward 8098 answered $(outside 8098), with Docker's $(cat /root/fw-policy)"
	change POST /api/v1/firewall/docker/open '{"container":"cairn-fw-all","port":8095,"protocol":"tcp"}' "opening 8095"
	step "from outside the VM: 8095 and 8097 closed, the forward 8098 answers; 8095 opened"
	echo "== NEXT probe fw-opened 8095 8097"
}

part_fw_opened() {
	[ "$(outside 8095)" = 200 ] || fw_fail "from outside the VM 8095 answered $(outside 8095) once opened"
	[ "$(outside 8097)" = 000 ] || fw_fail "from outside the VM 8097 (127.0.0.1) answered $(outside 8097)"
	change POST /api/v1/firewall/docker/close '{"container":"cairn-fw-all","port":8095,"protocol":"tcp"}' "closing 8095"
	step "from outside the VM: 8095 answers once opened, 8097 does not; 8095 closed again"
	docker update --restart unless-stopped cairn-fw-all cairn-fw-local cairn-fw-b cairn-fw-v6 >/dev/null || fw_fail "docker update"
	fw_reboot fw-booted
}

part_fw_booted() {
	local s u r
	for _ in $(seq 120); do systemctl is-active --quiet docker.service && break; sleep 1; done
	s="$(systemctl show cairn-dockerguard.service -p ActiveState --value) ($(systemctl show cairn-dockerguard.service -p SubState --value))"
	[ "$s" = "active (exited)" ] || fw_fail "cairn-dockerguard.service after the reboot: $s"
	nft list table inet cairn_docker >/dev/null 2>&1 || fw_fail "no guard after the reboot"
	[ "$(api "$base/api/v1/firewall" | json 'd["dockerGuard"]["active"], d["dockerGuard"].get("stale", False)')" = "True False" ] ||
		fw_fail "the guard's status after the reboot: $(api "$base/api/v1/firewall" | json 'd["dockerGuard"]')"
	wait_local 8095
	r=$(docker_user)
	if [ "$r" != none ]; then
		[ "$r" = yes ] || fw_fail "DOCKER-USER after the reboot lacks the forward's rule: $(iptables -S DOCKER-USER)"
		u="$(systemctl show cairn-docker-forward.service -p ActiveState --value)"
		[ "$u" = active ] || fw_fail "cairn-docker-forward.service after the reboot: $u"
	fi
	netns_up
	sysctl -qw net.ipv6.conf.all.forwarding=1
	! answers http://10.99.0.1:8095/ || fw_fail "8095 answers another host after the reboot"
	answers http://10.99.0.1:8098/ || fw_fail "the forward does not answer another host after the reboot"
	containers_work "after the reboot"
	step "after the reboot: cairn-dockerguard.service $s loaded the guard before the containers came back (8095 closed to another host), the forward answers (its rule in DOCKER-USER: $r); IPv4 forwarding $(cat /proc/sys/net/ipv4/ip_forward), iptables $(iptables -S FORWARD 2>/dev/null | sed -n 1p || echo none)"
	no_denials "firewall, after the reboot"
	echo "== NEXT probe fw-final 8095 8098"
}

part_fw_final() {
	local id
	[ "$(outside 8095)" = 000 ] || fw_fail "from outside the VM 8095 answered $(outside 8095) after the reboot"
	[ "$(outside 8098)" = 200 ] || fw_fail "from outside the VM the forward 8098 answered $(outside 8098) after the reboot"
	step "from outside the VM after the reboot: 8095 closed, the forward 8098 answers"
	id=$(api "$base/api/v1/firewall" | json '[f["id"] for f in d["forwards"] if f["port"] == 8098][0]') || fw_fail "the forward 8098 is gone"
	change DELETE "/api/v1/firewall/forwards/$id" "" "removing forward 8098"
	[ "$(docker_user)" != yes ] || fw_fail "the forward's rule stayed in DOCKER-USER"
	docker rm -f cairn-fw-all cairn-fw-local cairn-fw-b cairn-fw-v6 >/dev/null
	docker network rm cairn-fw-net cairn-fw-v6 >/dev/null
	ip netns del cairn-probe 2>/dev/null || true
	step "the forward removed (its rule in DOCKER-USER with it), the containers and networks too"
	section_remove
	echo "== PASS: ${PRETTY_NAME} (Docker: $(cat /root/docker-sections 2>/dev/null))"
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

# The arguments: sections, then perhaps a part of the firewall section
# with what host.sh got from outside the VM.
sections=() part="" probes=()
args=("$@")
for i in "${!args[@]}"; do
	case "${args[$i]}" in
		fw-closed | fw-opened | fw-booted | fw-final)
			part=${args[$i]}
			probes=("${args[@]:$((i + 1))}")
			break
			;;
		*) sections+=("${args[$i]}") ;;
	esac
done
if [ -n "$part" ]; then
	panel_again
	"part_${part//-/_}"
	exit 0
fi
setup_panel
[ ${#sections[@]} -gt 0 ] || sections=("${SECTIONS[@]}")
printf '%s\n' "${sections[*]}" >/root/docker-sections
for s in "${sections[@]}"; do
	[ "$s" != remove ] && [ "$s" != firewall ] || continue
	declare -F "section_$s" >/dev/null || fail "no section $s"
	"section_$s"
done
if [[ " ${sections[*]} " == *" firewall "* ]]; then
	# Goes on in parts (fw-closed ...), which end with "remove".
	section_firewall
	exit 0
fi
section_remove
echo "== PASS: ${PRETTY_NAME} (Docker: ${sections[*]})"
