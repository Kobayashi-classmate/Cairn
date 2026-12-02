// SPDX-License-Identifier: AGPL-3.0-only
//
// Update channels as people read them (settings › Cloud service, the
// panel update card). What "auto" stands for comes from the server.
import { i18n } from '@/i18n'

/**
 * The name of a channel. Automatic says what it stands for now when that
 * is known: "Automatic (now: beta)". Unknown channels show their code.
 */
export function channelLabel(channel: string, autoChannel?: string): string {
  const { t, te } = i18n.global
  const auto = `updates.channelAuto.${autoChannel}`
  if (channel === 'auto' && autoChannel && te(auto)) return t(auto)
  const key = `updates.channel.${channel}`
  return te(key) ? t(key) : channel
}
