import type { RouteRecordRaw } from 'vue-router'
import { createRouter, createWebHashHistory } from 'vue-router'
import { isModuleFeatureEnabled, loadModuleFeatures } from '@/lib/node/moduleFeatures'
import { isRuntimeRouteSupported } from '@/lib/node/runtimeRoutes'
import { useNProgress } from '@/lib/nprogress/nprogress'
import { useSettingsStore, useUserStore } from '@/pinia'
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
import { pluginRoutes } from './modules/plugins'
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
  ...pluginRoutes,
  ...moduleRoutes,
  ...notificationsRoutes,
  ...userRoutes,
  ...preferenceRoutes,
  ...backupRoutes,
  ...systemRoutes,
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
    path: '/plugins/:name',
    name: 'Plugin Page',
    component: () => import('@/views/plugins/PluginView.vue'),
    meta: {
      name: () => $gettext('Plugin Page'),
      hiddenInSidebar: true,
    },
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

function featureForPath(path: string): string {
  if (path.startsWith('/system/self_check'))
    return 'selfcheck'
  const segment = path.replace(/^\//, '').split('/')[0]
  return ({
    dashboard: 'dashboard',
    nginx_log: 'nginx_log',
    terminal: 'terminal',
    dns: 'dns',
    certificates: 'certificates',
  } as Record<string, string>)[segment] ?? ''
}

router.beforeEach(async to => {
  document.title = `${to?.meta.name?.() ?? ''} | Nginx UI`

  nprogress.start()

  const user = useUserStore()
  user.expireSession()

  const settings = useSettingsStore()
  if (settings.is_runtime_node && !isRuntimeRouteSupported(to.path))
    return { path: '/dashboard' }
  if (settings.is_runtime_node) {
    await loadModuleFeatures()
    if (!isModuleFeatureEnabled(featureForPath(to.path)))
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
