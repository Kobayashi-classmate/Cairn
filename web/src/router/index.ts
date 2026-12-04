// SPDX-License-Identifier: AGPL-3.0-only
import { createRouter, createWebHistory, type Router, type RouteRecordRaw } from 'vue-router'
import { setSecondFactorHandler, setUnauthorizedHandler } from '@/api/client'
import { fetchMeta } from '@/api/session'
import type { Permission } from '@/auth/permissions'
import { SECOND_FACTOR_ROUTE, secondFactorRedirect } from '@/auth/secondFactor'
import { legacyFilesQuery } from '@/files/route'
import { legacyJobQuery, withJobLog } from '@/jobs/logRoute'
import { homeLocation } from '@/layouts/navigation'
import { useSessionStore } from '@/stores/session'

declare module 'vue-router' {
  interface RouteMeta {
    /** Only for signed-in users; inherited by child routes. */
    requiresAuth?: boolean
    /** i18n key of the page title shown in the browser tab. */
    titleKey?: string
    /** Key of the sider entry to highlight. */
    navKey?: string
    /** Permission needed to open the page. */
    permission?: Permission
  }
}

/** Sub-items of the old site page's tabs, as sub-items of the site drawer. */
const OLD_SITE_TABS: Record<string, string> = { overview: 'overview', process: 'app', settings: 'overview', logs: 'logs' }

/** The sites page query that opens a site's drawer (on a sub-item). */
function siteDrawerQuery(code: string, tab: unknown): Record<string, string> {
  const query: Record<string, string> = { open: `site:${code}` }
  const sub = typeof tab === 'string' ? (OLD_SITE_TABS[tab] ?? tab) : ''
  if (sub) query.section = sub
  return query
}

