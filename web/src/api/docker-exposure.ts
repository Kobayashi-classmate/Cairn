// SPDX-License-Identifier: AGPL-3.0-only
//
// What the firewall does with the ports running containers publish, for
// the Docker page (`docker.read`; read only: the firewall page opens and
// closes them).
import { api } from './client'
import type { DockerPorts } from './firewall'

export type { DockerExposure, DockerPort, DockerPorts } from './firewall'

export async function fetchDockerExposure(signal?: AbortSignal): Promise<DockerPorts> {
  const out = await api.get<DockerPorts>('/docker/exposure', { signal })
  out.ports ??= []
  return out
}
