<script setup lang="ts">
import type { App as VueApp } from 'vue'
import type { Plugin } from '@/api/plugins'
import { createApp } from 'vue'
import pluginsApi from '@/api/plugins'
import { getAPIBase } from '@/lib/runtime'

const route = useRoute()
const pluginName = computed(() => String(route.params.name ?? ''))
const menuPath = computed(() => String(route.query.path ?? ''))
const mountEl = ref<HTMLElement>()
const pluginInfo = ref<Plugin | null>(null)
const useSandbox = ref(false)
const loadError = ref('')
let app: VueApp | null = null

const proxyUrl = computed(() => {
  const path = menuPath.value.replace(/^\//, '')
  return `${getAPIBase()}/plugins/${encodeURIComponent(pluginName.value)}/proxy/${path}`
})

async function mountPlugin() {
  loadError.value = ''
  app?.unmount()
  app = null
  try {
    const info = await pluginsApi.get(pluginName.value)
    pluginInfo.value = info
    const permissions = info.manifest.permissions ?? []
    useSandbox.value = permissions.length > 0 && !permissions.includes('vue')
    if (useSandbox.value)
      return
    if (!mountEl.value)
      return
    const response = await fetch(proxyUrl.value, { credentials: 'include' })
    if (!response.ok)
      throw new Error(`plugin page returned ${response.status}`)
    const source = await response.text()
    const url = URL.createObjectURL(new Blob([source], { type: 'text/javascript' }))
    const module = await import(/* @vite-ignore */ url)
    URL.revokeObjectURL(url)
    if (!module.default)
      throw new Error('plugin page has no default component')
    app = createApp(module.default)
    app.mount(mountEl.value)
  }
  catch (error) {
    loadError.value = error instanceof Error
      ? error.message
      : String(error)
  }
}

watch(() => [pluginName.value, menuPath.value], mountPlugin, { immediate: true })

onUnmounted(() => {
  app?.unmount()
})
</script>

<template>
  <div class="h-full p-4">
    <AAlert v-if="loadError" type="error" show-icon :message="loadError" />
    <iframe
      v-if="useSandbox"
      :src="proxyUrl"
      class="h-full w-full border-0"
      sandbox="allow-scripts allow-forms allow-same-origin"
      :title="pluginName"
    />
    <div v-else ref="mountEl" class="h-full w-full" />
  </div>
</template>
