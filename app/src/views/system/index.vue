<script setup lang="ts">
import type { EntryItem } from '@/components/EntryGrid/types'
import EntryGrid from '@/components/EntryGrid/EntryGrid.vue'
import { useNodeCapabilitiesStore } from '@/pinia/moudule/nodeCapabilities'

interface SystemEntry extends EntryItem {
  /** Capability the selected node must advertise to offer the card. */
  capability?: string
}

const capabilitiesStore = useNodeCapabilitiesStore()

const entries = computed<EntryItem[]>(() => ([
  {
    title: $gettext('About'),
    description: $gettext('View version details and core information about this Nginx UI instance.'),
    path: '/system/about',
  },
  {
    title: $gettext('Self Check'),
    description: $gettext('Run built-in diagnostics to validate environment and service readiness.'),
    path: '/system/self_check',
    capability: 'self_check',
  },
  {
    title: $gettext('Upgrade'),
    description: $gettext('Check release updates and execute upgrade operations when available.'),
    path: '/system/upgrade',
    capability: 'upgrade',
  },
  {
    title: $gettext('Plugins'),
    description: $gettext('Install, configure and troubleshoot plugins that extend Nginx UI.'),
    path: '/system/plugins',
    capability: 'plugins',
  },
  {
    title: $gettext('Third-party Components'),
    description: $gettext('Review third-party licenses and open source component attributions.'),
    path: '/system/licenses',
    capability: 'license',
  },
] satisfies SystemEntry[]).filter(entry => !entry.capability
  || capabilitiesStore.supports(entry.capability)))
</script>

<template>
  <EntryGrid :entries="entries" />
</template>
