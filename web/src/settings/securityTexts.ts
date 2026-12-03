// SPDX-License-Identifier: AGPL-3.0-only
//
// The page's texts for the security settings (security.ts) in the current
// language. Every call reads the language anew, so that computed values
// built on it follow a language switch.
import { i18n } from '@/i18n'
import { formatDuration, formatNumber } from '@/i18n/format'
import type { SecurityTexts } from './security'

export function securityTexts(): SecurityTexts {
  const { t, te } = i18n.global
  return {
    t: (key, params) => (params ? t(key, params) : t(key)),
    te: (key) => te(key),
    // Every unit, so that a value such as 1 day 30 minutes is not cut short.
    duration: (seconds) => formatDuration(seconds, 4),
    number: (value) => formatNumber(value),
  }
}