const routes: RouteRecordRaw[] = [
  {
    path: '/setup',
    name: 'setup',
    component: () => import('@/views/SetupView.vue'),
    meta: { titleKey: 'setup.title' },
  },
  {
    path: '/login',
    name: 'login',
    component: () => import('@/views/LoginView.vue'),
    meta: { titleKey: 'auth.login.title' },
  },
  {
    // The new address after the panel moved to another port: confirms the
    // move (a token in the fragment), then asks to sign in again.
    path: '/port-moved',
    name: 'port-moved',
    component: () => import('@/views/PortMovedView.vue'),
    meta: { titleKey: 'settings.panelMoved.title' },
  },
  {
    // Setting up two-step verification the panel requires of the account:
    // a full page outside the main layout, the only one open to it once
    // its grace period is over.
    path: '/second-factor',
    name: SECOND_FACTOR_ROUTE,
    component: () => import('@/views/SecondFactorView.vue'),
    meta: { requiresAuth: true, titleKey: 'auth.secondFactor.title' },
  },
  {
    // First-login wizard: a full page outside the main layout.
    path: '/welcome',
    name: 'welcome',
    component: () => import('@/views/WelcomeView.vue'),
    meta: { requiresAuth: true, titleKey: 'wizard.title', permission: 'software.manage' },
  },
  {
    path: '/',
    component: () => import('@/layouts/AppLayout.vue'),
    meta: { requiresAuth: true },
    children: [
      {
        path: '',
        name: 'overview',
        component: () => import('@/views/DashboardView.vue'),
        meta: { titleKey: 'dashboard.title', navKey: 'overview', permission: 'system.read' },
      },
      {
        path: 'sites',
        name: 'sites',
        component: () => import('@/views/SitesView.vue'),
        meta: { titleKey: 'sites.title', navKey: 'sites', permission: 'sites.read' },
      },
      {
        // Sites have no page of their own: their settings open in a drawer of
        // the sites page. Old links (also ?tab=logs) keep working.
        path: 'sites/:code',
        name: 'site',
        redirect: (to) => ({ name: 'sites', query: siteDrawerQuery(String(to.params.code), to.query.tab) }),
      },
      {
        path: 'certs',
        name: 'certs',
        component: () => import('@/views/CertsView.vue'),
        meta: { titleKey: 'certs.title', navKey: 'certs', permission: 'certs.read' },
      },
      {
        path: 'certs/:id',
        name: 'cert',
        redirect: (to) => ({ name: 'certs', query: { open: `cert:${String(to.params.id)}` } }),
      },
      {
        path: 'databases',
        name: 'databases',
        component: () => import('@/views/DatabasesView.vue'),
        meta: { titleKey: 'databases.title', navKey: 'databases', permission: 'databases.read' },
      },
      {
        path: 'docker',
        name: 'docker',
        component: () => import('@/views/DockerView.vue'),
        meta: { titleKey: 'docker.title', navKey: 'docker', permission: 'docker.read' },
      },
      {
        path: 'files',
        name: 'files',
        component: () => import('@/views/FilesView.vue'),
        meta: { titleKey: 'files.title', navKey: 'files', permission: 'files.read' },
        // Old addresses (?root=&path=, ?trash=1) open the same place.
        beforeEnter: (to) => {
          const query = legacyFilesQuery(to.query)
          return query ? { name: 'files', query, hash: to.hash } : true
        },
      },
      {
        path: 'terminal',
        name: 'terminal',
        component: () => import('@/views/TerminalView.vue'),
        meta: { titleKey: 'terminal.title', navKey: 'terminal', permission: 'terminal.use' },
      },
      {
        path: 'cron',
        name: 'cron',
        component: () => import('@/views/CronView.vue'),
        meta: { titleKey: 'cron.title', navKey: 'cron', permission: 'cron.read' },
      },
      {
        path: 'backups',
        name: 'backups',
        component: () => import('@/views/BackupsView.vue'),
        meta: { titleKey: 'backups.title', navKey: 'backups', permission: 'backups.read' },
      },
      {
        path: 'logs',
        name: 'logs',
        component: () => import('@/views/LogsView.vue'),
        meta: { titleKey: 'logs.title', navKey: 'logs', permission: 'logs.read' },
      },
      {
        path: 'firewall',
        name: 'firewall',
        component: () => import('@/views/FirewallView.vue'),
        meta: { titleKey: 'firewall.title', navKey: 'firewall', permission: 'firewall.read' },
      },
      {
        path: 'ssh',
        name: 'ssh',
        component: () => import('@/views/SshView.vue'),
        meta: { titleKey: 'ssh.title', navKey: 'ssh', permission: 'ssh.read' },
      },
      {
        path: 'host',
        name: 'host',
        component: () => import('@/views/HostView.vue'),
        meta: { titleKey: 'host.title', navKey: 'host', permission: 'host.read' },
      },
      {
        path: 'software',
        name: 'software',
        component: () => import('@/views/SoftwareView.vue'),
        meta: { titleKey: 'software.title', navKey: 'software', permission: 'software.read' },
      },
      {
        path: 'jobs',
        name: 'jobs',
        component: () => import('@/views/JobsView.vue'),
        meta: { titleKey: 'jobs.title', navKey: 'jobs' },
        // Old links (?open=job:<id>&section=) open the task drawer as it opens now.
        beforeEnter: (to) => {
          const query = legacyJobQuery(to.query)
          return query ? { name: 'jobs', query } : true
        },
      },
      {
        // Jobs have no page of their own: they open in a drawer over any
        // page (?job=<id>). Old links keep working.
        path: 'jobs/:id',
        name: 'job',
        redirect: (to) => ({ name: 'jobs', query: withJobLog({}, String(to.params.id)) }),
      },
      {
        path: 'users',
        name: 'users',
        component: () => import('@/views/UsersView.vue'),
        meta: { titleKey: 'users.title', navKey: 'users', permission: 'users.manage' },
      },
      {
        path: 'messages',
        name: 'messages',
        component: () => import('@/views/MessagesView.vue'),
        meta: { titleKey: 'messages.title', navKey: 'messages' },
        // Old links (?id=, from the banner of a critical message) open the message.
        beforeEnter: (to) => {
          const id = to.query.id
          if (typeof id !== 'string' || id === '') return true
          const { id: _id, ...rest } = to.query
          return { name: 'messages', query: { ...rest, open: `message:${id}` } }
        },
      },
      {
        path: 'audit',
        name: 'audit',
        component: () => import('@/views/AuditView.vue'),
        meta: { titleKey: 'audit.title', navKey: 'audit', permission: 'audit.read' },
      },
      {
        path: 'settings',
        component: () => import('@/views/SettingsView.vue'),
        meta: { titleKey: 'settings.title', navKey: 'settings' },
        children: [
          { path: '', name: 'settings', redirect: { name: 'settings-account' } },
          {
            path: 'account',
            name: 'settings-account',
            component: () => import('@/views/settings/AccountSettings.vue'),
          },
          {
            path: 'appearance',
            name: 'settings-appearance',
            component: () => import('@/views/settings/AppearanceSettings.vue'),
          },
          {
            path: 'security',
            name: 'settings-security',
            component: () => import('@/views/settings/SecuritySettings.vue'),
          },
          {
            path: 'sessions',
            name: 'settings-sessions',
            component: () => import('@/views/settings/SessionsSettings.vue'),
          },
          {
            path: 'tokens',
            name: 'settings-tokens',
            component: () => import('@/views/settings/TokenSettings.vue'),
          },
          {
            path: 'panel',
            name: 'settings-panel',
            component: () => import('@/views/settings/PanelSettings.vue'),
            meta: { permission: 'settings.read' },
          },
          {
            path: 'updates',
            name: 'settings-updates',
            component: () => import('@/views/settings/UpdateSettings.vue'),
            meta: { permission: 'settings.read' },
          },
          {
            path: 'cloud',
            name: 'settings-cloud',
            component: () => import('@/views/settings/CloudSettings.vue'),
            meta: { permission: 'settings.read' },
          },
          {
            path: 'modules',
            name: 'settings-modules',
            component: () => import('@/views/settings/ModuleSettings.vue'),
            meta: { permission: 'settings.read' },
          },
          {
            path: 'notifications',
            name: 'settings-notifications',
            component: () => import('@/views/settings/NotificationSettings.vue'),
            meta: { permission: 'notify.manage' },
          },
          {
            path: 'api',
            name: 'settings-api',
            component: () => import('@/views/settings/ApiReference.vue'),
          },
        ],
      },
    ],
  },
  { path: '/:pathMatch(.*)*', redirect: '/' },
]

