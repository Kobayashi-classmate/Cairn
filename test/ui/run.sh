#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
#
# Browser tests (Playwright) against a VM that run.sh keeps running:
#
#   VM_NAME=cairn-ui-vm KEEP=1 KEEP_PORTS=none SCRIPT=accept.sh bash test/vm/run.sh debian-13
#   VM_NAME=cairn-ui-vm bash test/ui/run.sh [spec file or Playwright option...]
#
# The browsers run in Playwright's image, in the network of the QEMU
# container, where the panel answers on 127.0.0.1:28443 (and sites on
# 28080, 28444): nothing is published on this machine. Screenshots, traces
# and the HTML report go to test/ui/out. The panel answers 404 until its
# secret entry path has set a cookie: the path is read from the VM's
# configuration (CAIRN_ENTRY, empty when there is none) unless CAIRN_ENTRY
# is set already.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
vm=${VM_NAME:?VM_NAME names the container of the kept VM}
image=${PLAYWRIGHT_IMAGE:-mcr.microsoft.com/playwright:v1.65.0-noble@sha256:9beb546099e11f52d62e505537914870e01a67e0e6b00ae41da4775324e73dbe}
docker ps -q --filter "name=^$vm\$" | grep -q . || { echo "no running VM container $vm (see the top of this file)" >&2; exit 2; }
if [ -z "${CAIRN_ENTRY+set}" ]; then
	# The entry line in either quotes (the helper may rewrite the file with
	# single ones), quoted once more for the shell at the other end of ssh.
	pattern="s/^entry = [\"']\([A-Za-z0-9_-]*\)[\"']\$/\1/p"
	CAIRN_ENTRY=$(docker exec "$vm" ssh -i /work/key -p 2222 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR \
		tester@127.0.0.1 "sudo sed -n $(printf %q "$pattern") /etc/cairn/config.toml")
fi
mkdir -p test/ui/out/shots
docker run --rm --name "$vm-ui" --network "container:$vm" --shm-size=1g \
	-v "$PWD:/src" -w /src/test/ui -v cairn-ui-npm:/root/.npm \
	-e CAIRN_URL="${CAIRN_URL:-https://127.0.0.1:28443}" -e CAIRN_ENTRY="$CAIRN_ENTRY" -e CI=1 \
	"$image" sh -c 'npm ci --no-audit --no-fund >/dev/null && npx playwright test "$@"' sh "$@"
