<script setup lang="ts">
import type { EntryItem } from '@/components/EntryGrid/types'
import EntryGrid from '@/components/EntryGrid/EntryGrid.vue'
import { useNodeCapabilitiesStore } from '@/pinia/moudule/nodeCapabilities'

interface BackupEntry extends EntryItem {
  /** Capability the selected node must advertise to offer the card. */
  capability?: string
}

const capabilitiesStore = useNodeCapabilitiesStore()

const entries = computed<EntryItem[]>(() => ([
  {
    title: $gettext('Backup'),
    description: $gettext('Create system backups and restore from saved snapshots when needed.'),
    path: '/backup/backup-and-restore',
    capability: 'backup_restore',
  },
  {
    title: $gettext('Auto Backup'),
    description: $gettext('Configure scheduled backup tasks and retention strategy automatically.'),
    path: '/backup/auto-backup',
  },
] satisfies BackupEntry[]).filter(entry => !entry.capability
  || capabilitiesStore.supports(entry.capability)))
</script>

<template>
  <EntryGrid :entries="entries" />
</template>
