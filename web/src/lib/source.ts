// SPDX-License-Identifier: AGPL-3.0-only

/** The project's public source repository (AGPL-3.0: offered to every user). */
export const SOURCE_REPOSITORY = 'https://github.com/Kobayashi-classmate/Cairn'

const RELEASE = /^\d+\.\d+\.\d+(-(alpha|beta|rc)\.\d+)?$/

/**
 * Where the source of a running version is: the tag of a release
 * ("0.1.0-rc.3" is at tree/v0.1.0-rc.3), or the repository for any other
 * build (a development version names no tag).
 */
export function sourceUrl(version: string): string {
  return RELEASE.test(version) ? `${SOURCE_REPOSITORY}/tree/v${version}` : SOURCE_REPOSITORY
}