function loginLocation(returnTo: string) {
  return { name: 'login', query: returnTo === '/' ? {} : { redirect: returnTo } }
}

export function createAppRouter(): Router {
  const router = createRouter({
    history: createWebHistory(import.meta.env.BASE_URL),
    routes,
  })

  router.beforeEach(async (to) => {
    const session = useSessionStore()
    await session.init()
    // App.vue renders the startup error instead of any page.
    if (session.bootError) return true

    if (session.setupRequired) {
      if (to.name === 'setup') return true
      // Keep the one-time token if the setup link pointed somewhere else.
      const token = to.query.token
      return { name: 'setup', query: typeof token === 'string' ? { token } : {} }
    }
    if (to.name === 'setup') {
      return session.isAuthenticated ? homeLocation(router) : { name: 'login' }
    }
    if (to.meta.requiresAuth && !session.isAuthenticated) {
      return loginLocation(to.fullPath)
    }
    if (to.name === 'login' && session.isAuthenticated) {
      return homeLocation(router)
    }
    // An account the panel requires two-step verification of: once its
    // grace period is over, only the enrolment page is open to it.
    if (session.isAuthenticated) {
      const redirect = secondFactorRedirect(session.secondFactor, typeof to.name === 'string' ? to.name : null)
      if (redirect === 'enrol') return { name: SECOND_FACTOR_ROUTE }
      if (redirect === 'home') return homeLocation(router)
    }
    // Pages the role may not open lead to the first page it may.
    if (to.meta.permission && !session.can(to.meta.permission)) {
      return homeLocation(router)
    }
    return true
  })

  // A page whose code would not load may have met the entry gate (this
  // browser's access through the entry address ended): one request to the
  // API tells, and the API client then shows the page that says so.
  router.onError(() => {
    void fetchMeta().catch(() => undefined)
  })

  // A 401 on any authenticated call means the session is gone: return to the
  // sign-in page and come back to the current page afterwards.
  setUnauthorizedHandler((error) => {
    const session = useSessionStore()
    if (!session.sessionLost(error)) return
    const current = router.currentRoute.value
    if (current.meta.requiresAuth) {
      void router.replace(loginLocation(current.fullPath))
    }
  })

  // The server refused a request until two-step verification is set up
  // (the grace period ended while the page was open): the account's
  // standing is read again (once for many refusals; when that fails, the
  // refusal counts as blocked) and the page goes to the enrolment page
  // once, which the router guard then keeps.
  setSecondFactorHandler(() => {
    const session = useSessionStore()
    void session.secondFactorRefused().then(() => {
      if (session.secondFactor.blocked && router.currentRoute.value.name !== SECOND_FACTOR_ROUTE) {
        void router.replace({ name: SECOND_FACTOR_ROUTE })
      }
    })
  })

  return router
}
