<script setup lang="ts">
import type { NodeScopeTab } from './tabs'
import type { SwitchableNode } from '@/lib/node/switch'
import { SettingOutlined } from '@antdv-next/icons'
import { storeToRefs } from 'pinia'
import { SUPPORTED_AGENT_PROTOCOLS } from '@/api/agent'
import nodeApi from '@/api/node'
import { useNodeSwitch } from '@/composables/useNodeSwitch'
import { sortSwitchNodes } from '@/lib/node/switch'
import { useSettingsStore } from '@/pinia'
import { useNodeAvailabilityStore } from '@/pinia/moudule/nodeAvailability'
import { useNodeCapabilitiesStore } from '@/pinia/moudule/nodeCapabilities'
import { version } from '@/version.json'
import { buildNodeScopeTabs } from './tabs'

const settingsStore = useSettingsStore()
const { node, server_name, is_remote: isRemote } = storeToRefs(settingsStore)
const nodeStore = useNodeAvailabilityStore()
const capabilitiesStore = useNodeCapabilitiesStore()
const { switchNode } = useNodeSwitch()

const isSwitching = ref(false)

// The node section manages the controller's own nodes, so the link to it is
// only meaningful while the local instance is selected.
const canManage = computed(() => !isRemote.value)

// While a remote node is selected the availability store describes that
// node's own list, because its requests are proxied. These tabs switch
// between the controller's nodes, so read the local list then, exactly like
// the header node switcher.
const controllerNodes = ref<SwitchableNode[]>([])
const scopeNodes = computed(() => isRemote.value && controllerNodes.value.length
  ? controllerNodes.value
  : nodeStore.getEnabledNodes())

async function loadControllerNodes() {
  try {
    controllerNodes.value = await nodeApi.getLocalList()
  }
  catch (error) {
    console.error('Failed to load nodes:', error)
  }
}

watch(isRemote, remote => {
  if (remote)
    void loadControllerNodes()
}, { immediate: true })

const tabs = computed<NodeScopeTab[]>(() => buildNodeScopeTabs({
  localName: server_name.value || $gettext('Local'),
  nodes: sortSwitchNodes(scopeNodes.value).map(item => {
    // Older node listings do not carry the agent fields; fall back to the
    // info cached when the node was last inspected.
    const info = item.id
      ? capabilitiesStore.getInfo(item.id)
      : undefined
    return {
      ...item,
      version: item.version ?? info?.version,
      agent_mode: item.agent_mode ?? info?.agent_mode,
      agent_protocol: item.agent_protocol ?? info?.agent_protocol,
    }
  }),
  currentId: node.value.id,
  localVersion: version,
  supportedAgentProtocol: SUPPORTED_AGENT_PROTOCOLS,
}))

function blockerTooltip(tab: NodeScopeTab) {
  switch (tab.blocker) {
    case 'offline':
      return $gettext('Offline')
    case 'version_mismatch':
      return $gettext('The remote Nginx UI version is not compatible with the local Nginx UI version. To avoid potential errors, please upgrade the remote Nginx UI to match the local version.')
    case 'version_unknown':
      return $gettext('The remote Nginx UI did not report its version.')
    case 'agent_protocol_mismatch':
      return $gettext('The remote agent speaks a protocol this Nginx UI does not support. Upgrade the agent or this Nginx UI so both sides match.')
    default:
      return undefined
  }
}

async function pick(tab: NodeScopeTab) {
  if (tab.isCurrent || tab.blocker || isSwitching.value)
    return

  isSwitching.value = true
  try {
    // keepQuery keeps the open settings section (?tab=) across the switch.
    await switchNode({ id: tab.id, name: tab.name }, { keepQuery: true })
  }
  finally {
    isSwitching.value = false
  }
}
</script>

<template>
  <nav
    class="node-scope-tabs"
    role="tablist"
    :aria-label="$gettext('Node')"
  >
    <ATooltip
      v-for="tab in tabs"
      :key="tab.id"
      placement="top"
      :title="blockerTooltip(tab)"
    >
      <button
        type="button"
        role="tab"
        class="scope-tab"
        :class="{
          current: tab.isCurrent,
          blocked: !!tab.blocker,
          local: tab.isLocal,
        }"
        :aria-selected="tab.isCurrent"
        :aria-disabled="tab.blocker ? 'true' : undefined"
        @click="pick(tab)"
      >
        <span
          class="status-dot"
          :class="{ local: tab.isLocal, offline: !tab.isLocal && !tab.online }"
        />
        <span class="scope-name">{{ tab.name }}</span>
      </button>
    </ATooltip>

    <RouterLink
      v-if="canManage"
      to="/preference?tab=node"
      class="manage-link"
    >
      <SettingOutlined />
      {{ $gettext('Manage nodes') }}
    </RouterLink>
  </nav>
</template>

<style scoped lang="less">
.node-scope-tabs {
  display: flex;
  align-items: center;
  gap: 4px;
  margin-bottom: 16px;
  padding-bottom: 8px;
  border-bottom: 1px solid var(--ant-color-border-secondary);
  overflow-x: auto;
  scrollbar-width: thin;

  .scope-tab {
    flex: none;
    display: inline-flex;
    align-items: center;
    gap: 6px;
    height: 30px;
    padding: 0 10px;
    border: 1px solid transparent;
    border-radius: 6px;
    background: transparent;
    color: var(--ant-color-text);
    font: inherit;
    white-space: nowrap;
    cursor: pointer;
    transition: background-color 0.2s, border-color 0.2s;

    &:hover:not(.blocked):not(.current) {
      background: var(--ant-color-fill-tertiary);
    }

    &:focus-visible {
      outline: 2px solid var(--ant-color-primary);
      outline-offset: -2px;
    }

    &.current {
      color: var(--ant-color-primary);
      background: var(--ant-color-primary-bg);
      border-color: var(--ant-color-primary-border);
    }

    &.blocked {
      cursor: not-allowed;
      opacity: 0.5;
    }
  }

  .status-dot {
    flex: none;
    width: 8px;
    height: 8px;
    border-radius: 50%;
    background: #52c41a;

    &.local {
      background: #1677ff;
    }

    &.offline {
      background: #ff4d4f;
    }
  }

  .manage-link {
    flex: none;
    margin-left: auto;
    display: inline-flex;
    align-items: center;
    gap: 4px;
    padding: 0 4px;
    color: var(--ant-color-primary);
    white-space: nowrap;
  }
}
</style>
