// SPDX-License-Identifier: AGPL-3.0-only
//
// The lowest TLS version the panel accepts (settings › Security,
// security.tls_min_version): whether a choice cuts off the browser the
// page runs in, by the TLS version of its own connection (the security
// settings' client). Kept free of imports with effects so that `npm test`
// runs it with Node alone (tlsVersion.test.ts).

/**
 * Whether choosing `value` for the lowest TLS version cuts this browser off:
 * 1.3 while its own connection uses an older version. Saving stays
 * allowed (cairn security defaults tls_min_version on the console undoes
 * it).
 */
export function tlsCutsOff(name: string, value: unknown, connectionTLS: string | undefined): boolean {
  return name === 'tls_min_version' && value === '1.3' && !!connectionTLS && connectionTLS !== '1.3'
}
