// SPDX-License-Identifier: AGPL-3.0-only
//
// Download size and time estimates from a source probe, for the install
// dialog and the wizard. Parts that cannot be estimated are reported as
// unknown rather than guessed.
import { SYSTEM_MAIN_SLOT, type PackageEstimate, type ProbeResult, type SourceSlot } from '@/api/software'

export interface DownloadEstimate {
  /** Some of the lines use the package manager. */
  hasPackages: boolean
  /**
   * Package download in bytes; null when it cannot be told: the package
   * manager could not, or every package line comes from a repository that
   * is only added during the installation.
   */
  packageBytes: number | null
  packageCount: number
  /**
   * Lines from repositories that are not added yet (they are added during
   * the installation) are not included: a known `packageBytes` is a lower
   * bound.
   */
  partial: boolean
  /** Catalog ids of those repositories, when the probe's plan names them. */
  pendingRepos: string[]
  /** Some lines are prebuilt runtime downloads. */
  hasRuntimes: boolean
  /** Sum of the runtime sizes that are known. */
  runtimeBytes: number
  /** At least one runtime size is unknown. */
  runtimeUnknown: boolean
  /** Sum of all known parts. */
  totalBytes: number
  /** Every part is known and nothing is left out, so `totalBytes` is the full download. */
  complete: boolean
  /**
   * Estimated download time of the counted parts; null when a size or
   * speed is missing. A lower bound unless `complete`.
   */
  seconds: number | null
}

function selectedSpeedAndSize(slot: SourceSlot, selection: Record<string, string>) {
  const id = selection[slot.id] ?? slot.selected
  const candidate = slot.candidates.find((c) => c.id === id)
  return { speed: candidate?.speed ?? 0, size: candidate?.size || slot.size || 0 }
}

/**
 * The package download in bytes, null when unknown. An estimate that left
 * lines out and counted nothing says nothing about the download: unknown,
 * not 0 B (the helper reports it so; this holds whatever it sends).
 */
export function knownPackageBytes(pkg: PackageEstimate | undefined): number | null {
  if (!pkg?.known) return null
  if (pkg.partial && pkg.bytes === 0 && pkg.packages === 0) return null
  return pkg.bytes
}

export function estimateDownload(
  result: ProbeResult,
  selection: Record<string, string>,
): DownloadEstimate {
  let seconds: number | null = 0
  const pkg = result.packages
  const hasPackages = pkg !== undefined
  const partial = pkg?.partial === true
  const packageBytes = knownPackageBytes(pkg)
  if (hasPackages) {
    if (packageBytes === null) {
      seconds = null
    } else if (packageBytes > 0) {
      // The package manager downloads from the chosen system source, else
      // from the one the system uses.
      const main = result.slots.find((slot) => slot.id === SYSTEM_MAIN_SLOT)
      const chosen = main?.candidates.find((c) => c.id === selection[SYSTEM_MAIN_SLOT])
      const speed = (chosen ?? main?.candidates.find((c) => c.inUse))?.speed ?? 0
      seconds = speed > 0 ? packageBytes / speed : null
    }
  }

  const pendingRepos: string[] = []
  if (partial) {
    for (const plan of result.plan ?? []) {
      if (plan.method === 'vendor' && !plan.repoReady && plan.repo && !pendingRepos.includes(plan.repo)) {
        pendingRepos.push(plan.repo)
      }
    }
  }

  let runtimeBytes = 0
  let runtimeUnknown = false
  const runtimes = result.slots.filter((slot) => slot.kind === 'runtime')
  for (const slot of runtimes) {
    const { speed, size } = selectedSpeedAndSize(slot, selection)
    if (size > 0) runtimeBytes += size
    else runtimeUnknown = true
    if (seconds !== null) seconds = size > 0 && speed > 0 ? seconds + size / speed : null
  }

  return {
    hasPackages,
    packageBytes,
    packageCount: packageBytes === null ? 0 : (pkg?.packages ?? 0),
    partial,
    pendingRepos,
    hasRuntimes: runtimes.length > 0,
    runtimeBytes,
    runtimeUnknown,
    totalBytes: (packageBytes ?? 0) + runtimeBytes,
    complete: (!hasPackages || (packageBytes !== null && !partial)) && !runtimeUnknown,
    seconds,
  }
}
