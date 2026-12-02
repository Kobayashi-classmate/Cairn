// SPDX-License-Identifier: AGPL-3.0-only
//
// Containers as the Docker page shows them: their state in colour, their
// ports in short, which actions fit their state, log lines followed by
// polling, and the create form's rules (internal/helperapi
// docker_containers.go and docker_names.go; the server checks again).
import type {
  ContainerAction,
  DockerContainer,
  DockerContainerCreate,
  DockerLogLine,
  DockerPort,
  RestartPolicy,
} from '@/api/docker-containers'
import type { Tone } from '@/lib/tone'

/** The engine's state with its health in a colour. */
export function containerTone(state: string, health?: string): Tone {
  switch (state) {
    case 'running':
      return health === 'unhealthy' ? 'warning' : health === 'starting' ? 'progress' : 'success'
    case 'paused':
    case 'restarting':
      return 'warning'
    case 'removing':
      return 'progress'
    case 'dead':
      return 'destructive'
    default:
      return 'neutral'
  }
}

/** States the list filters on. */
export type StateFilter = '' | 'running' | 'stopped' | 'paused'

export function matchesState(container: DockerContainer, filter: StateFilter): boolean {
  switch (filter) {
    case 'running':
      return container.state === 'running' || container.state === 'restarting'
    case 'paused':
      return container.state === 'paused'
    case 'stopped':
      return ['created', 'exited', 'dead'].includes(container.state)
    default:
      return true
  }
}

/** The project filter's value for containers of no Compose project. */
export const NO_PROJECT = '\u0000none'

export function matchesProject(container: DockerContainer, project: string): boolean {
  if (project === '') return true
  if (project === NO_PROJECT) return !container.project
  return container.project === project
}

/** The Compose projects among the containers, sorted. */
export function projectsOf(containers: readonly DockerContainer[]): string[] {
  return [...new Set(containers.flatMap((c) => (c.project ? [c.project] : [])))].sort()
}

/** Whether an address publishes to every address of the host. */
function everyAddress(ip: string | undefined): boolean {
  return ip === '' || ip === '0.0.0.0' || ip === '::'
}

/**
 * Ports in short: "127.0.0.1:8080→80/tcp", "8080→80/tcp" on every address
 * (the engine lists IPv4 and IPv6 apart; they read as one), "80/tcp" when
 * only exposed.
 */
export function portLabels(ports: readonly DockerPort[]): string[] {
  const out: string[] = []
  for (const port of ports) {
    let label: string
    if (!port.publicPort) label = `${port.privatePort}/${port.type}`
    else if (everyAddress(port.ip)) label = `${port.publicPort}→${port.privatePort}/${port.type}`
    else label = `${port.ip?.includes(':') ? `[${port.ip}]` : port.ip}:${port.publicPort}→${port.privatePort}/${port.type}`
    if (!out.includes(label)) out.push(label)
  }
  return out
}

/** The actions a container's state allows, besides removing it. */
export function containerActions(state: string): ContainerAction[] {
  switch (state) {
    case 'running':
      return ['stop', 'restart', 'pause', 'kill']
    case 'paused':
      return ['unpause', 'kill']
    case 'restarting':
      return ['stop', 'kill']
    case 'created':
    case 'exited':
      return ['start']
    default:
      return []
  }
}

/** Whether the container runs (has processes: a terminal, resources and processes can be shown). */
export function isRunning(state: string): boolean {
  return state === 'running'
}

/** A short form of an ID, as the docker command prints it. */
export function shortId(id: string): string {
  return id.replace(/^sha256:/, '').slice(0, 12)
}

// ---- Logs ------------------------------------------------------------------

/** Lines a log view keeps while it follows. */
export const LOG_KEEP = 5000
export const LOG_TAILS = [100, 500, 1000, 5000] as const

/**
 * Adds the lines of a poll to those shown: only those after the last one
 * (a poll asks from the last line's time, and the engine's times are
 * fixed-width UTC, so they compare as text), keeping the newest `keep`.
 */
