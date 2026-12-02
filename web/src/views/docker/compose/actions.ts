// SPDX-License-Identifier: AGPL-3.0-only
//
// What can be done to a Compose project, shared by the list and the
// drawer: starting, stopping and restarting (docker.operate), deploying,
// pulling, taking down and deleting (docker.manage), each a job in the job
// dock. The questions with more than one choice (deploy, delete) go
// through ChoiceDialog, which the tab renders once.
import { reactive, shallowRef } from 'vue'
import {
  controlComposeProject,
  deleteComposeProject,
  deployComposeProject,
  downComposeProject,
  pullComposeProject,
  type ComposeControl,
  type ComposeProject,
} from '@/api/docker-compose'
import type { Job } from '@/api/jobs'
import { confirmAction } from '@/composables/useConfirmDialog'
import { projectDir } from '@/docker/compose'
import { i18n } from '@/i18n'
import { launchJob } from '@/jobs/dock'

/** A choice of a ChoiceDialog: a checkbox. */
export interface Choice {
  key: string
  label: string
  hint?: string
  checked?: boolean
}

export interface ChoiceOptions {
  title: string
  description: string
  /** A path or address, shown as is. */
  detail?: string
  warning?: string
  choices: Choice[]
  confirmLabel: string
  destructive?: boolean
  /** The user types this text to enable the button. */
  typeToConfirm?: string
  /** Runs when confirmed with the choices made; the dialog shows its error and stays open. */
  run: (values: Record<string, boolean>) => Promise<void>
}

export interface ChoiceRequest {
  options: ChoiceOptions
  resolve: (confirmed: boolean) => void
}

/** The choice dialog on screen, if any. */
export const choiceRequest = shallowRef<ChoiceRequest | null>(null)

export function askChoices(options: ChoiceOptions): Promise<boolean> {
  choiceRequest.value?.resolve(false)
  return new Promise<boolean>((resolve) => {
    choiceRequest.value = { options, resolve }
  })
}

/** The projects with a job of theirs running, by name. */
export const composeBusy = reactive(new Map<string, string>())

/**
 * Starts a project's job, which the job dock follows; `done` runs when it
 * ends (the page reloads the projects). With `rethrow` the reason it could
 * not start goes to the caller (a dialog shows it).
 */
export async function runProjectJob(
  name: string,
  kind: string,
  start: () => Promise<Job>,
  done: () => void,
  rethrow = false,
): Promise<Job | null> {
  composeBusy.set(name, kind)
  try {
    const job = await launchJob(start, {
      rethrow,
      onFinished: () => {
        composeBusy.delete(name)
        done()
      },
    })
    if (!job) composeBusy.delete(name)
    return job
  } catch (err) {
    composeBusy.delete(name)
    throw err
  }
}

function t(key: string, named: Record<string, unknown> = {}, plural?: number): string {
  return plural === undefined ? i18n.global.t(key, named) : i18n.global.t(key, named, plural)
}

/** Starts, stops or restarts a project; stopping and restarting ask first. */
export function controlProject(project: ComposeProject, action: ComposeControl, done: () => void): void {
  const run = (rethrow: boolean) =>
    runProjectJob(project.name, action, () => controlComposeProject(project.name, action), done, rethrow).then(() => undefined)
  if (action === 'start') {
    void run(false)
    return
  }
  void confirmAction({
    title: t(`docker.compose.${action}.title`, { name: project.name }),
    description: t(`docker.compose.${action}.text`, { running: project.running }, project.running),
    confirmLabel: t(`docker.compose.action.${action}`),
    destructive: action === 'stop',
    run: () => run(true),
  })
}

/** Deploys a project: pull first, recreate, open the ports, as chosen. */
export function askDeploy(project: ComposeProject, done: () => void): void {
  void askChoices({
    title: t('docker.compose.deploy.title', { name: project.name }),
    description: project.deployedAt ? t('docker.compose.deploy.textAgain') : t('docker.compose.deploy.text'),
    detail: `${projectDir(project.name)}/compose.yaml`,
    choices: [
      { key: 'pull', label: t('docker.compose.deploy.pull'), hint: t('docker.compose.deploy.pullHint'), checked: !project.deployedAt },
      { key: 'recreate', label: t('docker.compose.deploy.recreate'), hint: t('docker.compose.deploy.recreateHint') },
      { key: 'openPorts', label: t('docker.compose.deploy.openPorts'), hint: t('docker.compose.deploy.openPortsHint'), checked: project.openPorts === true },
    ],
    confirmLabel: t('docker.compose.action.deploy'),
    run: async (values) => {
      await runProjectJob(
        project.name,
        'deploy',
        () => deployComposeProject(project.name, { pull: values.pull === true, recreate: values.recreate === true, openPorts: values.openPorts === true }),
        done,
        true,
      )
    },
  })
}

/** Pulls a project's images without deploying it. */
export function pullProject(project: ComposeProject, done: () => void): void {
  void runProjectJob(project.name, 'pull', () => pullComposeProject(project.name), done)
}

/** Takes a project down: its containers and networks, its volumes when ticked. */
export function askDown(project: ComposeProject, done: () => void): void {
  void confirmAction({
    title: t('docker.compose.down.title', { name: project.name }),
    description: (volumes) => (volumes ? t('docker.compose.down.textVolumes') : t('docker.compose.down.text')),
    confirmLabel: t('docker.compose.down.confirm'),
    destructive: true,
    option: { label: t('docker.compose.down.volumes') },
    run: async (volumes) => {
      await runProjectJob(project.name, 'down', () => downComposeProject(project.name, volumes), done, true)
    },
  })
}

/** Deletes a project after its name is typed; `deleted` runs once the job started. */
export function askDelete(project: ComposeProject, done: () => void, deleted?: () => void): void {
  void askChoices({
    title: t('docker.compose.delete.title', { name: project.name }),
    description: t('docker.compose.delete.text'),
    detail: projectDir(project.name),
    choices: [
      { key: 'volumes', label: t('docker.compose.delete.volumes') },
      { key: 'keepFiles', label: t('docker.compose.delete.keepFiles'), hint: t('docker.compose.delete.keepFilesHint') },
    ],
    confirmLabel: t('docker.compose.delete.confirm'),
    destructive: true,
    typeToConfirm: project.name,
    run: async (values) => {
      const job = await runProjectJob(
        project.name,
        'delete',
        () => deleteComposeProject(project.name, values.volumes === true, values.keepFiles === true),
        done,
        true,
      )
      if (job) deleted?.()
    },
  })
}
