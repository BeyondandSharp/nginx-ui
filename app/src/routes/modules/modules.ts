import type { RouteRecordRaw } from 'vue-router'
import { AppstoreOutlined } from '@antdv-next/icons'
import { useSettingsStore } from '@/pinia'

export const moduleRoutes: RouteRecordRaw[] = [
  {
    path: 'modules',
    name: 'Modules',
    component: () => import('@/views/modules/Modules.vue'),
    meta: {
      name: () => $gettext('Module Management'),
      icon: AppstoreOutlined,
      hiddenInSidebar: (): boolean => !useSettingsStore().is_runtime_node,
    },
  },
]
