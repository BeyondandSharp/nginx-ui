<script setup lang="ts">
import { useElementSize } from '@vueuse/core'
import { PortScannerCompact } from '@/components/PortScanner'
import { useReadOnly } from '@/composables/useReadOnly'
import { useNodeCapabilitiesStore } from '@/pinia/moudule/nodeCapabilities'
import { isStandaloneAgent, supportsDNSRecords } from '@/views/site/siteCapabilities'
import { useSiteEditorStore } from '../SiteEditor/store'
import Basic from './Basic.vue'
import Chat from './Chat.vue'
import ConfigTemplate from './ConfigTemplate.vue'
import DNS from './DNS.vue'

const { isReadOnly } = useReadOnly()

const activeKey = ref('basic')

const editorStore = useSiteEditorStore()
const { advanceMode, loading } = storeToRefs(editorStore)

const capabilitiesStore = useNodeCapabilitiesStore()
// The assistant keeps its sessions on the selected node; an agent does not
// mount them, so the tab is only offered where it can work.
const canUseAssistant = computed(() => capabilitiesStore.supports('openai'))
// DNS record linking needs the node database and a DNS provider, which a
// standalone agent does not have.
const canUseDNS = computed(() => supportsDNSRecords(capabilitiesStore.currentInfo))
// Port scanning runs on the node's operating system; a standalone agent has
// no system endpoints.
const canUsePortScanner = computed(() => !isStandaloneAgent(capabilitiesStore.currentInfo))

// Get container height for Chat component
const containerRef = ref<HTMLElement>()
const { height: containerHeight } = useElementSize(containerRef)

// Calculate chat height
const chatHeight = computed(() => {
  const tabsNavHeight = 55
  const padding = 48
  return `${containerHeight.value - tabsNavHeight - padding}px`
})

watch(advanceMode, val => {
  if (val) {
    activeKey.value = 'basic'
  }
})
</script>

<template>
  <div ref="containerRef" class="right-settings-container">
    <ACard
      class="right-settings"
      variant="borderless"
      :loading
      :styles="{ body: { padding: 0 } }"
    >
      <ATabs
        v-model:active-key="activeKey"
        size="small"
        :items="[
          {
            key: 'basic',
            label: $gettext('Basic'),
          },
          ...(canUseDNS
            ? [{
              key: 'dns',
              label: $gettext('DNS'),
            }]
            : []),
          ...(!advanceMode
            ? [{
              key: 'config-template',
              label: $gettext('Config Template'),
            }]
            : []),
          ...(canUseAssistant && !isReadOnly
            ? [{
              key: 'chat',
              label: $gettext('Chat'),
            }]
            : []),
          ...(canUsePortScanner && !isReadOnly
            ? [{
              key: 'port-scanner',
              label: $gettext('Port Scanner'),
            }]
            : []),
        ]"
        :styles="{
          header: {
            margin: '0',
            height: '55px',
          },
          content: {
            paddingTop: '24px',
            overflowY: 'auto',
          },
        }"
      >
        <!-- Inline gutters live in extra slots: the tab overflow math measures the
        nav's offsetWidth, so header padding would hide tabs behind the "more" button -->
        <template #leftExtra>
          <div class="w-6" />
        </template>
        <template #rightExtra>
          <div class="w-6" />
        </template>
        <template #contentRender="{ item }">
          <Basic v-if="item.key === 'basic'" />
          <DNS v-else-if="item.key === 'dns'" />
          <ConfigTemplate v-else-if="item.key === 'config-template'" />
          <Chat
            v-else-if="item.key === 'chat'"
            :chat-height="chatHeight"
          />
          <PortScannerCompact v-else />
        </template>
      </ATabs>
    </ACard>
  </div>
</template>

<style scoped lang="less">
.right-settings-container {
  position: relative;

  .right-settings {
    position: relative;
  }
}
</style>
