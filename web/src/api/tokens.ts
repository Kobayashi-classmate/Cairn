// SPDX-License-Identifier: AGPL-3.0-only
//
// The signed-in user's API tokens. Creating one is step-up protected.
import { api } from './client'
import type { Permission } from '@/auth/permissions'

export interface ApiToken {
  id: number
  name: string
  /** Public start of the token, for example "cairn_Ab12Cd34", to tell tokens apart. */
  prefix: string
  permissions: Permission[]
  /** IP addresses or CIDR ranges; empty means any address. */
  allowedIps: string[]
  /** Unix seconds; 0 means the token never expires. */
  expiresAt: number
  /** Unix seconds; 0 when never used. */
  lastUsedAt: number
  /** Unix seconds. */
  createdAt: number
  /** Unix seconds when it was last taken back into use after going unused too long; 0: never. */
  reenabledAt?: number
  /** It went unused for longer than the panel allows and is refused until taken back into use. */
  idle?: boolean
}

/** The panel's API token policy (its security settings); 0 means no limit, or off. */
export interface TokenPolicy {
  /** The longest lifetime of a new token in days. */
  maxDays: number
  /** The lifetime the form preselects; 0: never expires. */
  defaultDays: number
  /** Tokens unused for this many days stop working. */
  idleDays: number
}

/** The policy of servers older than it: what the form offered before. */
export const NO_TOKEN_POLICY: TokenPolicy = { maxDays: 0, defaultDays: 30, idleDays: 0 }

export interface CreateTokenRequest {
  name: string
  permissions: Permission[]
  /** 0 means the token never expires. */
  expiresInDays: number
  allowedIps: string[]
}

export interface CreatedToken {
  /** The secret token; the server returns it only in this response. */
  token: string
  info: ApiToken
}

export async function fetchTokens(): Promise<{ tokens: ApiToken[]; policy: TokenPolicy }> {
  const answer = await api.get<{ tokens: ApiToken[]; policy?: TokenPolicy }>('/me/tokens')
  return { tokens: answer.tokens, policy: answer.policy ?? NO_TOKEN_POLICY }
}

/** Takes a token that went unused for too long back into use (re-authenticates). */
export function reenableToken(id: number): Promise<void> {
  return api.post<void>(`/me/tokens/${id}/reenable`)
}

export function createToken(body: CreateTokenRequest): Promise<CreatedToken> {
  return api.post<CreatedToken>('/me/tokens', body)
}

export function revokeToken(id: number): Promise<void> {
  return api.delete<void>(`/me/tokens/${id}`)
}
