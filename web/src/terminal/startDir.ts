// SPDX-License-Identifier: AGPL-3.0-only
//
// "Open terminal here": the file manager sends the Terminal page a folder
// (`/terminal?dir=<absolute path>`), and a terminal opens there as a user
// the server allows for it. A site's folder opens as the site's owner, the
// one terminal operators may open; any other folder is for those who may
// open terminals as other users (administrators), who choose whom. The
// server checks again that the user may start there.
import type { TermUser } from '@/api/terminal'

/** The Terminal page's address parameter with the folder to open a terminal in. */
export const DIR_QUERY = 'dir'

/** Whether the absolute path `dir` is `base` or below it. */
export function within(dir: string, base: string): boolean {
  if (base === '/') return dir.startsWith('/')
  return dir === base || dir.startsWith(`${base}/`)
}

/** Whether `dir` is in a site's folder: below `<sitesDir>/<site>`, or that folder itself. */
export function inSiteFolder(dir: string, sitesDir: string): boolean {
  return within(dir, sitesDir) && dir !== sitesDir
}

/** The site owner whose site holds `dir`, if the account may open a terminal as one. */
export function siteOwnerFor(dir: string, users: readonly TermUser[]): TermUser | null {
  return users.find((user) => user.kind === 'site' && within(dir, user.home)) ?? null
}

/** Whether a terminal as `user` may start in `dir` ("" or undefined: the home): a site owner only in its own site. */
export function startsIn(user: TermUser, dir: string | undefined): boolean {
  return !dir || user.kind !== 'site' || within(dir, user.home)
}

/**
 * Whether the file manager offers "Open terminal here" for the folder
 * `dir`: to those who may open terminals (`use`: the Terminal page is in
 * their menu) in a site's folder, and anywhere to those who may open
 * terminals as other users (`admin`).
 */
export function offersTerminal(dir: string, sitesDir: string, may: { use: boolean; admin: boolean }): boolean {
  return may.use && (may.admin || inSiteFolder(dir, sitesDir))
}
