<script setup lang="ts">
import type { EntryItem } from '@/components/EntryGrid/types'
import EntryGrid from '@/components/EntryGrid/EntryGrid.vue'
import { useNodeCapabilitiesStore } from '@/pinia/moudule/nodeCapabilities'

interface DashboardEntry extends EntryItem {
  /** Capability the selected node must advertise to offer the card. */
  capability?: string
}

const capabilitiesStore = useNodeCapabilitiesStore()

const entries = computed<EntryItem[]>(() => ([
  {
    title: $gettext('Server'),
    description: $gettext('Inspect overall system status, CPU, memory, and runtime metrics.'),
    path: '/dashboard/server',
    capability: 'analytic',
  },
  {
    title: $gettext('Nginx'),
    description: $gettext('Review Nginx performance indicators and process-level insights.'),
    path: '/dashboard/nginx',
    capability: 'nginx_performance',
  },
  {
    title: $gettext('Sites'),
    description: $gettext('Navigate configured sites and monitor availability and health checks.'),
    path: '/dashboard/sites',
    capability: 'site_navigation',
  },
] satisfies DashboardEntry[]).filter(entry => !entry.capability
  || capabilitiesStore.supports(entry.capability)))
</script>

<template>
  <EntryGrid :entries="entries" />
</template>
