import type { RouteRecordRaw } from 'vue-router'
import { AppstoreOutlined, DeploymentUnitOutlined } from '@antdv-next/icons'

export const moduleRoutes: RouteRecordRaw[] = [
  {
    path: 'modules',
    name: 'Modules',
    component: () => import('@/views/modules/Modules.vue'),
    meta: {
      name: () => $gettext('Module Management'),
      icon: AppstoreOutlined,
      hiddenInSidebar: false,
      moduleScope: 'local',
    },
  },
  {
    path: 'node-modules',
    name: 'NodeModules',
    component: () => import('@/views/modules/Modules.vue'),
    meta: {
      name: () => $gettext('Node Modules'),
      icon: DeploymentUnitOutlined,
      hiddenInSidebar: false,
      moduleScope: 'node',
    },
  },
]
