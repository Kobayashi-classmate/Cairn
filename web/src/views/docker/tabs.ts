// SPDX-License-Identifier: AGPL-3.0-only
//
// The tabs of the Docker page, in the order they are shown; the first is
// the page's default. A tab is one entry here and one component, which
// gets the engine's status and a way to reload it (TabProps). The parts of
// the Docker milestone add theirs in this order: containers (which then
// comes first and becomes the default), compose, images, networks,
// volumes, cleanup, engine.
import { defineAsyncComponent, type Component } from 'vue'
import type { DockerStatus } from '@/api/docker'
import type { Permission } from '@/auth/permissions'

export interface DockerTab {
  /** Its value in the address (?tab=). */
  value: string
  /** i18n key of its label (docker.tabs.*). */
  labelKey: string
  component: Component
  /** Shown only with this permission (docker.read when not set). */
  permission?: Permission
}

/** The props every tab component takes. */
export interface TabProps {
  status: DockerStatus
  /** Reads the engine's status again (after a job, say). */
  reload: () => Promise<void>
}

export const DOCKER_TABS: readonly DockerTab[] = [
  { value: 'compose', labelKey: 'docker.tabs.compose', component: defineAsyncComponent(() => import('./ComposeTab.vue')) },
  { value: 'networks', labelKey: 'docker.tabs.networks', component: defineAsyncComponent(() => import('./NetworksTab.vue')) },
  { value: 'volumes', labelKey: 'docker.tabs.volumes', component: defineAsyncComponent(() => import('./VolumesTab.vue')) },
  // Disk usage and the cleanup; after volumes, before the engine.
  { value: 'cleanup', labelKey: 'docker.tabs.cleanup', component: defineAsyncComponent(() => import('./CleanupTab.vue')) },
  { value: 'containers', labelKey: 'docker.tabs.containers', component: defineAsyncComponent(() => import('./ContainersTab.vue')) },
  { value: 'images', labelKey: 'docker.tabs.images', component: defineAsyncComponent(() => import('./ImagesTab.vue')) },
  { value: 'engine', labelKey: 'docker.tabs.engine', component: defineAsyncComponent(() => import('./EngineTab.vue')) },
]
