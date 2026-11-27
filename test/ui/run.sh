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
# and the HTML report go to test/ui/out.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
vm=${VM_NAME:?VM_NAME names the container of the kept VM}
image=${PLAYWRIGHT_IMAGE:-mcr.microsoft.com/playwright:v1.65.0-noble@sha256:9beb546099e11f52d62e505537914870e01a67e0e6b00ae41da4775324e73dbe}
docker ps -q --filter "name=^$vm\$" | grep -q . || { echo "no running VM container $vm (see the top of this file)" >&2; exit 2; }
mkdir -p test/ui/out/shots
docker run --rm --name "$vm-ui" --network "container:$vm" --shm-size=1g \
	-v "$PWD:/src" -w /src/test/ui -v cairn-ui-npm:/root/.npm \
	-e CAIRN_URL="${CAIRN_URL:-https://127.0.0.1:28443}" -e CI=1 \
	"$image" sh -c 'npm ci --no-audit --no-fund >/dev/null && npx playwright test "$@"' sh "$@"
