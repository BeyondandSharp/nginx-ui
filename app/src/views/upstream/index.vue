<script setup lang="ts">
import type { EntryItem } from '@/components/EntryGrid/types'
import EntryGrid from '@/components/EntryGrid/EntryGrid.vue'
import { useNodeCapabilitiesStore } from '@/pinia/moudule/nodeCapabilities'

interface UpstreamEntry extends EntryItem {
  /** Capability the selected node must advertise to offer the card. */
  capability?: string
}

const capabilitiesStore = useNodeCapabilitiesStore()

const entries = computed<EntryItem[]>(() => ([
  {
    title: $gettext('Upstream Groups'),
    description: $gettext('Create shared upstream groups with load balancing and reuse them across sites.'),
    path: '/upstream/list',
  },
  {
    title: $gettext('Upstream Sockets'),
    description: $gettext('Monitor the health of every proxy target and toggle its health check.'),
    path: '/upstream/sockets',
  },
  {
    title: $gettext('Upstream Traffic'),
    description: $gettext('Compare requests, errors, traffic and response times of the upstream servers.'),
    path: '/upstream/traffic',
    // The figures come from the controller-side log index, which a standalone
    // agent does not have.
    capability: 'logs_index',
  },
] satisfies UpstreamEntry[]).filter(entry => !entry.capability
  || capabilitiesStore.supports(entry.capability)))
</script>

<template>
  <EntryGrid :entries="entries" />
</template>
