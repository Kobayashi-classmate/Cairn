// SPDX-License-Identifier: AGPL-3.0-only
//
// Package versions as the software's own project numbers its releases.

/**
 * The upstream version in a deb version or an rpm EVR: "1.30.8" of
 * "1.30.8-1~bookworm" and of "1.30.8-1.el9.ngx". It drops
 * - the epoch: "1:10.11.6-0+deb12u1" is 10.11.6;
 * - the Debian revision or rpm release, after the last "-" (neither may
 *   contain one): "8.3.14-1+ubuntu24.04.1+deb.sury.org+1" is 8.3.14;
 * - a packaging suffix after "+": a repacked source ("8.1.1+dfsg1-3") or
 *   a vendor build without a revision ("1:11.4.8+maria~deb12"). Debian's
 *   "+really" marks the version really packaged: "2.0+really1.9-1" is 1.9.
 * "~" stays: "8.0.0~rc1-1" is a release candidate, not 8.0.0.
 * Returns the version unchanged when nothing would be left.
 */
export function upstreamVersion(version: string): string {
  let v = version.trim()
  const colon = v.indexOf(':')
  if (colon > 0 && /^\d+$/.test(v.slice(0, colon))) v = v.slice(colon + 1)
  const dash = v.lastIndexOf('-')
  if (dash > 0) v = v.slice(0, dash)
  const really = v.indexOf('+really')
  if (really >= 0) v = v.slice(really + '+really'.length)
  const plus = v.indexOf('+')
  if (plus > 0) v = v.slice(0, plus)
  return v || version
}
