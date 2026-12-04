// SPDX-License-Identifier: AGPL-3.0-only
//
// Intrusion prevention (`guard.read` to view, `guard.manage` to change;
// every change is step-up protected and refused to API tokens): a daemon
// of its own counts failed sign-ins to SSH and the panel and blocks the
// addresses that fail too often, in an nftables table of its own. It works
// whether the firewall is on or off. The shapes are in guardTypes.ts.
import { api } from './client'
import type {
  GuardAllowEntry,
  GuardAllowRequest,
  GuardBan,
  GuardBanRequest,
  GuardRecord,
  GuardSettings,
  GuardUnbanRequest,
  GuardView,
} from './guardTypes'

export type * from './guardTypes'

export function fetchGuard(signal?: AbortSignal): Promise<GuardView> {
  return api.get<GuardView>('/guard', { signal })
}

export async function fetchGuardHistory(limit: number, signal?: AbortSignal): Promise<GuardRecord[]> {
  const res = await api.get<{ history: GuardRecord[] }>(`/guard/history?limit=${limit}`, { signal })
  return res.history ?? []
}

export function saveGuardSettings(body: GuardSettings): Promise<GuardView> {
  return api.put<GuardView>('/guard/settings', body)
}

export function addGuardAllow(body: GuardAllowRequest): Promise<GuardAllowEntry> {
  return api.post<GuardAllowEntry>('/guard/allow', body)
}

export function deleteGuardAllow(address: string): Promise<void> {
  return api.delete<void>(`/guard/allow?address=${encodeURIComponent(address)}`)
}

export async function unbanGuard(body: GuardUnbanRequest): Promise<GuardBan[]> {
  const res = await api.post<{ bans: GuardBan[] }>('/guard/unban', body)
  return res.bans ?? []
}

export async function banGuard(body: GuardBanRequest): Promise<GuardBan[]> {
  const res = await api.post<{ bans: GuardBan[] }>('/guard/ban', body)
  return res.bans ?? []
}
