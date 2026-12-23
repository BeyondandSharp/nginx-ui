<script setup lang="ts">
import { useElementSize } from '@vueuse/core'
import { PortScannerCompact } from '@/components/PortScanner'
import { useReadOnly } from '@/composables/useReadOnly'
import { useNodeCapabilitiesStore } from '@/pinia/moudule/nodeCapabilities'
import Basic from './Basic.vue'
import Chat from './Chat.vue'

const { isReadOnly } = useReadOnly()

const activeKey = ref('basic')

const capabilitiesStore = useNodeCapabilitiesStore()
// The assistant keeps its sessions on the selected node; an agent does not
// mount them, so the tab is only offered where it can work.
const canUseAssistant = computed(() => capabilitiesStore.supports('openai'))

// Get container height for Chat component
const containerRef = ref<HTMLElement>()
const { height: containerHeight } = useElementSize(containerRef)

// Calculate chat height
const chatHeight = computed(() => {
  const tabsNavHeight = 55
  const padding = 48
  return `${containerHeight.value - tabsNavHeight - padding}px`
})
</script>

<template>
  <div ref="containerRef" class="right-settings-container">
    <ACard
      class="right-settings"
      variant="borderless"
    >
      <ATabs
        v-model:active-key="activeKey"
        size="small"
        :items="[
          {
            key: 'basic',
            label: $gettext('Basic'),
          },
          ...(canUseAssistant && !isReadOnly
            ? [{
              key: 'chat',
              label: $gettext('Chat'),
            }]
            : []),
          ...(!isReadOnly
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