export function appendLogLines(current: readonly DockerLogLine[], next: readonly DockerLogLine[], keep = LOG_KEEP): DockerLogLine[] {
  const last = current.at(-1)?.time ?? ''
  const fresh = last ? next.filter((line) => line.time === '' || line.time > last) : next
  const all = fresh.length > 0 ? [...current, ...fresh] : [...current]
  return all.length > keep ? all.slice(all.length - keep) : all
}

/** A log line's time in milliseconds (the engine's nanoseconds cut to what Date reads). */
export function logTimeMs(time: string): number | null {
  if (!time) return null
  const ms = Date.parse(time.replace(/\.(\d{3})\d*Z$/, '.$1Z'))
  return Number.isNaN(ms) ? null : ms
}

// ---- The create form ---------------------------------------------------------

const OBJECT_NAME = /^[a-zA-Z0-9][a-zA-Z0-9_.-]{1,127}$/
const ENV_NAME = /^[A-Za-z_][A-Za-z0-9_.-]{0,254}$/
const LABEL_KEY = /^[A-Za-z0-9][A-Za-z0-9._/-]{0,254}$/
const DOCKER_USER = /^(?:[a-z_][a-z0-9_.-]{0,31}|[0-9]{1,10})(?::(?:[a-z_][a-z0-9_.-]{0,31}|[0-9]{1,10}))?$/
const SHELL = /^\/[A-Za-z0-9._+/-]{1,254}$/
const IMAGE_REF = new RegExp(
  '^(?:((?:[a-zA-Z0-9]|[a-zA-Z0-9][a-zA-Z0-9-]*[a-zA-Z0-9])(?:\\.(?:[a-zA-Z0-9]|[a-zA-Z0-9][a-zA-Z0-9-]*[a-zA-Z0-9]))*(?::[0-9]{1,5})?)/)?' +
    '([a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*)' +
    '(?::([A-Za-z0-9_][A-Za-z0-9_.-]{0,127}))?' +
    '(?:@([A-Za-z][A-Za-z0-9]*(?:[-_+.][A-Za-z][A-Za-z0-9]*)*:[0-9a-fA-F]{32,}))?$',
)

/** A container's, network's or volume's name. */
export function isObjectName(value: string): boolean {
  return OBJECT_NAME.test(value)
}

/** An image reference ("nginx", "nginx:1.30", "ghcr.io/team/app@sha256:…"). */
export function isImageRef(value: string): boolean {
  return value.length <= 512 && IMAGE_REF.test(value)
}

/** An absolute path without "." or ".." parts, doubled or trailing "/". */
export function isAbsPath(value: string): boolean {
  if (!value.startsWith('/') || value.length > 4096 || value.includes('\u0000')) return false
  if (value === '/') return true
  return value.slice(1).split('/').every((part) => part !== '' && part !== '.' && part !== '..')
}

/** A shell to run in a container: an absolute path of plain characters. */
export function isShellPath(value: string): boolean {
  return SHELL.test(value) && isAbsPath(value)
}

/** A user in a container: a name or ID, with a group perhaps. */
export function isContainerUser(value: string): boolean {
  return DOCKER_USER.test(value)
}

export function isPort(value: string): boolean {
  if (!/^[1-9]\d{0,4}$/.test(value)) return false
  return Number(value) <= 65535
}

/**
 * Splits a command line into its arguments the way a shell would quote
 * them: spaces separate, '…' and "…" keep spaces, a backslash escapes the
 * next character (outside single quotes). Null when a quote is not
 * closed.
 */
