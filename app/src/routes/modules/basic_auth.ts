import type { RouteRecordRaw } from 'vue-router'
import { LockOutlined } from '@antdv-next/icons'

export const basicAuthRoutes: RouteRecordRaw[] = [
  {
    path: 'basic-auth',
    name: 'Password Files',
    component: () => import('@/views/basic_auth/BasicAuthList.vue'),
    meta: {
      name: () => $gettext('Password Files'),
      icon: LockOutlined,
      // Basic auth files are served by a full instance and a legacy agent;
      // a standalone agent has no endpoint for them, so the page is hidden.
      capabilities: ['access_lists'],
    },
  },
]
