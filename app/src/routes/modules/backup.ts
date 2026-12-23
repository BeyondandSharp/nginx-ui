import type { RouteRecordRaw } from 'vue-router'
import { ClockCircleOutlined } from '@antdv-next/icons'

export const backupRoutes: RouteRecordRaw[] = [
  {
    path: 'backup',
    name: 'Backup',
    component: () => import('@/layouts/BaseRouterView.vue'),
    meta: {
      icon: ClockCircleOutlined,
      name: () => $gettext('Backup Manage'),
      capabilities: ['backup'],
    },
    children: [
      {
        path: '',
        name: 'Backup Home',
        component: () => import('@/views/backup/BackupHome.vue'),
        meta: {
          name: () => $gettext('Backup Manage'),
          hiddenInSidebar: true,
        },
      },
      {
        path: 'backup-and-restore',
        name: 'BackupAndRestore',
        component: () => import('@/views/backup/index.vue'),
        meta: {
          adminOnly: true,
          name: () => $gettext('Backup'),
          // Creating and restoring a full archive reads and replaces the
          // whole instance, which an agent does not serve.
          capabilities: ['backup_restore'],
        },
      },
      {
        path: 'auto-backup',
        name: 'AutoBackup',
        component: () => import('@/views/backup/AutoBackup/AutoBackup.vue'),
        meta: {
          name: () => $gettext('Auto Backup'),
        },
      },
    ],
  },
]