export function splitCommand(line: string): string[] | null {
  const args: string[] = []
  let current = ''
  let started = false
  let quote: '"' | "'" | null = null
  for (let i = 0; i < line.length; i++) {
    const ch = line[i] as string
    if (quote === "'") {
      if (ch === "'") quote = null
      else current += ch
      continue
    }
    if (ch === '\\' && i + 1 < line.length) {
      current += line[++i]
      started = true
      continue
    }
    if (quote === '"') {
      if (ch === '"') quote = null
      else current += ch
      continue
    }
    if (ch === "'" || ch === '"') {
      quote = ch
      started = true
    } else if (/\s/.test(ch)) {
      if (started) args.push(current)
      current = ''
      started = false
    } else {
      current += ch
      started = true
    }
  }
  if (quote) return null
  if (started) args.push(current)
  return args
}

export interface PortRow {
  hostPort: string
  containerPort: string
  protocol: 'tcp' | 'udp'
  /** Published on every address, not 127.0.0.1 only. */
  everywhere: boolean
  /** Let it in through the firewall (every address only). */
  open: boolean
}

export interface MountRow {
  type: 'volume' | 'bind'
  source: string
  target: string
  readOnly: boolean
}

export interface CreateForm {
  image: string
  name: string
  command: string
  env: { name: string; value: string }[]
  ports: PortRow[]
  mounts: MountRow[]
  network: string
  restart: RestartPolicy
  retries: string
  /** MiB. */
  memory: string
  cpus: string
  labels: { key: string; value: string }[]
  start: boolean
}

export function emptyCreateForm(): CreateForm {
  return {
    image: '',
    name: '',
    command: '',
    env: [],
    ports: [],
    mounts: [],
    network: '',
    restart: 'unless-stopped',
    retries: '',
    memory: '',
    cpus: '',
    labels: [],
    start: true,
  }
}

/** A problem with a field: an i18n key under docker.containers.create.error, with its parameters. */
export interface FormProblem {
  key: string
  params?: Record<string, string | number>
}

export const LIMITS = { env: 128, ports: 64, mounts: 32, labels: 64, args: 64, memoryMin: 6, memoryMax: 1 << 20, cpusMax: 1024, retriesMax: 100 }

/** The form's problems by field (image, name, command, env, ports, mounts, network, retries, memory, cpus, labels). */
export function createProblems(form: CreateForm): Record<string, FormProblem> {
  const out: Record<string, FormProblem> = {}
  const image = form.image.trim()
  if (!image) out.image = { key: 'imageRequired' }
  else if (!isImageRef(image)) out.image = { key: 'image' }
  if (form.name.trim() && !isObjectName(form.name.trim())) out.name = { key: 'name' }
  const args = splitCommand(form.command)
  if (args === null) out.command = { key: 'commandQuote' }
  else if (args.length > LIMITS.args) out.command = { key: 'commandLong', params: { max: LIMITS.args } }
  const names = new Set<string>()
  for (const variable of form.env) {
    const name = variable.name.trim()
    if (!ENV_NAME.test(name)) out.env = { key: 'envName', params: { name } }
    else if (names.has(name)) out.env = { key: 'envTwice', params: { name } }
    if (variable.value.includes('\u0000')) out.env = { key: 'envName', params: { name } }
    names.add(name)
    if (out.env) break
  }
  if (form.env.length > LIMITS.env) out.env = { key: 'tooMany', params: { max: LIMITS.env } }
  const published = new Set<string>()
  for (const port of form.ports) {
    if (!isPort(port.hostPort.trim()) || !isPort(port.containerPort.trim())) {
      out.ports = { key: 'port' }
      break
    }
    const key = `${port.everywhere ? '' : '127.0.0.1'}:${Number(port.hostPort)}/${port.protocol}`
    if (published.has(key)) {
      out.ports = { key: 'portTwice', params: { port: Number(port.hostPort) } }
      break
    }
    published.add(key)
  }
  if (form.ports.length > LIMITS.ports) out.ports = { key: 'tooMany', params: { max: LIMITS.ports } }
  const targets = new Set<string>()
  for (const mount of form.mounts) {
    const source = mount.source.trim()
    const target = mount.target.trim()
    if (mount.type === 'volume' ? !isObjectName(source) : !isAbsPath(source)) out.mounts = { key: mount.type === 'volume' ? 'volume' : 'hostPath' }
    else if (!isAbsPath(target) || target === '/') out.mounts = { key: 'target' }
    else if (targets.has(target)) out.mounts = { key: 'targetTwice', params: { target } }
    targets.add(target)
    if (out.mounts) break
  }
  if (form.mounts.length > LIMITS.mounts) out.mounts = { key: 'tooMany', params: { max: LIMITS.mounts } }
  if (form.network.trim() && !isObjectName(form.network.trim())) out.network = { key: 'network' }
  if (form.restart === 'on-failure' && form.retries.trim()) {
    const n = Number(form.retries.trim())
    if (!/^\d+$/.test(form.retries.trim()) || n > LIMITS.retriesMax) out.retries = { key: 'retries', params: { max: LIMITS.retriesMax } }
  }
  if (form.memory.trim()) {
    const n = Number(form.memory.trim())
    if (!/^\d+$/.test(form.memory.trim()) || n < LIMITS.memoryMin || n > LIMITS.memoryMax) {
      out.memory = { key: 'memory', params: { min: LIMITS.memoryMin, max: LIMITS.memoryMax } }
    }
  }
  if (form.cpus.trim()) {
    const n = Number(form.cpus.trim())
    if (!/^\d+(\.\d{1,2})?$/.test(form.cpus.trim()) || n < 0.01 || n > LIMITS.cpusMax) out.cpus = { key: 'cpus', params: { max: LIMITS.cpusMax } }
  }
  const keys = new Set<string>()
  for (const label of form.labels) {
    const key = label.key.trim()
    if (!LABEL_KEY.test(key)) out.labels = { key: 'labelKey', params: { key } }
    else if (key.startsWith('cairn.')) out.labels = { key: 'labelOurs', params: { key } }
    else if (keys.has(key)) out.labels = { key: 'labelTwice', params: { key } }
    keys.add(key)
    if (out.labels) break
  }
  if (form.labels.length > LIMITS.labels) out.labels = { key: 'tooMany', params: { max: LIMITS.labels } }
  return out
}

