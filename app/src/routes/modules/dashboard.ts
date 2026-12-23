import type { RouteRecordRaw } from 'vue-router'
import { HomeOutlined } from '@antdv-next/icons'

export const dashboardRoutes: RouteRecordRaw[] = [
  {
    path: 'dashboard',
    component: () => import('@/layouts/BaseRouterView.vue'),
    name: 'Dashboard',
    meta: {
      name: () => $gettext('Dashboard'),
      icon: HomeOutlined,
      capabilities: ['analytic'],
    },
    children: [
      {
        path: '',
        component: () => import('@/views/dashboard/index.vue'),
        name: 'Dashboard Home',
        meta: {
          name: () => $gettext('Dashboard'),
          hiddenInSidebar: true,
        },
      },
      {
        path: 'server',
        component: () => import('@/views/dashboard/ServerDashBoard.vue'),
        name: 'Server',
        meta: {
          name: () => $gettext('Server'),
        },
      },
      {
        path: 'nginx',
        component: () => import('@/views/dashboard/NginxDashBoard.vue'),
        name: 'NginxPerformance',
        meta: {
          disabledForReadOnly: true,
          name: () => $gettext('Nginx'),
          // Performance data comes from stub_status and the nginx module
          // list, which a standalone agent does not serve.
          capabilities: ['nginx_performance'],
        },
      },
      {
        path: 'sites',
        component: () => import('@/views/dashboard/SiteNavigation.vue'),
        name: 'SiteNavigation',
        meta: {
          disabledForReadOnly: true,
          name: () => $gettext('Sites'),
          // Navigation and health checks need the controller-side site
          // monitor and its WebSocket, which only a full instance serves.
          capabilities: ['site_navigation'],
        },
      },
    ],
  },
]
