<script setup lang="ts">
import type { Plugin } from '@/api/plugins'
import { message } from 'antdv-next'
import pluginsApi from '@/api/plugins'

const plugins = ref<Plugin[]>([])
const loading = ref(true)
const signatureRequired = ref(false)
const manifestJson = ref('')
const artifactBase64 = ref('')
const signature = ref('')
const installing = ref(false)
const purgeData = ref(false)

async function installPlugin() {
  installing.value = true
  try {
    const manifest = JSON.parse(manifestJson.value)
    const plugin = await pluginsApi.install({
      manifest,
      artifact: artifactBase64.value.trim(),
      signature: signature.value.trim() || undefined,
    })
    const index = plugins.value.findIndex(item => item.manifest.name === plugin.manifest.name)
    if (index >= 0)
      plugins.value[index] = plugin
    else
      plugins.value.push(plugin)
    manifestJson.value = ''
    artifactBase64.value = ''
    signature.value = ''
    message.success($gettext('Plugin installed'))
  }
  finally {
    installing.value = false
  }
}

function pluginDependents(name: string): string[] {
  return plugins.value
    .filter(plugin => plugin.manifest.name !== name && (plugin.manifest.dependencies ?? []).includes(name))
    .map(plugin => plugin.manifest.name)
}

async function removePlugin(plugin: Plugin) {
  const name = plugin.manifest.name
  const dependents = pluginDependents(name)
  const response = await pluginsApi.remove(name, dependents.length > 0, purgeData.value)
  await loadPlugins()
  const removed = response?.removed ?? []
  message.success(removed.length > 1
    ? $gettext('Plugins removed: %{modules}', {
        modules: removed.join(', '),
      })
    : $gettext('Plugin removed'))
}

async function loadPlugins() {
  const response = await pluginsApi.list()
  plugins.value = response.plugins ?? []
}

onMounted(async () => {
  try {
    const [response, config] = await Promise.all([
      pluginsApi.list(),
      pluginsApi.config(),
    ])
    plugins.value = response.plugins ?? []
    signatureRequired.value = config.signature_required
  }
  finally {
    loading.value = false
  }
})
</script>

<template>
  <div class="p-6">
    <ACard :title="$gettext('Plugin Host')" variant="borderless">
      <ATag class="mb-3" :color="signatureRequired ? 'green' : 'orange'">
        {{ signatureRequired ? $gettext('Signed plugins required') : $gettext('Local trusted mode') }}
      </ATag>
      <ACard :title="$gettext('Install plugin')" size="small" class="mb-4">
        <ASpace direction="vertical" class="w-full">
          <ATextarea v-model:value="manifestJson" :rows="4" placeholder="manifest JSON" />
          <ATextarea v-model:value="artifactBase64" :rows="3" placeholder="artifact base64" />
          <AInput v-model:value="signature" :placeholder="$gettext('Signature (optional)')" />
          <AButton type="primary" :loading="installing" @click="installPlugin">
            {{ $gettext('Install') }}
          </AButton>
        </ASpace>
      </ACard>
      <ACheckbox v-model:checked="purgeData" class="mb-3">
        {{ $gettext('Also delete module data when removing') }}
      </ACheckbox>
      <ASpin :spinning="loading">
        <AEmpty v-if="!plugins.length" :description="$gettext('No controller plugins installed')" />
        <div v-else class="flex flex-col gap-4">
          <ACard v-for="plugin in plugins" :key="plugin.manifest.name" size="small">
            <div class="flex flex-wrap items-center gap-2">
              <span class="font-medium">{{ plugin.manifest.name }}</span>
              <ATag color="blue">
                v{{ plugin.manifest.version }}
              </ATag>
              <ATag :color="plugin.enabled ? 'green' : 'default'">
                {{ plugin.enabled ? $gettext('Enabled') : $gettext('Disabled') }}
              </ATag>
              <ATag v-if="plugin.manifest.builtin" color="cyan">
                {{ $gettext('Built-in') }}
              </ATag>
              <ATag v-if="plugin.manifest.mandatory" color="gold">
                {{ $gettext('Required') }}
              </ATag>
              <ATag v-if="plugin.manifest.kind">
                {{ plugin.manifest.kind }}
              </ATag>
              <ATag v-if="plugin.manifest.runtime">
                {{ plugin.manifest.runtime }}
              </ATag>
              <ATag v-for="capability in plugin.manifest.provides" :key="`provides-${capability}`" color="cyan">
                {{ $gettext('Provides') }}: {{ capability }}
              </ATag>
              <ATag v-for="capability in plugin.manifest.capabilities" :key="`needs-${capability}`" color="geekblue">
                {{ $gettext('Needs') }}: {{ capability }}
              </ATag>
            </div>
            <AButton
              v-if="!plugin.manifest.builtin"
              class="mt-2"
              size="small"
              danger
              @click="removePlugin(plugin)"
            >
              {{ $gettext('Remove') }}
            </AButton>
            <div v-if="plugin.manifest.routes?.length" class="mt-2 text-xs op-60">
              {{ $gettext('Routes') }}:
              <span v-for="route in plugin.manifest.routes" :key="route.method + route.path" class="mr-2">
                {{ route.method }} {{ route.path }}
              </span>
            </div>
            <div v-if="plugin.manifest.menu?.length" class="mt-1 text-xs op-60">
              {{ $gettext('Menu') }}:
              <span v-for="item in plugin.manifest.menu" :key="item.path" class="mr-2">{{ item.title }} ({{ item.path }})</span>
            </div>
          </ACard>
        </div>
      </ASpin>
    </ACard>
  </div>
</template>
