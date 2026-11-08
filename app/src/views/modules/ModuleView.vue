<script setup lang="ts">
import type { App as VueApp } from 'vue'
import { createApp } from 'vue'
import modulesApi from '@/api/modules'
import { getAPIBase } from '@/lib/runtime'

const route = useRoute()
const moduleName = computed(() => String(route.params.name ?? ''))
const menuPath = computed(() => String(route.query.path ?? ''))
const mountEl = ref<HTMLElement>()
const useSandbox = ref(false)
const loadError = ref('')
let app: VueApp | null = null

const proxyUrl = computed(() => {
  const path = menuPath.value.replace(/^\//, '')
  return `${getAPIBase()}/modules/${encodeURIComponent(moduleName.value)}/http/${path}`
})

async function mountModule() {
  loadError.value = ''
  app?.unmount()
  app = null
  try {
    const registry = await modulesApi.registry()
    const info = registry.modules.find(module => module.name === moduleName.value && module.installed !== false)
    const permissions = info?.permissions ?? []
    useSandbox.value = permissions.length > 0 && !permissions.includes('vue')
    if (useSandbox.value)
      return
    if (!mountEl.value)
      return
    const response = await fetch(proxyUrl.value, { credentials: 'include' })
    if (!response.ok)
      throw new Error(`module page returned ${response.status}`)
    const source = await response.text()
    const url = URL.createObjectURL(new Blob([source], { type: 'text/javascript' }))
    const module = await import(/* @vite-ignore */ url)
    URL.revokeObjectURL(url)
    if (!module.default)
      throw new Error('module page has no default component')
    app = createApp(module.default)
    app.mount(mountEl.value)
  }
  catch (error) {
    loadError.value = error instanceof Error
      ? error.message
      : String(error)
  }
}

watch(() => [moduleName.value, menuPath.value], mountModule, { immediate: true })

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
      :title="moduleName"
    />
    <div v-else ref="mountEl" class="h-full w-full" />
  </div>
</template>
