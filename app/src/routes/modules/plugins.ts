import type { RouteRecordRaw } from 'vue-router'
import { AppstoreAddOutlined } from '@antdv-next/icons'

export const pluginRoutes: RouteRecordRaw[] = [
  {
    path: 'plugins',
    name: 'Plugin Host',
    component: () => import('@/views/plugins/Plugins.vue'),
    meta: {
      name: () => $gettext('Plugin Host'),
      icon: AppstoreAddOutlined,
    },
  },
]
