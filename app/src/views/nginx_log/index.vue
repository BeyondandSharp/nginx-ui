<script setup lang="ts">
import type { EntryItem } from '@/components/EntryGrid/types'
import EntryGrid from '@/components/EntryGrid/EntryGrid.vue'
import { useNodeCapabilitiesStore } from '@/pinia/moudule/nodeCapabilities'
import { LOGS_INDEX_CAPABILITY } from './logViewGate'

interface NginxLogEntry extends EntryItem {
  /** Capability the selected node must advertise to offer the card. */
  capability?: string
}

const capabilitiesStore = useNodeCapabilitiesStore()

const entries = computed<EntryItem[]>(() => ([
  {
    title: $gettext('Access Logs'),
    description: $gettext('Explore access traffic logs with filters and detailed request information.'),
    path: '/nginx_log/access',
  },
  {
    title: $gettext('Error Logs'),
    description: $gettext('Inspect error events and troubleshoot issues from Nginx error output.'),
    path: '/nginx_log/error',
  },
  {
    title: $gettext('Log List'),
    description: $gettext('Manage indexed log files and jump into structured analysis workflows.'),
    path: '/nginx_log/list',
    // A standalone agent serves no log index, so this card would open a page
    // whose data cannot exist on it.
    capability: LOGS_INDEX_CAPABILITY,
  },
] satisfies NginxLogEntry[]).filter(entry => !entry.capability
  || capabilitiesStore.supports(entry.capability)))
</script>

<template>
  <EntryGrid :entries="entries" />
</template>