/** The request of a valid form. */
export function createSpec(form: CreateForm): DockerContainerCreate {
  const spec: DockerContainerCreate = { image: form.image.trim(), start: form.start }
  if (form.name.trim()) spec.name = form.name.trim()
  const args = splitCommand(form.command) ?? []
  if (args.length > 0) spec.command = args
  if (form.env.length > 0) spec.env = form.env.map((variable) => `${variable.name.trim()}=${variable.value}`)
  if (form.ports.length > 0) {
    spec.ports = form.ports.map((port) => ({
      hostIp: port.everywhere ? '' : '127.0.0.1',
      hostPort: Number(port.hostPort),
      containerPort: Number(port.containerPort),
      protocol: port.protocol,
      ...(port.everywhere && port.open ? { open: true } : {}),
    }))
  }
  if (form.mounts.length > 0) {
    spec.mounts = form.mounts.map((mount) => ({
      type: mount.type,
      source: mount.source.trim(),
      target: mount.target.trim(),
      ...(mount.readOnly ? { readOnly: true } : {}),
    }))
  }
  if (form.network.trim()) spec.network = form.network.trim()
  spec.restart = form.restart
  if (form.restart === 'on-failure' && form.retries.trim()) spec.restartRetries = Number(form.retries.trim())
  if (form.memory.trim()) spec.memory = Number(form.memory.trim()) * 1024 * 1024
  if (form.cpus.trim()) spec.cpus = Number(form.cpus.trim())
  if (form.labels.length > 0) spec.labels = Object.fromEntries(form.labels.map((label) => [label.key.trim(), label.value]))
  return spec
}

/** Networks to suggest: those the containers use, and the engine's own. */
export function networkSuggestions(containers: readonly DockerContainer[], locked: boolean): string[] {
  const names = new Set<string>(['bridge', 'none'])
  if (!locked) names.add('host')
  for (const container of containers) for (const network of container.networks) names.add(network)
  return [...names].sort()
}
