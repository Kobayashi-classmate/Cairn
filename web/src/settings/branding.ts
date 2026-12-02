// SPDX-License-Identifier: AGPL-3.0-only
//
// How the panel names and shows itself (settings › General › Branding):
// the sidebar title, the browser tab's title, the logo (also the tab's
// icon) and what the sidebar's server card shows. The server's rules
// (internal/modules/core: branding.go) and the branding in effect, with
// the defaults filled in.
import type { Branding, Meta, ServerCardFields } from '@/api/session'
import type { BrandingSettings } from '@/api/settings'
import type { HostSummary } from '@/api/system'
import { SELF_SIGNED_NAME_MAX, selfSignedNameRule } from '@/certs/selfSigned'

/** The sidebar title while none is set. */
export const DEFAULT_TITLE = 'Cairn'

/** The longest title, in characters (the same rule as the self-signed certificate's name). */
export const TITLE_MAX = SELF_SIGNED_NAME_MAX

/** The largest logo file the server takes, in bytes. */
export const LOGO_MAX_BYTES = 512 * 1024
/** The largest width and height of a logo, in pixels. */
export const LOGO_MAX_SIDE = 1024
/** What the file chooser offers; the server checks the content itself. */
export const LOGO_ACCEPT = 'image/png,image/jpeg'

/** The default tab icon (web/public/favicon.svg). */
export const DEFAULT_FAVICON = '/favicon.svg'

/** The server card shows the address only, until an administrator chooses otherwise. */
export const DEFAULT_CARD: Readonly<ServerCardFields> = { hostname: false, address: true, os: false }

/**
 * Why a title is refused (the server's validation rule), or null when it
 * is fine: titles are checked like the self-signed certificate's name
 * (internal/tlsutil: CleanName).
 */
export function titleRule(value: string): 'max_length' | 'printable' | null {
  return selfSignedNameRule(value)
}

/** The branding in effect from the public metadata; the defaults for a server that sends none. */
export function brandingOf(meta: Meta | null | undefined): Branding {
  const b = meta?.branding
  const title = b?.title || DEFAULT_TITLE
  return { title, tabTitle: b?.tabTitle || title, logo: b?.logo ?? '', card: { ...DEFAULT_CARD, ...b?.card } }
}

/** The branding in effect from the settings as stored (what the metadata says after a change). */
export function brandingFromSettings(settings: BrandingSettings): Branding {
  const title = settings.title || settings.defaultTitle || DEFAULT_TITLE
  return { title, tabTitle: settings.tabTitle || title, logo: settings.logo?.url ?? '', card: { ...settings.card } }
}

/** The lines the server card shows: those switched on that the server reported. */
export interface ServerCardLines {
  hostname?: string
  /** The first address (the others go into its tooltip). */
  address?: string
  os?: string
}

export function serverCardLines(host: HostSummary | null, card: ServerCardFields): ServerCardLines {
  const lines: ServerCardLines = {}
  if (!host) return lines
  if (card.hostname && host.hostname) lines.hostname = host.hostname
  const address = host.addresses[0]
  if (card.address && address) lines.address = address
  if (card.os && host.os) lines.os = host.os
  return lines
}

/** Whether the card is shown at all: something is switched on. */
export function serverCardOn(card: ServerCardFields): boolean {
  return card.hostname || card.address || card.os
}

/** Whether the card has anything to show. */
export function hasLines(lines: ServerCardLines): boolean {
  return lines.hostname !== undefined || lines.address !== undefined || lines.os !== undefined
}

/**
 * Points the page's tab icon at href (the uploaded logo, or "" for the
 * default icon). cairn-web writes the right one into the page already; this
 * follows changes made since.
 */
export function setFavicon(doc: Document, href: string): void {
  const target = href || DEFAULT_FAVICON
  let link = doc.head.querySelector<HTMLLinkElement>('link[rel="icon"]')
  if (!link) {
    link = doc.createElement('link')
    link.rel = 'icon'
    doc.head.append(link)
  }
  if (link.getAttribute('href') !== target) link.setAttribute('href', target)
}
