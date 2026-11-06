import type { RouteRecordRaw } from 'vue-router'
import { AppstoreOutlined } from '@antdv-next/icons'

export const moduleRoutes: RouteRecordRaw[] = [
  {
    path: 'modules',
    name: 'Modules',
    component: () => import('@/views/modules/Modules.vue'),
    meta: {
      name: () => $gettext('Module Management'),
      icon: AppstoreOutlined,
      hiddenInSidebar: false,
    },
  },
]
