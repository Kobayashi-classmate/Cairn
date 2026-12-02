// SPDX-License-Identifier: AGPL-3.0-only
//
// Container actions shared by the table, its "more" menu and the drawer.
// Starting, pausing and unpausing run at once; stopping, restarting and
// killing a running container ask first, as does removing one. Every
// action is synchronous: the list reloads when it returns.
import { reactive } from 'vue'
import { removeContainer, runContainerAction, type ContainerAction } from '@/api/docker-containers'
import { confirmAction } from '@/composables/useConfirmDialog'
import { i18n } from '@/i18n'
import { notifyError, notifySuccess } from '@/lib/notify'
import { onAccountReset } from '@/stores/accountReset'
import { useSessionStore } from '@/stores/session'

/** What the actions need of a container. */
export interface ContainerRef {
  id: string
  name: string
  state: string
}

/** Containers with an action under way in this tab. */
const busy = reactive(new Set<string>())
onAccountReset(() => busy.clear())

export function containerBusy(id: string): boolean {
  return busy.has(id)
}

export function canOperate(): boolean {
  return useSessionStore().can('docker.operate')
}

export function canManage(): boolean {
  return useSessionStore().can('docker.manage')
}

async function run(container: ContainerRef, action: ContainerAction, done: () => void | Promise<void>, rethrow: boolean): Promise<void> {
  const { t } = i18n.global
  busy.add(container.id)
  try {
    await runContainerAction(container.id, action)
    notifySuccess(t(`docker.containers.action.done.${action}`, { name: container.name }))
  } catch (err) {
    if (rethrow) throw err
    notifyError(err)
  } finally {
    busy.delete(container.id)
    await done()
  }
}

/** Runs an action, asking first for those that end what the container does. */
export function containerAction(container: ContainerRef, action: ContainerAction, done: () => void | Promise<void>): void {
  const { t } = i18n.global
  if (action === 'start' || action === 'pause' || action === 'unpause') {
    void run(container, action, done, false)
    return
  }
  void confirmAction({
    title: t(`docker.containers.action.confirm.${action}Title`, { name: container.name }),
    description: t(`docker.containers.action.confirm.${action}Text`),
    confirmLabel: t(`docker.containers.action.${action}`),
    destructive: action === 'kill' || action === 'stop',
    run: () => run(container, action, done, true),
  })
}

/**
 * Asks before removing a container: a running one is stopped first
 * (forced); its anonymous volumes go too when ticked. Resolves true once
 * removed.
 */
export function askRemoveContainer(container: ContainerRef, done: () => void | Promise<void>): Promise<boolean> {
  const { t } = i18n.global
  const running = container.state === 'running' || container.state === 'paused' || container.state === 'restarting'
  return confirmAction({
    title: t('docker.containers.remove.title', { name: container.name }),
    description: running ? t('docker.containers.remove.textRunning') : t('docker.containers.remove.text'),
    confirmLabel: t('docker.containers.remove.confirm'),
    destructive: true,
    option: { label: t('docker.containers.remove.volumes') },
    run: async (volumes) => {
      try {
        await removeContainer(container.id, { force: running, volumes })
        notifySuccess(t('docker.containers.remove.done', { name: container.name }))
      } finally {
        await done()
      }
    },
  })
}
