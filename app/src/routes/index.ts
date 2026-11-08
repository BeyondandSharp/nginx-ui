import type { RouteRecordRaw } from 'vue-router'
import { createRouter, createWebHashHistory } from 'vue-router'
import { isPageEnabled, isRouteSupported, loadNavigation, noteUnavailablePage } from '@/lib/node/navigation'
import { useNProgress } from '@/lib/nprogress/nprogress'
import { useUserStore } from '@/pinia'
import { accessListsRoutes } from './modules/access_lists'
import { authRoutes } from './modules/auth'

import { backupRoutes } from './modules/backup'
import { certificatesRoutes } from './modules/certificates'
import { configRoutes } from './modules/config'
import { dashboardRoutes } from './modules/dashboard'
import { dnsRoutes } from './modules/dns'
import { errorRoutes } from './modules/error'
import { ingressRoutes } from './modules/ingress'
import { moduleRoutes } from './modules/modules'
import { namespacesRoutes } from './modules/namespaces'
import { nginxLogRoutes } from './modules/nginx_log'
import { nodesRoutes } from './modules/nodes'
import { notificationsRoutes } from './modules/notifications'
import { preferenceRoutes } from './modules/preference'
import { sitesRoutes } from './modules/sites'
import { streamsRoutes } from './modules/streams'
import { systemRoutes } from './modules/system'
import { terminalRoutes } from './modules/terminal'
import { upstreamRoutes } from './modules/upstream'
import { userRoutes } from './modules/user'
import 'nprogress/nprogress.css'

// Combine child routes for the main layout
const mainLayoutChildren: RouteRecordRaw[] = [
  {
    path: '',
    name: 'Home Overview',
    component: () => import('@/views/home/Home.vue'),
    meta: {
      name: () => $gettext('Home'),
      hiddenInSidebar: true,
    },
  },
  ...dashboardRoutes,
  ...sitesRoutes,
  ...streamsRoutes,
  ...upstreamRoutes,
  ...ingressRoutes,
  ...accessListsRoutes,
  ...configRoutes,
  ...certificatesRoutes,
  ...dnsRoutes,
  ...terminalRoutes,
  ...nginxLogRoutes,
  ...namespacesRoutes,
  ...nodesRoutes,
  {
    path: 'plugins',
    name: 'PluginHostRedirect',
    redirect: { path: '/modules' },
    meta: {
      name: () => $gettext('Module Management'),
      hiddenInSidebar: true,
    },
  },
  ...moduleRoutes,
  ...notificationsRoutes,
  ...userRoutes,
  ...preferenceRoutes,
  ...backupRoutes,
  ...systemRoutes,
  {
    // A module page renders inside the shell so the sidebar stays available.
    path: 'module/:name',
    name: 'Module Page',
    component: () => import('@/views/modules/ModuleView.vue'),
    meta: {
      name: () => $gettext('Module Page'),
      hiddenInSidebar: true,
    },
  },
]

// Main routes configuration
export const routes: RouteRecordRaw[] = [
  {
    path: '/',
    name: 'Home',
    component: () => import('@/layouts/BaseLayout.vue'),
    meta: {
      name: () => $gettext('Home'),
    },
    children: mainLayoutChildren,
  },
  {
    path: '/workspace',
    name: 'Workspace',
    component: () => import('@/views/workspace/WorkSpace.vue'),
    meta: {
      name: () => $gettext('Workspace'),
    },
  },
  ...authRoutes,
  ...errorRoutes,
]

const router = createRouter({
  history: createWebHashHistory(),
  routes,
})

const nprogress = useNProgress()

router.beforeEach(async to => {
  document.title = `${to?.meta.name?.() ?? ''} | Nginx UI`

  nprogress.start()

  const user = useUserStore()
  user.expireSession()

  // The core resolves which pages this node serves and which features its
  // modules enable. The frontend only applies the answer.
  await loadNavigation()
  if (!isRouteSupported(to.path))
    return { path: '/dashboard' }
  if (!isPageEnabled(to.path)) {
    // Keep the safe redirect, but remember the blocked page so the shell can
    // name the module that has to be installed or enabled.
    noteUnavailablePage(to.path, to.meta.name?.())
    return { path: '/' }
  }

  if (to.meta.noAuth || user.isLogin)
    return true

  return {
    path: '/login',
    query: { next: to.fullPath },
  }
})

router.afterEach(() => {
  nprogress.done()
})

export default router
