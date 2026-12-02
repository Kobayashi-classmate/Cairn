// SPDX-License-Identifier: AGPL-3.0-only
//
// Images as the Docker page shows them: their name, and what a prune would
// remove (its preview; the engine decides in the end).
import type { DockerImage } from '@/api/docker-images'
import { shortId } from './containers'

/** An image's name: its first tag, else its short ID. */
export function imageName(image: Pick<DockerImage, 'id' | 'tags'>): string {
  return image.tags[0] ?? shortId(image.id)
}

/**
 * The images a prune would remove: those no container uses, of them only
 * the dangling ones (without a tag) unless `all`.
 */
export function prunable(images: readonly DockerImage[], all: boolean): DockerImage[] {
  return images.filter((image) => image.containers === 0 && (all || image.dangling))
}

/** Their size together: layers they share count in each, so what a prune frees is at most this. */
export function totalSize(images: readonly DockerImage[]): number {
  return images.reduce((sum, image) => sum + image.size, 0)
}
