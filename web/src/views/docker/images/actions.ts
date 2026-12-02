// SPDX-License-Identifier: AGPL-3.0-only
//
// Image actions shared by the images table and the image drawer: pulling
// (a job), removing (asks first; one that containers use only when the
// user agrees to force it), and pruning with a preview of what goes.
import { pruneImages, pullImage, removeImage, type DockerImage } from '@/api/docker-images'
import { confirmAction } from '@/composables/useConfirmDialog'
import { imageName, prunable, totalSize } from '@/docker/images'
import { i18n } from '@/i18n'
import { formatBytes } from '@/i18n/format'
import { launchJob } from '@/jobs/dock'
import { notifySuccess } from '@/lib/notify'

/** Starts a pull; rejects with the server's answer (the dialog shows it). */
export async function startPull(image: string, done: () => void): Promise<void> {
  await launchJob(() => pullImage(image), { rethrow: true, onFinished: done })
}

/** Asks before removing an image (every tag of it); resolves true once removed. */
export function askRemoveImage(image: Pick<DockerImage, 'id' | 'tags' | 'containers'>, done: () => void | Promise<void>): Promise<boolean> {
  const { t } = i18n.global
  const name = imageName(image)
  const used = image.containers > 0
  const parts = [image.tags.length > 1 ? t('docker.images.remove.tags', { tags: image.tags.join(', ') }) : t('docker.images.remove.text')]
  if (used) parts.push(t('docker.images.remove.inUse', { count: image.containers }, image.containers))
  return confirmAction({
    title: t('docker.images.remove.title', { name }),
    description: parts.join(' '),
    confirmLabel: t('docker.images.remove.confirm'),
    destructive: true,
    ...(used ? { option: { label: t('docker.images.remove.force'), required: true } } : {}),
    run: async (force) => {
      try {
        await removeImage(image.id, used && force)
        notifySuccess(t('docker.images.remove.done', { name }))
      } finally {
        await done()
      }
    },
  })
}

/**
 * Asks before pruning, with what would go: the dangling images, or with
 * the option ticked every image no container uses.
 */
export function askPrune(images: readonly DockerImage[], done: () => void): Promise<boolean> {
  const { t } = i18n.global
  const describe = (all: boolean) => {
    const list = prunable(images, all)
    if (list.length === 0) return t('docker.images.prune.nothing')
    const names = list.slice(0, 8).map(imageName).join(', ')
    const more = list.length > 8 ? ` ${t('docker.images.prune.more', { count: list.length - 8 })}` : ''
    return t('docker.images.prune.preview', { count: list.length, size: formatBytes(totalSize(list)), names }, list.length) + more
  }
  return confirmAction({
    title: t('docker.images.prune.title'),
    description: (all) => describe(all),
    confirmLabel: t('docker.images.prune.confirm'),
    destructive: true,
    option: { label: t('docker.images.prune.all') },
    run: async (all) => {
      await launchJob(() => pruneImages(all), { rethrow: true, onFinished: done })
    },
  })
}
